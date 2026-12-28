// Package llm talks to an OpenAI-compatible chat completions endpoint.
// The same client works with Ollama (/v1) during development and with a
// cloud provider in production; only the base URL, key and model differ.
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"noteai/internal/metrics"
	"noteai/internal/telemetry"
)

// Message is one chat message. Assistant messages may carry tool calls and
// tool messages reference the call they answer.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// Tool describes a function the model may call.
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction is the function definition inside a tool.
type ToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// ToolCall is a function call produced by the model.
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction holds the name and raw JSON arguments of a call.
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ChatResult is the final state of one model turn.
type ChatResult struct {
	Content      string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        telemetry.Usage
	Attempts     int
}

type httpError struct {
	Status int
	Body   string
}

func (e *httpError) Error() string {
	return fmt.Sprintf("llm http %d: %s", e.Status, e.Body)
}

// Client is an OpenAI-compatible streaming client.
type Client struct {
	BaseURL string
	APIKey  string
	Model   string
	// Extra headers are gateway specific (for example a routing header that
	// opencode.ai needs next to the bearer token). They never reach the client.
	Extra   map[string]string
	HTTP    *http.Client
	Metrics *metrics.Metrics
	Tracker *telemetry.Tracker
	// ReasoningEffort is sent when non-empty (for example "none" for cheap
	// simple scenarios on reasoning-capable models).
	ReasoningEffort string
	// AttemptTimeout bounds one model attempt; zero uses the HTTP timeout.
	AttemptTimeout time.Duration
	// MaxAttempts is the total attempt budget (default 2).
	MaxAttempts int
}

