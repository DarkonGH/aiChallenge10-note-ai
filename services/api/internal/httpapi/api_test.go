package httpapi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"noteai/internal/config"
	"noteai/internal/llm"
	"noteai/internal/store"
)

func fakeLLM(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, part := range []string{"В ", "заметках ", "про аккумулятор."} {
			payload, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"delta": map[string]string{"content": part}}},
			})
			_, _ = w.Write([]byte("data: " + string(payload) + "\n\n"))
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
}

func testAPI(t *testing.T, token string) (*API, *httptest.Server, *httptest.Server) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "notes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	upstream := fakeLLM(t)
	t.Cleanup(upstream.Close)

	cfg := config.Config{
		Addr:           ":0",
		APIToken:       token,
		LLMBaseURL:     upstream.URL,
		LLMModel:       "fake-model",
		ContextNotes:   5,
		ContextChars:   6000,
		RequestTimeout: 10 * time.Second,
	}
	api := New(cfg, st, llm.New(upstream.URL, "", "fake-model", 10*time.Second), slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := httptest.NewServer(api.Router())
	t.Cleanup(srv.Close)
	return api, srv, upstream
}

type sseEvent struct {
	Event string
	Data  map[string]any
}

func readSSE(t *testing.T, body io.Reader) []sseEvent {
	t.Helper()
	var (
		events []sseEvent
		cur    sseEvent
	)
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			cur.Event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &cur.Data); err != nil {
				t.Fatalf("bad sse data: %v", err)
			}
		case line == "":
			if cur.Event != "" {
				events = append(events, cur)
				cur = sseEvent{}
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read sse: %v", err)
	}
	return events
}

func TestNotesCRUD(t *testing.T) {
	_, srv, _ := testAPI(t, "")

	resp, err := http.Post(srv.URL+"/api/v1/notes", "application/json",
		strings.NewReader(`{"title":"Аккумулятор","body":"Напряжение 14.8 В","tags":"авто"}`))
	if err != nil {
		t.Fatalf("post note: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("want 201, got %d", resp.StatusCode)
	}
	var note store.Note
	if err := json.NewDecoder(resp.Body).Decode(&note); err != nil {
		t.Fatalf("decode note: %v", err)
	}
	resp.Body.Close()
	if note.ID == 0 {
		t.Fatal("expected id")
	}

	resp, err = http.Get(srv.URL + "/api/v1/notes?q=14.8")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var list struct {
		Notes []store.Note `json:"notes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	resp.Body.Close()
	if len(list.Notes) != 1 {
		t.Fatalf("want 1 note, got %d", len(list.Notes))
	}

	req, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/v1/notes/"+itoa(note.ID), strings.NewReader(`{"title":"АКБ"}`))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/notes/"+itoa(note.ID), nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("want 204, got %d", resp.StatusCode)
	}
}

func TestAskStreamsAnswer(t *testing.T) {
	_, srv, _ := testAPI(t, "")

	resp, err := http.Post(srv.URL+"/api/v1/notes", "application/json",
		strings.NewReader(`{"title":"Аккумулятор","body":"Плотность электролита 1.27","tags":"авто"}`))
	if err != nil {
		t.Fatalf("post note: %v", err)
	}
	resp.Body.Close()

	resp, err = http.Post(srv.URL+"/api/v1/ask", "application/json",
		strings.NewReader(`{"question":"что я писал про аккумулятор?"}`))
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("unexpected content type %q", ct)
	}

	events := readSSE(t, resp.Body)
	if len(events) < 3 {
		t.Fatalf("want context+delta+done, got %d events", len(events))
	}
	if events[0].Event != "context" || events[0].Data["notes"].(float64) != 1 {
		t.Fatalf("unexpected context event: %+v", events[0])
	}
	var answer strings.Builder
	sawDone := false
	for _, ev := range events {
		switch ev.Event {
		case "delta":
			answer.WriteString(ev.Data["text"].(string))
		case "done":
			sawDone = true
		case "error":
			t.Fatalf("unexpected error event: %+v", ev.Data)
		}
	}
	if !sawDone {
		t.Fatal("missing done event")
	}
	if answer.String() != "В заметках про аккумулятор." {
		t.Fatalf("unexpected answer %q", answer.String())
	}
}

func TestAuthRequired(t *testing.T) {
	_, srv, _ := testAPI(t, "s3cret")
	resp, err := http.Get(srv.URL + "/api/v1/notes")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/notes", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get with token: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
}

func TestHealth(t *testing.T) {
	_, srv, _ := testAPI(t, "s3cret")
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"status":"ok"`)) {
		t.Fatalf("unexpected health: %d %s", resp.StatusCode, body)
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
