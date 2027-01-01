package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// ContextProber, sunucunun modeli gerçekte hangi bağlam penceresiyle
// çalıştırdığını söyleyebilen sağlayıcıdır. OpenAI uyumlu uç nokta bunu
// bildirmez; yerel sunucuların kendi API'leri bildirir.
type ContextProber interface {
	// ServerContextWindow, sunucunun bildirdiği bağlam penceresini (token) döner.
	// Bilinmiyorsa (sunucu desteklemiyor, model yüklenmemiş) ok false'tur.
	ServerContextWindow(ctx context.Context) (tokens int, ok bool)
}

// probeTimeout, bağlam sorgusunun en uzun süresidir; asıl isteği geciktirmemeli.
const probeTimeout = 3 * time.Second

// ServerContextWindow, önce Ollama'nın /api/ps uç noktasına (yüklü modelin
// context_length değeri), sonra llama.cpp llama-server'ın /props uç noktasına
// (n_ctx) bakar. Ollama bağlamı istek başına değil sunucu ayarıyla belirler
// (OLLAMA_CONTEXT_LENGTH) ve aşan isteği sessizce kırpar; bu yüzden ajanın
// varsaydığı pencere sunucununkinden büyükse bunu bilmesi gerekir.
func (c *Client) ServerContextWindow(ctx context.Context) (int, bool) {
	root := strings.TrimSuffix(c.BaseURL, "/v1")
	if n, ok := c.ollamaContext(ctx, root); ok {
		return n, true
	}
	return c.llamaServerContext(ctx, root)
}

func (c *Client) ollamaContext(ctx context.Context, root string) (int, bool) {
	var ps struct {
		Models []struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	if !c.getJSON(ctx, root+"/api/ps", &ps) {
		return 0, false
	}
	for _, m := range ps.Models {
		if m.ContextLength > 0 && (sameModel(m.Name, c.Model) || sameModel(m.Model, c.Model)) {
			return m.ContextLength, true
		}
	}
	return 0, false
}

// sameModel, Ollama'nın etiketsiz adı ":latest" saymasını hesaba katar.
func sameModel(server, want string) bool {
	if server == "" || want == "" {
		return false
	}
	return server == want || server == want+":latest" || server+":latest" == want
}

func (c *Client) llamaServerContext(ctx context.Context, root string) (int, bool) {
	var props struct {
		NCtx     int `json:"n_ctx"`
		Defaults struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if !c.getJSON(ctx, root+"/props", &props) {
		return 0, false
	}
	switch {
	case props.Defaults.NCtx > 0:
		return props.Defaults.NCtx, true
	case props.NCtx > 0:
		return props.NCtx, true
	}
	return 0, false
}

func (c *Client) getJSON(ctx context.Context, url string, v any) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	return c.probe(req, v) == nil
}

// Models, sunucunun sunduğu model adlarını döner (GET /models). Token harcamaz.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := c.probe(req, &list); err != nil {
		return nil, err
	}
	var names []string
	for _, m := range list.Data {
		names = append(names, m.ID)
	}
	return names, nil
}

// HasModel, c.Model'in names içinde olup olmadığını söyler.
func (c *Client) HasModel(names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return sameModel(n, c.Model) })
}

// SupportsTools, modelin araç çağırabildiğini Ollama'ya sorar (/api/show);
// başka sunucularda known false'tur.
func (c *Client) SupportsTools(ctx context.Context) (supported, known bool) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"model": c.Model})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.BaseURL, "/v1")+"/api/show", bytes.NewReader(body))
	if err != nil {
		return false, false
	}
	var show struct {
		Capabilities []string `json:"capabilities"`
	}
	if c.probe(req, &show) != nil || len(show.Capabilities) == 0 {
		return false, false
	}
	return slices.Contains(show.Capabilities, "tools"), true
}

// AgentModels, sunucudaki modellerden ajanın kullanabileceklerini döner: araç
// çağıramadığı bilinenler (ör. gömme modelleri) çıkarılır. Uzak sunucuya model
// başına istek atılmaz; orada liste olduğu gibi kalır.
func (c *Client) AgentModels(ctx context.Context) ([]string, error) {
	names, err := c.Models(ctx)
	if err != nil || !IsLocal(c.BaseURL) {
		return names, err
	}
	useless := make([]bool, len(names))
	limit := NewSemaphore(4)
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() {
			if limit.Acquire(ctx) != nil {
				return
			}
			defer limit.Release()
			one := *c
			one.Model = n
			ok, known := one.SupportsTools(ctx)
			useless[i] = known && !ok
		})
	}
	wg.Wait()
	var out []string
	for i, n := range names {
		if !useless[i] {
			out = append(out, n)
		}
	}
	return out, nil
}

// probe, sorgu isteğini gönderir ve JSON yanıtı v'ye okur.
func (c *Client) probe(req *http.Request, v any) error {
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return &TransportError{Op: "probe", Err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return &APIError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(v)
}