// New builds a client for the given endpoint.
func New(baseURL, apiKey, model string, timeout time.Duration) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Model:   model,
		HTTP:    &http.Client{Timeout: timeout},
	}
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatRequest struct {
	Model           string         `json:"model"`
	Messages        []Message      `json:"messages"`
	Tools           []Tool         `json:"tools,omitempty"`
	Stream          bool           `json:"stream"`
	StreamOptions   *streamOptions `json:"stream_options,omitempty"`
	Temperature     float64        `json:"temperature"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
}

type streamToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type streamChunk struct {
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
	Choices []struct {
		Delta struct {
			Content   string           `json:"content"`
			ToolCalls []streamToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// Stream sends messages to the model and calls onDelta for every text chunk.
// It returns nil after the stream ends normally, or an error if the provider
// failed or the caller stopped the stream.
func (c *Client) Stream(ctx context.Context, messages []Message, onDelta func(string) error) error {
	_, err := c.StreamChat(ctx, messages, nil, onDelta)
	return err
}

// StreamChat streams one model turn with optional tools and returns the
// accumulated text and tool calls. Text fragments are delivered through
// onDelta while tool call arguments are collected until the turn finishes.
func (c *Client) StreamChat(ctx context.Context, messages []Message, tools []Tool, onDelta func(string) error) (result *ChatResult, err error) {
	start := time.Now()
	maxAttempts := c.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 2
	}
	var attempts int
	for {
		attempts++
		emitted := false
		wrapped := func(text string) error {
			emitted = true
			return onDelta(text)
		}
		attemptCtx := ctx
		cancelAttempt := func() {}
		if c.AttemptTimeout > 0 {
			attemptCtx, cancelAttempt = context.WithTimeout(ctx, c.AttemptTimeout)
		}
		result, err = c.streamChat(attemptCtx, messages, tools, wrapped)
		cancelAttempt()
		if err == nil || emitted || attempts >= maxAttempts || !retryable(err) || ctx.Err() != nil {
			break
		}
		reason := retryReason(err)
		if c.Tracker != nil {
			c.Tracker.ObserveRetry("llm", c.Model, reason)
		} else {
			c.Metrics.ObserveLLMRetry(c.Model, reason)
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			err = ctx.Err()
			result = nil
			goto done
		case <-timer.C:
		}
	}
done:
	elapsed := time.Since(start)
	var usage telemetry.Usage
	if result != nil {
		usage = result.Usage
	}
	if usage.TotalTokens == 0 {
		usage = estimateUsage(messages, result)
	}
	if result != nil {
		result.Attempts = attempts
		result.Usage = usage
	}
	c.Metrics.ObserveLLM(c.Model, err, elapsed)
	if c.Tracker != nil {
		c.Tracker.RecordLLM(ctx, telemetry.KindFrom(ctx, "ask"), c.Model, usage, elapsed, err, attempts)
	}
	return result, err
}

func retryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var he *httpError
	if errors.As(err, &he) {
		return he.Status == 429 || he.Status >= 500
	}
	if strings.Contains(err.Error(), "llm error:") {
		return false
	}
	return true
}

// StatusCode returns the provider HTTP status carried by an LLM request
// error, if the failure came from a non-200 response.
func StatusCode(err error) (int, bool) {
	var he *httpError
	if errors.As(err, &he) {
		return he.Status, true
	}
	return 0, false
}

// UserMessage maps transport and provider failures to a short, actionable
// Russian message that is safe to show in the UI.
func UserMessage(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "Генерация остановлена."
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Модель не ответила вовремя. Попробуйте повторить запрос чуть позже."
	}
	var he *httpError
	if errors.As(err, &he) {
		switch {
		case he.Status == 429:
			return "Модель временно перегружена (HTTP 429). Попробуйте повторить запрос через несколько секунд."
		case he.Status >= 500:
			return fmt.Sprintf("Модель сейчас недоступна (HTTP %d). Повторы не помогли — попробуйте ещё раз чуть позже.", he.Status)
		default:
			return fmt.Sprintf("Модель отклонила запрос (HTTP %d). Попробуйте переформулировать вопрос.", he.Status)
		}
	}
	msg := err.Error()
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "Client.Timeout") || strings.Contains(msg, "deadline exceeded") {
		return "Модель не ответила вовремя. Попробуйте повторить запрос чуть позже."
	}
	if strings.Contains(msg, "llm error:") {
		return "Модель вернула ошибку. Попробуйте переформулировать запрос или повторить чуть позже."
	}
	return "Не удалось связаться с моделью. Проверьте соединение и повторите запрос чуть позже."
}

func retryReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var he *httpError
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

func estimateUsage(messages []Message, result *ChatResult) telemetry.Usage {
	chars := 0
	for _, m := range messages {
		chars += len([]rune(m.Content)) + len([]rune(m.Role))
		for _, tc := range m.ToolCalls {
			chars += len([]rune(tc.Function.Name)) + len([]rune(tc.Function.Arguments))
		}
	}
	prompt := chars / 4
	if prompt < 1 && chars > 0 {
		prompt = 1
	}
	completion := 0
	if result != nil {
		completion = len([]rune(result.Content)) / 4
		for _, tc := range result.ToolCalls {
			completion += (len([]rune(tc.Function.Name)) + len([]rune(tc.Function.Arguments))) / 4
		}
		if completion < 1 && (result.Content != "" || len(result.ToolCalls) > 0) {
			completion = 1
		}
	}
	if prompt == 0 && completion == 0 {
		return telemetry.Usage{}
	}
	return telemetry.Usage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      prompt + completion,
		Estimated:        true,
	}
}

func (c *Client) streamChat(ctx context.Context, messages []Message, tools []Tool, onDelta func(string) error) (*ChatResult, error) {
	body, err := json.Marshal(chatRequest{
		Model:           c.Model,
		Messages:        messages,
		Tools:           tools,
		Stream:          true,
		StreamOptions:   &streamOptions{IncludeUsage: true},
		Temperature:     0.3,
		ReasoningEffort: c.ReasoningEffort,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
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
		return nil, fmt.Errorf("llm request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, &httpError{Status: resp.StatusCode, Body: strings.TrimSpace(string(snippet))}
	}

	type accum struct {
		id, typ, name string
		args          strings.Builder
	}
	var (
		result ChatResult
		calls  = map[int]*accum{}
	)
	finalize := func() *ChatResult {
		indexes := make([]int, 0, len(calls))
		for idx := range calls {
			indexes = append(indexes, idx)
		}
		sort.Ints(indexes)
		result.ToolCalls = make([]ToolCall, 0, len(indexes))
		for _, idx := range indexes {
			acc := calls[idx]
			typ := acc.typ
			if typ == "" {
				typ = "function"
			}
			result.ToolCalls = append(result.ToolCalls, ToolCall{
				ID:   acc.id,
				Type: typ,
				Function: ToolCallFunction{
					Name:      acc.name,
					Arguments: acc.args.String(),
				},
			})
		}
		return &result
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			return finalize(), nil
		}

		var chunk streamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			// A provider may send comments or keep-alives; skip unparsable lines.
			continue
		}
		if chunk.Error != nil {
			return nil, fmt.Errorf("llm error: %s", chunk.Error.Message)
		}
		if chunk.Usage != nil {
			result.Usage = telemetry.Usage{
				PromptTokens:     chunk.Usage.PromptTokens,
				CompletionTokens: chunk.Usage.CompletionTokens,
				TotalTokens:      chunk.Usage.TotalTokens,
			}
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if choice.FinishReason != nil {
			result.FinishReason = *choice.FinishReason
		}
		if text := choice.Delta.Content; text != "" {
			result.Content += text
			if err := onDelta(text); err != nil {
				return nil, err
			}
		}
		for _, tc := range choice.Delta.ToolCalls {
			acc := calls[tc.Index]
			if acc == nil {
				acc = &accum{}
				calls[tc.Index] = acc
			}
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Type != "" {
				acc.typ = tc.Type
			}
			if tc.Function.Name != "" {
				acc.name = tc.Function.Name
			}
			acc.args.WriteString(tc.Function.Arguments)
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("read stream: %w", err)
	}
	return finalize(), nil
}
