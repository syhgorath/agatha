package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxErrorBody, hata yanıtlarından okunacak en fazla bayt sayısıdır.
const maxErrorBody = 4096

// Client, OpenAI uyumlu /chat/completions uç noktası için istemcidir.
// Yerel Ollama (http://localhost:11434/v1) ve OpenAI uyumlu bulut API'leri ile çalışır.
type Client struct {
	BaseURL    string
	APIKey     string
	Model      string
	HTTPClient *http.Client
	// ReasoningEffort, düşünme modellerinde akıl yürütme düzeyidir (none|low|medium|high);
	// "" ise gönderilmez ve sunucunun varsayılanı geçerlidir. Ollama "none" ile
	// düşünmeyi kapatır: qwen3:8b ile ölçümde boş yanıtları belirgin azalttı.
	ReasoningEffort string
}

// ReasoningEfforts, ReasoningEffort için geçerli değerlerdir.
var ReasoningEfforts = []string{"none", "low", "medium", "high"}

// ValidateReasoningEffort, değerin boş ya da ReasoningEfforts'tan biri olduğunu denetler.
func ValidateReasoningEffort(v string) error {
	if v == "" {
		return nil
	}
	for _, ok := range ReasoningEfforts {
		if v == ok {
			return nil
		}
	}
	return fmt.Errorf("geçersiz reasoning-effort %q (geçerli: %s ya da boş)", v, strings.Join(ReasoningEfforts, "|"))
}

func NewClient(baseURL, apiKey, model string, timeout time.Duration) *Client {
	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		APIKey:     apiKey,
		Model:      model,
		HTTPClient: &http.Client{Timeout: timeout},
	}
}

type chatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Tools    []ToolDef `json:"tools,omitempty"`
	Stream   bool      `json:"stream"`
	// ReasoningEffort boşsa alan hiç gönderilmez: düşünme desteklemeyen
	// sağlayıcılar bilinmeyen alanı reddedebilir.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message Message `json:"message"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
}

// APIError, sağlayıcının 2xx dışı yanıtıdır.
type APIError struct {
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("llm api error [%d]: %s", e.StatusCode, e.Body)
}

// Retryable, isteğin yeniden denenebilir olup olmadığını söyler (429 ve 5xx).
func (e *APIError) Retryable() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= 500
}

func (c *Client) Complete(ctx context.Context, messages []Message, tools []ToolDef) (*Completion, error) {
	data, err := json.Marshal(chatRequest{Model: c.Model, Messages: messages, Tools: tools, ReasoningEffort: c.ReasoningEffort})
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return nil, &APIError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}

	var out chatResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if len(out.Choices) == 0 {
		return nil, fmt.Errorf("empty choices in response")
	}

	result := &Completion{Message: out.Choices[0].Message}
	if out.Usage != nil {
		result.Usage = *out.Usage
	}
	return result, nil
}
