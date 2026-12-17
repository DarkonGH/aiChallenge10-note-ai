package embeddings

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEmbedSendsRequestAndOrdersVectors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/embeddings" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("auth header %q", got)
		}
		if got := r.Header.Get("x-opencode-session"); got != "note-ai" {
			t.Errorf("gateway header %q", got)
		}
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model != "embed-model" || len(req.Input) != 2 {
			t.Errorf("unexpected request %+v", req)
		}
		// Return in reverse order to verify index handling.
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"index": 1, "embedding": []float32{0, 1}},
			{"index": 0, "embedding": []float32{1, 0}},
		}})
	}))
	defer srv.Close()

	c := New(srv.URL, "secret", "embed-model", 5*time.Second)
	c.Extra = map[string]string{"x-opencode-session": "note-ai", "Authorization": "must-not-override"}
	vecs, err := c.Embed(context.Background(), []string{"first", "second"})
	if err != nil {
		t.Fatalf("embed: %v", err)
	}
	if len(vecs) != 2 || vecs[0][0] != 1 || vecs[1][1] != 1 {
		t.Fatalf("unexpected vectors %+v", vecs)
	}
}

func TestEmbedErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"http", 402, `{"error":{"message":"balance is empty"}}`, "embeddings http 402"},
		{"count", 200, `{"data":[{"index":0,"embedding":[1,2]}]}`, "returned 1 vectors"},
		{"empty", 200, `{"data":[{"index":0,"embedding":[1,2]},{"index":1,"embedding":[]}]}`, "empty vector"},
		{"duplicate", 200, `{"data":[{"index":0,"embedding":[1]},{"index":0,"embedding":[1]}]}`, "duplicate index"},
		{"index", 200, `{"data":[{"index":5,"embedding":[1]},{"index":1,"embedding":[1]}]}`, "invalid index"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := New(srv.URL, "", "m", 5*time.Second)
			_, err := c.Embed(context.Background(), []string{"a", "b"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}
