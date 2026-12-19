package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"noteai/internal/telemetry"
)

func TestStreamCollectsDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("unexpected auth header %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, part := range []string{"При", "вет", ", мир"} {
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"" + part + "\"}}]}\n\n"))
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	c := New(srv.URL+"/v1", "secret", "test-model", 5*time.Second)
	var b strings.Builder
	err := c.Stream(context.Background(), []Message{{Role: "user", Content: "hi"}}, func(s string) error {
		b.WriteString(s)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if b.String() != "Привет, мир" {
		t.Fatalf("unexpected text %q", b.String())
	}
}

func TestStreamHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"model not found"}}`, http.StatusNotFound)
	}))
	defer srv.Close()

	c := New(srv.URL+"/v1", "", "missing", 5*time.Second)
	err := c.Stream(context.Background(), nil, func(string) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("want 404 error, got %v", err)
	}
}

func TestStreamPropagatesCallbackError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n"))
	}))
	defer srv.Close()

	c := New(srv.URL+"/v1", "", "m", 5*time.Second)
	err := c.Stream(context.Background(), nil, func(string) error {
		return context.Canceled
	})
	if err != context.Canceled {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestStreamSendsExtraHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("x-opencode-session"); got != "note-ai" {
			t.Errorf("missing gateway header, got %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("unexpected auth header %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	c := New(srv.URL+"/v1", "secret", "test-model", 5*time.Second)
	c.Extra = map[string]string{"x-opencode-session": "note-ai", "Authorization": "Bearer override"}
	if err := c.Stream(context.Background(), nil, func(string) error { return nil }); err != nil {
		t.Fatalf("stream: %v", err)
	}
}

type sinkCall struct {
	kind, model string
	usage       int
	cost        float64
	attempts    int
	outcome     string
}

type testSink struct{ calls []sinkCall }

func (s *testSink) RecordModelCall(_ context.Context, call telemetry.ModelCall) error {
	s.calls = append(s.calls, sinkCall{kind: call.Kind, model: call.Model, usage: call.TotalTokens, cost: call.CostUSD, attempts: call.Attempts, outcome: call.Outcome})
	return nil
}

func TestStreamParsesUsageAndStreamOptions(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()
	sink := &testSink{}
	c := New(srv.URL, "", "test-model", 5*time.Second)
	c.Tracker = &telemetry.Tracker{Pricing: telemetry.Pricing{InputPer1M: 1, OutputPer1M: 2}, Sink: sink}
	res, err := c.StreamChat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil, func(string) error { return nil })
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if res.Usage.PromptTokens != 11 || res.Usage.CompletionTokens != 7 || res.Usage.TotalTokens != 18 || res.Usage.Estimated {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}
	if !strings.Contains(body, `"include_usage":true`) {
		t.Fatalf("stream_options missing in request: %s", body)
	}
	if len(sink.calls) != 1 || sink.calls[0].usage != 18 || sink.calls[0].cost <= 0 || sink.calls[0].attempts != 1 {
		t.Fatalf("unexpected sink call: %+v", sink.calls)
	}
}

func TestStreamRetriesTransientError(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			http.Error(w, "temporary", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()
	sink := &testSink{}
	c := New(srv.URL, "", "test-model", 5*time.Second)
	c.Tracker = &telemetry.Tracker{Pricing: telemetry.Pricing{InputPer1M: 1, OutputPer1M: 2}, Sink: sink}
	res, err := c.StreamChat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil, func(string) error { return nil })
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if res.Attempts != 2 || calls != 2 || res.Content != "ok" {
		t.Fatalf("unexpected retry result: res=%+v httpCalls=%d", res, calls)
	}
	if len(sink.calls) != 1 || sink.calls[0].attempts != 2 {
		t.Fatalf("unexpected sink call: %+v", sink.calls)
	}
}

func TestStreamRetriesAttemptTimeout(t *testing.T) {
	var (
		mu    sync.Mutex
		calls int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			// Simulate a hung model: the client's per-attempt deadline must
			// cancel it and retry the request.
			time.Sleep(180 * time.Millisecond)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()
	sink := &testSink{}
	c := New(srv.URL, "", "test-model", 5*time.Second)
	c.AttemptTimeout = 60 * time.Millisecond
	c.MaxAttempts = 2
	c.Tracker = &telemetry.Tracker{Pricing: telemetry.Pricing{InputPer1M: 1, OutputPer1M: 2}, Sink: sink}
	res, err := c.StreamChat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil, func(string) error { return nil })
	if err != nil {
		t.Fatalf("timeout should be retried: %v", err)
	}
	if res.Content != "ok" || res.Attempts != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
	mu.Lock()
	n := calls
	mu.Unlock()
	if n != 2 || len(sink.calls) != 1 || sink.calls[0].attempts != 2 {
		t.Fatalf("calls=%d sink=%+v", n, sink.calls)
	}
	if msg := UserMessage(context.DeadlineExceeded); !strings.Contains(msg, "не ответила вовремя") {
		t.Fatalf("unexpected timeout user message: %q", msg)
	}
}
