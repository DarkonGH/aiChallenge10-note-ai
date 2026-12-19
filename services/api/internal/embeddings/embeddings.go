// Package embeddings calls an OpenAI-compatible /embeddings endpoint.
// Development uses Ollama (bge-m3); production uses the same gateway as the
// chat model (opencode-go/qwen3-embedding-8b).
package embeddings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"noteai/internal/cache"
	"noteai/internal/metrics"
	"noteai/internal/telemetry"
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
	Tracker *telemetry.Tracker
	Cache   *cache.Cache[[]float32]
}

type embedHTTPError struct {
	Status int
	Body   string
}

func (e *embedHTTPError) Error() string {
	return fmt.Sprintf("embeddings http %d: %s", e.Status, e.Body)
}

// New builds an embeddings client for the given endpoint.
func New(baseURL, apiKey, model string, timeout time.Duration) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Model:   model,
		HTTP:    &http.Client{Timeout: timeout},
		Cache:   cache.New[[]float32](30*time.Minute, 2048),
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
	Usage *struct {
		PromptTokens int `json:"prompt_tokens"`
		TotalTokens  int `json:"total_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Embed returns one vector per input string, preserving input order.
// Identical inputs (within the batch or across requests) are served from the
// in-memory TTL cache, so repeated RAG queries and unchanged chunks do not
// call the embeddings endpoint again.
func (c *Client) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	if c.Cache == nil {
		return c.embedUncached(ctx, inputs)
	}
	vecs := make([][]float32, len(inputs))
	misses := make([]string, 0, len(inputs))
	positions := make(map[string][]int, len(inputs))
	for i, text := range inputs {
		key := c.Model + "\n" + text
		if v, ok := c.Cache.Get(key); ok {
			vecs[i] = v
			c.Metrics.ObserveCache("embedding", true)
			continue
		}
		c.Metrics.ObserveCache("embedding", false)
		if _, seen := positions[key]; !seen {
			misses = append(misses, text)
		}
		positions[key] = append(positions[key], i)
	}
	if len(misses) == 0 {
		return vecs, nil
	}
	got, err := c.embedUncached(ctx, misses)
	if err != nil {
		return nil, err
	}
	for j, text := range misses {
		key := c.Model + "\n" + text
		vec := got[j]
		c.Cache.Set(key, vec)
		for _, i := range positions[key] {
			vecs[i] = vec
		}
	}
	return vecs, nil
}

func (c *Client) embedUncached(ctx context.Context, inputs []string) (vecs [][]float32, err error) {
	start := time.Now()
	const maxAttempts = 2
	var attempts int
	var usage telemetry.Usage
	for {
		attempts++
		vecs, usage, err = c.embed(ctx, inputs)
		if err == nil || attempts >= maxAttempts || !retryableEmbed(err) || ctx.Err() != nil {
			break
		}
		reason := retryReasonEmbed(err)
		if c.Tracker != nil {
			c.Tracker.ObserveRetry("embedding", c.Model, reason)
		} else {
			c.Metrics.ObserveEmbeddingRetry(c.Model, reason)
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			err = ctx.Err()
			vecs = nil
			goto done
		case <-timer.C:
		}
	}
done:
	elapsed := time.Since(start)
	c.Metrics.ObserveEmbedding(c.Model, err, elapsed)
	if c.Tracker != nil {
		c.Tracker.RecordEmbedding(ctx, telemetry.KindFrom(ctx, "embedding"), c.Model, usage, elapsed, err, attempts)
	}
	return vecs, err
}

func retryableEmbed(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var he *embedHTTPError
	if errors.As(err, &he) {
		return he.Status == 429 || he.Status >= 500
	}
	if strings.Contains(err.Error(), "embeddings error:") {
		return false
	}
	return true
}

func retryReasonEmbed(err error) string {
	var he *embedHTTPError
	if errors.As(err, &he) {
		if he.Status == 429 {
			return "http_429"
		}
		if he.Status >= 500 {
			return "http_5xx"
		}
		return "http"
	}
	return "network"
}

func estimateEmbedUsage(inputs []string) telemetry.Usage {
	chars := 0
	for _, in := range inputs {
		chars += len([]rune(in))
	}
	tokens := chars / 4
	if tokens < 1 && chars > 0 {
		tokens = 1
	}
	return telemetry.Usage{PromptTokens: tokens, TotalTokens: tokens, Estimated: true}
}

func (c *Client) embed(ctx context.Context, inputs []string) ([][]float32, telemetry.Usage, error) {
	body, err := json.Marshal(embedRequest{Model: c.Model, Input: inputs})
	if err != nil {
		return nil, telemetry.Usage{}, fmt.Errorf("marshal embeddings: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, telemetry.Usage{}, fmt.Errorf("build embeddings request: %w", err)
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
		return nil, telemetry.Usage{}, fmt.Errorf("embeddings request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, telemetry.Usage{}, fmt.Errorf("read embeddings response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, telemetry.Usage{}, &embedHTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	var out embedResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, telemetry.Usage{}, fmt.Errorf("parse embeddings response: %w", err)
	}
	if out.Error != nil {
		return nil, telemetry.Usage{}, fmt.Errorf("embeddings error: %s", out.Error.Message)
	}
	if len(out.Data) != len(inputs) {
		return nil, telemetry.Usage{}, fmt.Errorf("embeddings returned %d vectors for %d inputs", len(out.Data), len(inputs))
	}
	vecs := make([][]float32, len(inputs))
	for i, item := range out.Data {
		_ = i
		idx := item.Index
		if idx < 0 || idx >= len(inputs) {
			return nil, telemetry.Usage{}, fmt.Errorf("embeddings returned invalid index %d", idx)
		}
		if len(item.Embedding) == 0 {
			return nil, telemetry.Usage{}, fmt.Errorf("embeddings returned an empty vector")
		}
		if vecs[idx] != nil {
			return nil, telemetry.Usage{}, fmt.Errorf("embeddings returned duplicate index %d", idx)
		}
		vecs[idx] = item.Embedding
	}
	for i, v := range vecs {
		if v == nil {
			return nil, telemetry.Usage{}, fmt.Errorf("embeddings missing vector for input %d", i)
		}
	}
	usage := estimateEmbedUsage(inputs)
	if out.Usage != nil && (out.Usage.TotalTokens > 0 || out.Usage.PromptTokens > 0) {
		prompt := out.Usage.PromptTokens
		if prompt == 0 {
			prompt = out.Usage.TotalTokens
		}
		total := out.Usage.TotalTokens
		if total == 0 {
			total = prompt
		}
		usage = telemetry.Usage{PromptTokens: prompt, TotalTokens: total}
	}
	return vecs, usage, nil
}
