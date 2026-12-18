package store

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"noteai/internal/monitor"
	"noteai/internal/telemetry"
)

// RecordModelCall persists one per-request observability record.
func (s *Store) RecordModelCall(ctx context.Context, call telemetry.ModelCall) error {
	created := call.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	attempts := call.Attempts
	if attempts <= 0 {
		attempts = 1
	}
	estimated := 0
	if call.Estimated {
		estimated = 1
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO model_calls
		 (run_id, kind, model, prompt_tokens, completion_tokens, total_tokens, estimated,
		  cost_usd, duration_ms, outcome, error_type, attempts, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		call.RunID, call.Kind, call.Model, call.PromptTokens, call.CompletionTokens, call.TotalTokens,
		estimated, call.CostUSD, call.DurationMS, call.Outcome, call.ErrorType, attempts, created.UTC().UnixMilli(),
	); err != nil {
		return fmt.Errorf("insert model call: %w", err)
	}
	return nil
}

// RecordToolCall persists one agent tool call for period summaries.
func (s *Store) RecordToolCall(ctx context.Context, runID, tool, outcome string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO tool_calls (run_id, tool, outcome, created_at) VALUES (?, ?, ?, ?)`,
		runID, tool, outcome, at.UTC().UnixMilli()); err != nil {
		return fmt.Errorf("insert tool call: %w", err)
	}
	return nil
}

// ModelCallSummary aggregates model_calls and tool_calls for the period
// [from, to).
func (s *Store) ModelCallSummary(ctx context.Context, from, to time.Time) (monitor.Overview, error) {
	var out monitor.Overview
	rows, err := s.db.QueryContext(ctx,
		`SELECT model, prompt_tokens, completion_tokens, total_tokens, cost_usd, duration_ms, outcome, attempts
		 FROM model_calls WHERE created_at >= ? AND created_at < ?`,
		from.UTC().UnixMilli(), to.UTC().UnixMilli())
	if err != nil {
		return out, fmt.Errorf("query model calls: %w", err)
	}
	defer rows.Close()

	var (
		durations []int64
		totalDur  int64
		byModel   = map[string]*monitor.ModelStat{}
	)
	for rows.Next() {
		var (
			model                     string
			prompt, completion, total int
			cost                      float64
			durationMS                int64
			outcome                   string
			attempts                  int
		)
		if err := rows.Scan(&model, &prompt, &completion, &total, &cost, &durationMS, &outcome, &attempts); err != nil {
			return out, fmt.Errorf("scan model call: %w", err)
		}
		out.Requests++
		if outcome == "error" {
			out.Errors++
		}
		if outcome == "cancelled" {
			out.Cancelled++
		}
		if attempts > 1 {
			out.Retries += attempts - 1
		}
		out.CostUSD += cost
		out.Tokens.Prompt += prompt
		out.Tokens.Completion += completion
		out.Tokens.Total += total
		durations = append(durations, durationMS)
		totalDur += durationMS
		st := byModel[model]
		if st == nil {
			st = &monitor.ModelStat{Model: model}
			byModel[model] = st
		}
		st.Requests++
		if outcome == "error" {
			st.Errors++
		}
		st.CostUSD += cost
		st.Tokens.Prompt += prompt
		st.Tokens.Completion += completion
		st.Tokens.Total += total
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if out.Requests > 0 {
		out.ErrorRate = float64(out.Errors) / float64(out.Requests)
		out.AvgDurationMS = float64(totalDur) / float64(out.Requests)
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		idx := int(math.Ceil(0.95*float64(len(durations)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(durations) {
			idx = len(durations) - 1
		}
		out.P95DurationMS = durations[idx]
	}
	for _, st := range byModel {
		out.Models = append(out.Models, *st)
	}
	sort.Slice(out.Models, func(i, j int) bool {
		if out.Models[i].CostUSD != out.Models[j].CostUSD {
			return out.Models[i].CostUSD > out.Models[j].CostUSD
		}
		return out.Models[i].Model < out.Models[j].Model
	})
	tools, err := s.ToolCallStats(ctx, from, to)
	if err != nil {
		return out, err
	}
	out.Tools = tools
	return out, nil
}

// TopModelCalls returns the most expensive or slowest requests in [from, to).
func (s *Store) TopModelCalls(ctx context.Context, from, to time.Time, sortBy string, limit int) ([]monitor.ModelCall, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	order := "cost_usd DESC, duration_ms DESC, id DESC"
	if sortBy == "duration" || sortBy == "slow" {
		order = "duration_ms DESC, cost_usd DESC, id DESC"
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, run_id, kind, model, prompt_tokens, completion_tokens, total_tokens,
		        estimated, cost_usd, duration_ms, outcome, error_type, attempts, created_at
		 FROM model_calls WHERE created_at >= ? AND created_at < ?
		 ORDER BY `+order+` LIMIT ?`,
		from.UTC().UnixMilli(), to.UTC().UnixMilli(), limit)
	if err != nil {
		return nil, fmt.Errorf("query top model calls: %w", err)
	}
	defer rows.Close()
	return scanModelCalls(rows)
}

// ListModelCalls returns recent calls in [from, to), newest first.
func (s *Store) ListModelCalls(ctx context.Context, from, to time.Time, limit int) ([]monitor.ModelCall, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, run_id, kind, model, prompt_tokens, completion_tokens, total_tokens,
		        estimated, cost_usd, duration_ms, outcome, error_type, attempts, created_at
		 FROM model_calls WHERE created_at >= ? AND created_at < ?
		 ORDER BY created_at DESC, id DESC LIMIT ?`,
		from.UTC().UnixMilli(), to.UTC().UnixMilli(), limit)
	if err != nil {
		return nil, fmt.Errorf("list model calls: %w", err)
	}
	defer rows.Close()
	return scanModelCalls(rows)
}

func scanModelCalls(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]monitor.ModelCall, error) {
	out := []monitor.ModelCall{}
	for rows.Next() {
		var (
			c         monitor.ModelCall
			estimated int
			created   int64
		)
		if err := rows.Scan(&c.ID, &c.RunID, &c.Kind, &c.Model, &c.PromptTokens, &c.CompletionTokens,
			&c.TotalTokens, &estimated, &c.CostUSD, &c.DurationMS, &c.Outcome, &c.ErrorType,
			&c.Attempts, &created); err != nil {
			return nil, err
		}
		c.Estimated = estimated != 0
		c.CreatedAt = time.UnixMilli(created).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// ToolCallStats aggregates agent tool calls in [from, to).
func (s *Store) ToolCallStats(ctx context.Context, from, to time.Time) ([]monitor.ToolStat, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT tool, outcome, COUNT(*) FROM tool_calls
		 WHERE created_at >= ? AND created_at < ?
		 GROUP BY tool, outcome ORDER BY COUNT(*) DESC, tool ASC, outcome ASC`,
		from.UTC().UnixMilli(), to.UTC().UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("query tool calls: %w", err)
	}
	defer rows.Close()
	out := []monitor.ToolStat{}
	for rows.Next() {
		var t monitor.ToolStat
		if err := rows.Scan(&t.Tool, &t.Outcome, &t.Count); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
