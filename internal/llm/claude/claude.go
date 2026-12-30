// Package claude, Anthropic Messages API'sini llm.Provider olarak sunar.
// Resmi Go SDK'sını kullanır; yeniden deneme ve devre kesici, öbür
// sağlayıcılardaki gibi llm.Resilient'tedir.
package claude

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/syhgorath/agatha/internal/llm"
)

// DefaultBaseURL, Anthropic'in kendi API adresidir.
const DefaultBaseURL = "https://api.anthropic.com"

// maxTokens, tek yanıtın (düşünme dahil) üst sınırıdır. Akış kullanıldığı için
// uzun yanıt zaman aşımına takılmaz.
const maxTokens = 32000

// maxReplies, düşünme blokları saklanan son yanıt sayısıdır.
const maxReplies = 512

var errNoCredentials = errors.New("no Anthropic credentials found: set ANTHROPIC_API_KEY or run `ant auth login`")

// signedOnly, kimlik bilgisi taşımayan isteği göndermez. SDK bunu akışlı
// isteklerde denetlemiyor; konuşma boşuna dışarı çıkardı.
type signedOnly struct{ http.RoundTripper }

func (t signedOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("X-Api-Key") == "" && r.Header.Get("Authorization") == "" {
		return nil, errNoCredentials
	}
	return t.RoundTripper.RoundTrip(r)
}

// Client, tek bir Claude modeline bağlıdır; eşzamanlı kullanıma uygundur.
type Client struct {
	model  string
	effort anthropic.OutputConfigEffort
	api    anthropic.Client

	mu sync.Mutex
	// replies, yanıtların düşünme bloklarını da içeren asıl halidir. API bunların
	// sonraki isteklerde değişmeden geri gönderilmesini ister; llm.Message ise
	// yalnızca metni ve araç çağrılarını taşır. Süreç yeniden başlarsa bloklar
	// kaybolur; konuşma onlarsız da geçerlidir.
	replies map[string]anthropic.MessageParam
	order   []string
}

// New, istemciyi kurar. apiKey boşsa kimlik bilgisini SDK bulur
// (ANTHROPIC_AUTH_TOKEN ya da "ant auth login" oturumu). timeout, sunucunun
// yanıta başlaması ve akışta iki parça arası için en uzun beklemedir: zor bir
// adım dakikalarca sürebilir, yanıtın tamamı sınırlanmaz.
func New(baseURL, apiKey, model, effort string, timeout time.Duration) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = timeout
	opts := []option.RequestOption{
		option.WithBaseURL(cmp.Or(baseURL, DefaultBaseURL)),
		option.WithHTTPClient(&http.Client{Transport: signedOnly{transport}}),
		option.WithMaxRetries(0), // llm.Resilient dener
		option.WithoutOpenTelemetry(),
	}
	if timeout > 0 {
		opts = append(opts, option.WithStreamIdleTimeout(timeout))
	}
	if apiKey != "" {
		// Ortamdaki başka bir anahtar, adres ya da başlık karışmasın.
		opts = append([]option.RequestOption{option.WithoutEnvironmentDefaults()}, append(opts, option.WithAPIKey(apiKey))...)
	}
	return &Client{model: model, effort: anthropic.OutputConfigEffort(effort), api: anthropic.NewClient(opts...), replies: map[string]anthropic.MessageParam{}}
}

// Complete, llm.Provider'ı uygular.
func (c *Client) Complete(ctx context.Context, messages []llm.Message, tools []llm.ToolDef) (*llm.Completion, error) {
	params, replayed, err := c.request(messages, tools)
	if err != nil {
		return nil, err
	}
	reply, err := c.send(ctx, params)
	if len(replayed) > 0 && staleThinking(err) {
		// Konuşmanın başı değişti (ör. sıkıştırma); eski düşünme blokları artık
		// geçersiz. Onlar unutulur ve istek bir kez onlarsız gönderilir.
		c.forget(replayed)
		if params, _, err = c.request(messages, tools); err == nil {
			reply, err = c.send(ctx, params)
		}
	}
	if err != nil {
		return nil, err
	}
	return c.completion(reply)
}

