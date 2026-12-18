package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"noteai/internal/llm"
	"noteai/internal/planner"
	"noteai/internal/telemetry"
)

type parseRequest struct {
	Text string `json:"text"`
	TZ   string `json:"tz"`
}

type parseResponse struct {
	Title  string `json:"title"`
	DueAt  string `json:"due_at"`
	Source string `json:"source"`
}

// parsePlan turns a free-form phrase into a plan draft. The LLM is asked for
// strict JSON; if it fails or answers garbage, the heuristic parser is used so
// the endpoint always returns something the user can confirm.
func (a *API) parsePlan(w http.ResponseWriter, r *http.Request) {
	var req parseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" {
		writeErr(w, http.StatusBadRequest, "text is required")
		return
	}

	loc := a.location(req.TZ)
	now := time.Now()

	var (
		title  string
		due    *time.Time
		source = "heuristic"
	)

	system, user := planner.Prompt(req.Text, loc, now)
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.RequestTimeout)
	defer cancel()
	ctx = telemetry.WithRunID(ctx, telemetry.NewRunID())
	ctx = telemetry.WithKind(ctx, "plan_parse")
	var buf strings.Builder
	err := a.llm.Stream(ctx, []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}, func(text string) error {
		buf.WriteString(text)
		return nil
	})
	if err == nil {
		if t, d, ok := planner.ExtractLLM(buf.String(), loc, now); ok {
			title, due, source = t, d, "llm"
		} else {
			a.log.Warn("plan parse: llm answer is not valid json", "answer", buf.String())
		}
	} else {
		a.log.Warn("plan parse: llm failed, using heuristic", "err", err)
	}
	if source != "llm" {
		title, due = planner.Heuristic(req.Text, loc, now)
	}

	resp := parseResponse{Title: title, Source: source}
	if due != nil {
		resp.DueAt = due.Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, resp)
}

// location resolves tz (falling back to the configured default timezone).
func (a *API) location(tz string) *time.Location {
	names := []string{strings.TrimSpace(tz), a.cfg.DefaultTimezone, "UTC"}
	for _, name := range names {
		if name == "" {
			continue
		}
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.UTC
}
