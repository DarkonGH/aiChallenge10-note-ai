package observer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"noteai/internal/monitor"
)

// MonitorClient calls the internal monitoring API of Note AI.
type MonitorClient struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// NewMonitorClient builds a monitoring API client.
func NewMonitorClient(baseURL, token string, timeout time.Duration) *MonitorClient {
	return &MonitorClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		HTTP:    &http.Client{Timeout: timeout},
	}
}

func (c *MonitorClient) get(ctx context.Context, path string, params url.Values, dst any) error {
	if params == nil {
		params = url.Values{}
	}
	target := c.BaseURL + path
	if enc := params.Encode(); enc != "" {
		target += "?" + enc
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("monitor request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read monitor response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("monitor API status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode monitor response: %w", err)
	}
	return nil
}

func windowParams(from, to time.Time) url.Values {
	v := url.Values{}
	if !from.IsZero() {
		v.Set("from", from.UTC().Format(time.RFC3339))
	}
	if !to.IsZero() {
		v.Set("to", to.UTC().Format(time.RFC3339))
	}
	return v
}

// Overview fetches aggregate model/tool metrics for a period.
func (c *MonitorClient) Overview(ctx context.Context, from, to time.Time) (monitor.Overview, error) {
	var out monitor.Overview
	err := c.get(ctx, "/api/v1/monitor/overview", windowParams(from, to), &out)
	return out, err
}

// TopRequests fetches the most expensive or slowest requests.
func (c *MonitorClient) TopRequests(ctx context.Context, from, to time.Time, sortBy string, limit int) ([]monitor.ModelCall, error) {
	params := windowParams(from, to)
	if sortBy != "" {
		params.Set("sort", sortBy)
	}
	if limit <= 0 {
		limit = 10
	}
	params.Set("limit", strconv.Itoa(limit))
	var out monitor.RequestsResponse
	if err := c.get(ctx, "/api/v1/monitor/requests", params, &out); err != nil {
		return nil, err
	}
	return out.Requests, nil
}

// Tools fetches tool call counts for a period.
func (c *MonitorClient) Tools(ctx context.Context, from, to time.Time) ([]monitor.ToolStat, error) {
	var out monitor.ToolsResponse
	if err := c.get(ctx, "/api/v1/monitor/tools", windowParams(from, to), &out); err != nil {
		return nil, err
	}
	return out.Tools, nil
}

// QueryMetrics queries VictoriaMetrics through the monitoring API.
func (c *MonitorClient) QueryMetrics(ctx context.Context, query string, from, to time.Time, step string) (json.RawMessage, error) {
	params := windowParams(from, to)
	params.Set("query", query)
	if step != "" {
		params.Set("step", step)
	}
	var raw json.RawMessage
	if err := c.get(ctx, "/api/v1/monitor/metrics", params, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}
