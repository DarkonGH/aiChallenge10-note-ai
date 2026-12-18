package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"noteai/internal/auth"
	"noteai/internal/monitor"
)

const (
	defaultMonitorWindow = time.Hour
	maxMonitorWindow     = 90 * 24 * time.Hour
)

func (a *API) requireObserver(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.ObserverToken == "" {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		if !auth.EqualSecret(bearerToken(r), a.cfg.ObserverToken) {
			writeErr(w, http.StatusUnauthorized, "invalid observer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) monitorWindow(r *http.Request) (time.Time, time.Time, error) {
	now := time.Now().UTC()
	to := now
	from := now.Add(-defaultMonitorWindow)
	if raw := strings.TrimSpace(r.URL.Query().Get("to")); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("to must be RFC3339")
		}
		to = t.UTC()
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("from")); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("from must be RFC3339")
		}
		from = t.UTC()
	} else {
		from = to.Add(-defaultMonitorWindow)
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, fmt.Errorf("from must be before to")
	}
	if to.Sub(from) > maxMonitorWindow {
		return time.Time{}, time.Time{}, fmt.Errorf("window is too large (max 90 days)")
	}
	return from, to, nil
}

func (a *API) monitorOverview(w http.ResponseWriter, r *http.Request) {
	from, to, err := a.monitorWindow(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	overview, err := a.store.ModelCallSummary(r.Context(), from, to)
	if err != nil {
		a.log.Error("monitor overview", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot build overview")
		return
	}
	overview.From = from
	overview.To = to
	writeJSON(w, http.StatusOK, overview)
}

func (a *API) monitorRequests(w http.ResponseWriter, r *http.Request) {
	from, to, err := a.monitorWindow(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	limit := 10
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	calls, err := a.store.TopModelCalls(r.Context(), from, to, sortBy, limit)
	if err != nil {
		a.log.Error("monitor requests", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot list requests")
		return
	}
	writeJSON(w, http.StatusOK, monitor.RequestsResponse{Requests: calls})
}

func (a *API) monitorTools(w http.ResponseWriter, r *http.Request) {
	from, to, err := a.monitorWindow(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	tools, err := a.store.ToolCallStats(r.Context(), from, to)
	if err != nil {
		a.log.Error("monitor tools", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot list tools")
		return
	}
	writeJSON(w, http.StatusOK, monitor.ToolsResponse{Tools: tools})
}

func (a *API) monitorMetrics(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("query"))
	if query == "" {
		writeErr(w, http.StatusBadRequest, "query is required")
		return
	}
	if len(query) > 1500 {
		writeErr(w, http.StatusBadRequest, "query is too long")
		return
	}
	from, to, err := a.monitorWindow(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	step := strings.TrimSpace(r.URL.Query().Get("step"))
	if step == "" {
		step = "30s"
	}
	if a.cfg.VMBaseURL == "" {
		writeErr(w, http.StatusBadGateway, "monitoring metrics backend is not configured")
		return
	}
	params := url.Values{}
	params.Set("query", query)
	params.Set("start", strconv.FormatInt(from.Unix(), 10))
	params.Set("end", strconv.FormatInt(to.Unix(), 10))
	params.Set("step", step)
	target := strings.TrimRight(a.cfg.VMBaseURL, "/") + "/api/v1/query_range?" + params.Encode()
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "cannot build metrics query")
		return
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		a.log.Warn("monitor metrics query", "err", err)
		writeErr(w, http.StatusBadGateway, "monitoring metrics backend is unavailable")
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		writeErr(w, http.StatusBadGateway, "cannot read metrics response")
		return
	}
	if resp.StatusCode != http.StatusOK {
		a.log.Warn("monitor metrics backend status", "status", resp.StatusCode)
		writeErr(w, http.StatusBadGateway, "monitoring metrics backend returned an error")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (a *API) monitorHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": time.Now().UTC()})
}

var _ = json.Valid
