// Package monitor defines the JSON contract of the internal monitoring API.
package monitor

import "time"

// Tokens aggregates prompt/completion tokens.
type Tokens struct {
	Prompt     int `json:"prompt"`
	Completion int `json:"completion"`
	Total      int `json:"total"`
}

// ModelStat is an aggregate per model.
type ModelStat struct {
	Model    string  `json:"model"`
	Requests int     `json:"requests"`
	Errors   int     `json:"errors"`
	CostUSD  float64 `json:"cost_usd"`
	Tokens   Tokens  `json:"tokens"`
}

// ToolStat is a tool call aggregate by tool and outcome.
type ToolStat struct {
	Tool    string `json:"tool"`
	Outcome string `json:"outcome"`
	Count   int    `json:"count"`
}

// ModelCall is one per-request observability record.
type ModelCall struct {
	ID               int64     `json:"id"`
	RunID            string    `json:"run_id"`
	Kind             string    `json:"kind"`
	Model            string    `json:"model"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	Estimated        bool      `json:"estimated"`
	CostUSD          float64   `json:"cost_usd"`
	DurationMS       int64     `json:"duration_ms"`
	Outcome          string    `json:"outcome"`
	ErrorType        string    `json:"error_type"`
	Attempts         int       `json:"attempts"`
	CreatedAt        time.Time `json:"created_at"`
}

// Overview is the aggregate answer to GET /api/v1/monitor/overview.
type Overview struct {
	From          time.Time   `json:"from"`
	To            time.Time   `json:"to"`
	Requests      int         `json:"requests"`
	Errors        int         `json:"errors"`
	Cancelled     int         `json:"cancelled"`
	ErrorRate     float64     `json:"error_rate"`
	Retries       int         `json:"retries"`
	CostUSD       float64     `json:"cost_usd"`
	Tokens        Tokens      `json:"tokens"`
	AvgDurationMS float64     `json:"avg_duration_ms"`
	P95DurationMS int64       `json:"p95_duration_ms"`
	Models        []ModelStat `json:"models"`
	Tools         []ToolStat  `json:"tools"`
}

// RequestsResponse is the answer to GET /api/v1/monitor/requests.
type RequestsResponse struct {
	Requests []ModelCall `json:"requests"`
}

// ToolsResponse is the answer to GET /api/v1/monitor/tools.
type ToolsResponse struct {
	Tools []ToolStat `json:"tools"`
}
