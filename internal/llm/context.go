package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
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
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v) == nil
}