func (c *Client) send(ctx context.Context, params anthropic.MessageNewParams) (*anthropic.Message, error) {
	stream := c.api.Messages.NewStreaming(ctx, params)
	defer stream.Close()
	var reply anthropic.Message
	started := false
	for stream.Next() {
		started = true
		if err := reply.Accumulate(stream.Current()); err != nil {
			return nil, &llm.TransportError{Op: "decode response", Err: err}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, convertError(err, started)
	}
	if reply.StopReason == "" {
		return nil, &llm.TransportError{Op: "decode response", Err: errors.New("the stream ended before the reply was complete")}
	}
	return &reply, nil
}

// convertError, SDK hatasını llm paketinin hata türlerine çevirir; yeniden
// deneme ve yedek modele geçme kararı onlara bakar. started, akışın başladığını
// söyler: ondan sonraki kesinti bir bağlantı hatasıdır. Öncesinde ise eksik
// kimlik bilgisi gibi, beklemekle düzelmeyecek hatalar da gelebilir.
func convertError(err error, started bool) error {
	var api *anthropic.Error
	if !errors.As(err, &api) {
		var network *url.Error
		switch {
		case errors.Is(err, errNoCredentials):
			return errNoCredentials
		case !started && !errors.As(err, &network):
			return err
		}
		return &llm.TransportError{Op: "http request", Err: err}
	}
	out := &llm.APIError{StatusCode: api.StatusCode, Body: cmp.Or(api.Message, api.RawJSON())}
	if api.Response != nil {
		out.RetryAfter = llm.ParseRetryAfter(api.Response.Header.Get("Retry-After"), time.Now())
	}
	if out.StatusCode < 400 { // akış başladıktan sonra gelen hata: durum kodu 200'dür
		switch string(api.Type()) {
		case "invalid_request_error":
			out.StatusCode = http.StatusBadRequest
		case "rate_limit_error":
			out.StatusCode = http.StatusTooManyRequests
		default:
			out.StatusCode = http.StatusInternalServerError
		}
	}
	return out
}

// staleThinking, hatanın geri gönderilen düşünme bloklarından geldiğini söyler.
// Yeniden deneme yalnızca bir kezdir; başka bir 400 yine kullanıcıya görünür.
func staleThinking(err error) bool {
	var api *llm.APIError
	return errors.As(err, &api) && api.StatusCode == http.StatusBadRequest && strings.Contains(api.Body, "thinking")
}

// completion, yanıtı llm biçimine çevirir ve asıl halini saklar.
func (c *Client) completion(reply *anthropic.Message) (*llm.Completion, error) {
	switch reply.StopReason {
	case anthropic.StopReasonRefusal:
		return nil, fmt.Errorf("%w: the model declined to answer (category %q)", llm.ErrUnusableReply, cmp.Or(string(reply.StopDetails.Category), "unknown"))
	case anthropic.StopReasonMaxTokens, anthropic.StopReasonModelContextWindowExceeded, anthropic.StopReasonSchemaEnforcementFailed:
		// Yarım kalmış bir araç çağrısı çalıştırılmamalıdır.
		return nil, fmt.Errorf("%w: it was cut off (%s)", llm.ErrUnusableReply, reply.StopReason)
	}
	u := reply.Usage
	prompt := int(u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens)
	out := &llm.Completion{Usage: llm.Usage{PromptTokens: prompt, CompletionTokens: int(u.OutputTokens), TotalTokens: prompt + int(u.OutputTokens)}}
	out.Message.Role = llm.RoleAssistant
	var text []string
	for _, b := range reply.Content {
		switch b := b.AsAny().(type) {
		case anthropic.TextBlock:
			text = append(text, b.Text)
		case anthropic.ToolUseBlock:
			out.Message.ToolCalls = append(out.Message.ToolCalls, llm.ToolCall{ID: b.ID, Type: "function",
				Function: llm.FunctionCall{Name: b.Name, Arguments: string(b.Input)}})
		}
	}
	out.Message.Content = strings.Join(text, "")
	if out.Message.Content != "" || len(out.Message.ToolCalls) > 0 {
		c.remember(replyKey(out.Message), reply.ToParam())
	}
	return out, nil
}

// request, konuşmayı Messages API biçimine çevirir. replayed, asıl haliyle geri
// gönderilen yanıtların anahtarlarıdır.
func (c *Client) request(messages []llm.Message, tools []llm.ToolDef) (p anthropic.MessageNewParams, replayed []string, err error) {
	p = anthropic.MessageNewParams{Model: c.model, MaxTokens: maxTokens,
		CacheControl: anthropic.NewCacheControlEphemeralParam(), OutputConfig: anthropic.OutputConfigParam{Effort: c.effort}}
	for _, t := range tools {
		def, err := toolParam(t)
		if err != nil {
			return p, nil, err
		}
		p.Tools = append(p.Tools, anthropic.ToolUnionParam{OfTool: def})
	}

	var user []anthropic.ContentBlockParamUnion
	flush := func() {
		if len(user) > 0 {
			p.Messages = append(p.Messages, anthropic.NewUserMessage(user...))
			user = nil
		}
	}
	for _, m := range messages {
		switch m.Role {
		case llm.RoleSystem:
			if m.Content != "" {
				p.System = append(p.System, anthropic.TextBlockParam{Text: m.Content})
			}
		case llm.RoleTool:
			// Bir adımdaki sonuçların hepsi tek kullanıcı mesajında olmalıdır.
			user = append(user, anthropic.NewToolResultBlock(toolID(m.ToolCallID), m.Content, false))
		case llm.RoleAssistant:
			key := replyKey(m)
			original, ok := c.recall(key)
			if ok {
				replayed = append(replayed, key)
			} else if original, ok = assistantParam(m); !ok {
				continue // boş yanıt
			}
			flush()
			p.Messages = append(p.Messages, original)
		default:
			if m.Content != "" {
				user = append(user, anthropic.NewTextBlock(m.Content))
			}
		}
	}
	flush()
	return p, replayed, nil
}

// assistantParam, başka bir modelin ya da önceki bir sürecin yanıtını çevirir.
func assistantParam(m llm.Message) (anthropic.MessageParam, bool) {
	var blocks []anthropic.ContentBlockParamUnion
	if strings.TrimSpace(m.Content) != "" {
		blocks = append(blocks, anthropic.NewTextBlock(m.Content))
	}
	for _, tc := range m.ToolCalls {
		// Yerel modeller bozuk argüman üretebilir; API ise bir nesne ister.
		var input map[string]any
		if json.Unmarshal([]byte(tc.Function.Arguments), &input) != nil || input == nil {
			input = map[string]any{"invalid_arguments": tc.Function.Arguments}
		}
		blocks = append(blocks, anthropic.NewToolUseBlock(toolID(tc.ID), input, tc.Function.Name))
	}
	return anthropic.NewAssistantMessage(blocks...), len(blocks) > 0
}

// toolParam, araç tanımını çevirir. Şema JSON üzerinden okunur: araçlar onu
// farklı Go türleriyle (map, json.RawMessage) verir.
func toolParam(t llm.ToolDef) (*anthropic.ToolParam, error) {
	var schema map[string]any
	data, err := json.Marshal(t.Function.Parameters)
	if err == nil {
		err = json.Unmarshal(data, &schema)
	}
	if err != nil {
		return nil, fmt.Errorf("tool %s: invalid schema: %w", t.Function.Name, err)
	}
	in := anthropic.ToolInputSchemaParam{Properties: schema["properties"], ExtraFields: map[string]any{}}
	for k, v := range schema {
		if k != "type" && k != "properties" {
			in.ExtraFields[k] = v // required dahil
		}
	}
	return &anthropic.ToolParam{Name: t.Function.Name, Description: anthropic.String(t.Function.Description), InputSchema: in}, nil
}

var toolIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// toolID, başka sağlayıcıların kimliklerini API'nin kabul ettiği biçime sokar.
// Çağrı ve sonucu aynı kimliği alır.
func toolID(id string) string {
	if toolIDRe.MatchString(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "call_" + hex.EncodeToString(sum[:8])
}

// replyKey, bir yanıtı içeriğinden tanır.
func replyKey(m llm.Message) string {
	data, _ := json.Marshal([]any{m.Content, m.ToolCalls})
	sum := sha256.Sum256(data)
	return string(sum[:])
}

func (c *Client) remember(key string, p anthropic.MessageParam) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.replies[key]; !ok {
		c.order = append(c.order, key)
	}
	c.replies[key] = p
	if len(c.order) > maxReplies {
		delete(c.replies, c.order[0])
		c.order = c.order[1:]
	}
}

func (c *Client) recall(key string) (anthropic.MessageParam, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.replies[key]
	return p, ok
}

func (c *Client) forget(keys []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		delete(c.replies, k)
	}
	c.order = slices.DeleteFunc(c.order, func(k string) bool { return slices.Contains(keys, k) })
}
