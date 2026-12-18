package observer

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSummarizeMetricsSurfacesSingleDip(t *testing.T) {
	base := time.Date(2026, 12, 18, 19, 8, 0, 0, time.UTC)
	values := make([][]any, 0, 12)
	zeroAt := ""
	for i := 0; i < 12; i++ {
		v := 1.0
		ts := base.Add(time.Duration(i) * 30 * time.Second)
		if i == 6 {
			v = 0
			zeroAt = ts.Format(time.RFC3339)
		}
		values = append(values, []any{float64(ts.Unix()), "1"})
		_ = v
	}
	// Put the dip into the string value at i=6.
	values[6][1] = "0"
	raw, _ := json.Marshal(map[string]any{
		"status": "success",
		"data": map[string]any{
			"resultType": "matrix",
			"result": []any{map[string]any{
				"metric": map[string]string{"name": "nginx.service", "state": "active"},
				"values": values,
			}},
		},
	})
	out := summarizeMetrics(raw)
	sum, ok := out.(metricsSummary)
	if !ok || len(sum.Series) != 1 {
		t.Fatalf("bad summary: %#v", out)
	}
	s := sum.Series[0]
	if s.Samples != 12 || s.Min != 0 || s.Max != 1 || s.First != 1 || s.Last != 1 || s.Changes != 2 {
		t.Fatalf("dip not surfaced: %+v", s)
	}
	if s.MinAt != zeroAt {
		t.Fatalf("min_at = %q, want %q", s.MinAt, zeroAt)
	}
	if len(s.Points) != 12 {
		t.Fatalf("short series should keep points, got %d", len(s.Points))
	}
}

func TestSummarizeMetricsEmptyAndError(t *testing.T) {
	if out := summarizeMetrics(json.RawMessage(`{"status":"success","data":{"resultType":"matrix","result":[]}}`)); out.(metricsSummary).Note == "" {
		t.Fatal("expected note for empty series")
	}
	out := summarizeMetrics(json.RawMessage(`{"status":"error","error":"bad query"}`))
	m, ok := out.(map[string]any)
	if !ok || m["error"] != "bad query" {
		t.Fatalf("error passthrough failed: %#v", out)
	}
}
