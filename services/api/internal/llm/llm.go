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

type chatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Tools       []Tool    `json:"tools,omitempty"`
	Stream      bool      `json:"stream"`
	Temperature float64   `json:"temperature"`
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
	defer func() {
		c.Metrics.ObserveLLM(c.Model, err, time.Since(start))
	}()
	return c.streamChat(ctx, messages, tools, onDelta)
}

func (c *Client) streamChat(ctx context.Context, messages []Message, tools []Tool, onDelta func(string) error) (*ChatResult, error) {
	body, err := json.Marshal(chatRequest{
		Model:       c.Model,
		Messages:    messages,
		Tools:       tools,
		Stream:      true,
		Temperature: 0.3,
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
		return nil, fmt.Errorf("llm http %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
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
