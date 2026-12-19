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

type parseResult struct {
	Title  string
	DueAt  string
	Source string
}

// parseCacheKey caches only within one local calendar day: phrases like
// «завтра» resolve to the same date until midnight, while phrases that depend
// on the exact hour/minute are intentionally not cached.
func parseCacheKey(text string, loc *time.Location, now time.Time) (string, bool) {
	low := strings.ToLower(text)
	if strings.Contains(low, "через") && (strings.Contains(low, "час") || strings.Contains(low, "мин") || strings.Contains(low, "полчас")) {
		return "", false
	}
	return loc.String() + "|" + now.In(loc).Format("2006-01-02") + "|" + low, true
}

// parsePlan turns a free-form phrase into a plan draft. Planning phrases are a
// simple scenario, so a configured cheap model handles them; results are cached
// for repeated identical phrases within the same day. On any failure the
// deterministic heuristic parser is used so the endpoint always answers.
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

	userID := userIDFrom(r.Context())
	if !a.allowRate(w, r, userID) {
		return
	}

	loc := a.location(req.TZ)
	now := time.Now()
	key, cacheable := parseCacheKey(req.Text, loc, now)
	if cacheable {
		if cached, ok := a.parseCache.Get(key); ok {
			a.metrics.ObserveCache("plan_parse", true)
			writeJSON(w, http.StatusOK, parseResponse{Title: cached.Title, DueAt: cached.DueAt, Source: cached.Source})
			return
		}
		a.metrics.ObserveCache("plan_parse", false)
	}
	if !a.checkBudget(w, r, userID) {
		return
	}
	release, ok := a.acquireQueue(w, r)
	if !ok {
		return
	}
	defer release()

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
	modelClient := a.llm
	if a.cheapLLM != nil {
		modelClient = a.cheapLLM
	}
	var buf strings.Builder
	err := modelClient.Stream(ctx, []llm.Message{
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
	if source == "llm" && cacheable {
		a.parseCache.Set(key, parseResult{Title: resp.Title, DueAt: resp.DueAt, Source: resp.Source})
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
