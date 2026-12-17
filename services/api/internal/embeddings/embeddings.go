// Package embeddings calls an OpenAI-compatible /embeddings endpoint.
// Development uses Ollama (bge-m3); production uses the same gateway as the
// chat model (opencode-go/qwen3-embedding-8b).
package embeddings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"noteai/internal/metrics"
)

// Client is an OpenAI-compatible embeddings client.
type Client struct {
	BaseURL string
	APIKey  string
	Model   string
	// Extra holds gateway-specific headers (never sent to clients).
	Extra   map[string]string
	HTTP    *http.Client
	Metrics *metrics.Metrics
}

// New builds an embeddings client for the given endpoint.
func New(baseURL, apiKey, model string, timeout time.Duration) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Model:   model,
		HTTP:    &http.Client{Timeout: timeout},
	}
}

type embedRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embedResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Embed returns one vector per input string, preserving input order.
func (c *Client) Embed(ctx context.Context, inputs []string) (vecs [][]float32, err error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	start := time.Now()
	defer func() {
		c.Metrics.ObserveEmbedding(c.Model, err, time.Since(start))
	}()
	return c.embed(ctx, inputs)
}

func (c *Client) embed(ctx context.Context, inputs []string) ([][]float32, error) {
	body, err := json.Marshal(embedRequest{Model: c.Model, Input: inputs})
	if err != nil {
		return nil, fmt.Errorf("marshal embeddings: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build embeddings request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	for name, value := range c.Extra {
		switch strings.ToLower(name) {
		case "authorization", "content-type", "accept":
			continue
		}
		req.Header.Set(name, value)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embeddings request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("read embeddings response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embeddings http %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out embedResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse embeddings response: %w", err)
	}
	if out.Error != nil {
		return nil, fmt.Errorf("embeddings error: %s", out.Error.Message)
	}
	if len(out.Data) != len(inputs) {
		return nil, fmt.Errorf("embeddings returned %d vectors for %d inputs", len(out.Data), len(inputs))
	}
	vecs := make([][]float32, len(inputs))
	for i, item := range out.Data {
		_ = i
		idx := item.Index
		if idx < 0 || idx >= len(inputs) {
			return nil, fmt.Errorf("embeddings returned invalid index %d", idx)
		}
		if len(item.Embedding) == 0 {
			return nil, fmt.Errorf("embeddings returned an empty vector")
		}
		if vecs[idx] != nil {
			return nil, fmt.Errorf("embeddings returned duplicate index %d", idx)
		}
		vecs[idx] = item.Embedding
	}
	for i, v := range vecs {
		if v == nil {
			return nil, fmt.Errorf("embeddings missing vector for input %d", i)
		}
	}
	return vecs, nil
}
