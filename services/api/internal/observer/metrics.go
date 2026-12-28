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
)

// VMClient queries VictoriaMetrics directly. Unlike MonitorClient it does not
// depend on the note-ai API, so the observer can detect note-ai outages.
type VMClient struct {
	BaseURL string
	HTTP    *http.Client
}

// NewVMClient builds a direct VictoriaMetrics client.
func NewVMClient(baseURL string, timeout time.Duration) *VMClient {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &VMClient{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		HTTP:    &http.Client{Timeout: timeout},
	}
}

// QueryValue executes an instant query and returns the first scalar value.
func (c *VMClient) QueryValue(ctx context.Context, query string) (float64, error) {
	if c == nil || c.BaseURL == "" {
		return 0, fmt.Errorf("VictoriaMetrics URL is not configured")
	}
	params := url.Values{}
	params.Set("query", query)
	target := c.BaseURL + "/api/v1/query?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("VictoriaMetrics request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, fmt.Errorf("read VictoriaMetrics response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("VictoriaMetrics status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Value []any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, fmt.Errorf("decode VictoriaMetrics response: %w", err)
	}
	if out.Status != "success" {
		if out.Error != "" {
			return 0, fmt.Errorf("VictoriaMetrics query failed: %s", out.Error)
		}
		return 0, fmt.Errorf("VictoriaMetrics query status %q", out.Status)
	}
	if len(out.Data.Result) == 0 || len(out.Data.Result[0].Value) < 2 {
		return 0, fmt.Errorf("VictoriaMetrics returned no data for %s", query)
	}
	switch v := out.Data.Result[0].Value[1].(type) {
	case string:
		parsed, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, fmt.Errorf("parse VictoriaMetrics value %q: %w", v, err)
		}
		return parsed, nil
	case float64:
		return v, nil
	default:
		return 0, fmt.Errorf("unexpected VictoriaMetrics value type %T", v)
	}
}
