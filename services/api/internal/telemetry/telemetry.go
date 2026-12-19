// Package telemetry records per-model-call usage, cost and outcomes.
package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"noteai/internal/metrics"
)

// Usage holds token counts of one model request. Estimated is true when the
// provider did not return usage and the counts were approximated locally.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	Estimated        bool
}

// Pricing is a per-million-tokens tariff used to estimate request cost.
// ModelPrice overrides the default per-1M token prices for one model.
type ModelPrice struct {
	InputPer1M  float64
	OutputPer1M float64
}

type Pricing struct {
	InputPer1M     float64
	OutputPer1M    float64
	EmbeddingPer1M float64
	ModelPrices    map[string]ModelPrice
}

func (p Pricing) llmPrice(model string) (float64, float64) {
	if price, ok := p.ModelPrices[model]; ok {
		return price.InputPer1M, price.OutputPer1M
	}
	return p.InputPer1M, p.OutputPer1M
}

// ModelCall is one per-request observability record (no prompts or answers).
type ModelCall struct {
	RunID            string
	Kind             string
	Model            string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	Estimated        bool
	CostUSD          float64
	DurationMS       int64
	Outcome          string
	ErrorType        string
	Attempts         int
	CreatedAt        time.Time
}

// Sink persists per-request records.
type Sink interface {
	RecordModelCall(ctx context.Context, call ModelCall) error
}

// Tracker computes cost, updates Prometheus metrics and writes the request to
// a Sink if configured.
type Tracker struct {
	Metrics *metrics.Metrics
	Pricing Pricing
	Sink    Sink
}

type ctxKey string

const (
	runIDKey ctxKey = "telemetry_run_id"
	kindKey  ctxKey = "telemetry_kind"
)

// WithRunID attaches an ask/operation id to the context.
func WithRunID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, runIDKey, id)
}

// RunIDFrom returns the operation id from the context.
func RunIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(runIDKey).(string); ok {
		return v
	}
	return ""
}

// WithKind attaches the call kind (ask, plan_parse, embedding_query, ...).
func WithKind(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, kindKey, kind)
}

// KindFrom returns the call kind or fallback when unset.
func KindFrom(ctx context.Context, fallback string) string {
	if v, ok := ctx.Value(kindKey).(string); ok && v != "" {
		return v
	}
	return fallback
}

// NewRunID generates a random operation id.
func NewRunID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(buf)
}

func (t *Tracker) cost(usage Usage, inputPrice, outputPrice float64) float64 {
	return (float64(usage.PromptTokens)*inputPrice + float64(usage.CompletionTokens)*outputPrice) / 1_000_000
}

func errorType(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "error"
}

func outcome(err error) string {
	if err == nil {
		return "ok"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "error"
}

func (t *Tracker) record(ctx context.Context, call ModelCall) {
	if t == nil {
		return
	}
	if t.Sink != nil {
		_ = t.Sink.RecordModelCall(ctx, call)
	}
}

// RecordLLM records one finished LLM request including retries and cost.
func (t *Tracker) RecordLLM(ctx context.Context, kind, model string, usage Usage, elapsed time.Duration, err error, attempts int) {
	if t == nil {
		return
	}
	if kind == "" {
		kind = KindFrom(ctx, "ask")
	}
	if attempts <= 0 {
		attempts = 1
	}
	out := outcome(err)
	inPrice, outPrice := t.Pricing.llmPrice(model)
	cost := t.cost(usage, inPrice, outPrice)
	if t.Metrics != nil {
		t.Metrics.ObserveLLMTokens(model, usage.PromptTokens, usage.CompletionTokens)
		t.Metrics.ObserveLLMCost(model, cost)
		if err != nil {
			t.Metrics.ObserveLLMError(model, out)
		}
	}
	t.record(ctx, ModelCall{
		RunID:            RunIDFrom(ctx),
		Kind:             kind,
		Model:            model,
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		TotalTokens:      usage.TotalTokens,
		Estimated:        usage.Estimated,
		CostUSD:          cost,
		DurationMS:       elapsed.Milliseconds(),
		Outcome:          out,
		ErrorType:        errorType(err),
		Attempts:         attempts,
		CreatedAt:        time.Now().UTC(),
	})
}

// RecordEmbedding records one finished embeddings request.
func (t *Tracker) RecordEmbedding(ctx context.Context, kind, model string, usage Usage, elapsed time.Duration, err error, attempts int) {
	if t == nil {
		return
	}
	if kind == "" {
		kind = KindFrom(ctx, "embedding")
	}
	if attempts <= 0 {
		attempts = 1
	}
	out := outcome(err)
	cost := float64(usage.PromptTokens) * t.Pricing.EmbeddingPer1M / 1_000_000
	if t.Metrics != nil {
		t.Metrics.ObserveEmbeddingTokens(model, usage.PromptTokens)
		t.Metrics.ObserveEmbeddingCost(model, cost)
		if err != nil {
			t.Metrics.ObserveEmbeddingError(model, out)
		}
	}
	t.record(ctx, ModelCall{
		RunID:            RunIDFrom(ctx),
		Kind:             kind,
		Model:            model,
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: 0,
		TotalTokens:      usage.TotalTokens,
		Estimated:        usage.Estimated,
		CostUSD:          cost,
		DurationMS:       elapsed.Milliseconds(),
		Outcome:          out,
		ErrorType:        errorType(err),
		Attempts:         attempts,
		CreatedAt:        time.Now().UTC(),
	})
}

// ObserveRetry records one retry attempt in metrics.
func (t *Tracker) ObserveRetry(kind, model, reason string) {
	if t == nil || t.Metrics == nil {
		return
	}
	if kind == "embedding" {
		t.Metrics.ObserveEmbeddingRetry(model, reason)
		return
	}
	t.Metrics.ObserveLLMRetry(model, reason)
}
