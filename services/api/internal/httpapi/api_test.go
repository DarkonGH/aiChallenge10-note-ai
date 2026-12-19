package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"noteai/internal/config"
	"noteai/internal/embeddings"
	"noteai/internal/llm"
	"noteai/internal/metrics"
	"noteai/internal/monitor"
	"noteai/internal/rag"
	"noteai/internal/store"
	"noteai/internal/telemetry"
)

func writeSSEText(w http.ResponseWriter, parts ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher := w.(http.Flusher)
	for _, part := range parts {
		payload, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"delta": map[string]string{"content": part}}},
		})
		_, _ = w.Write([]byte("data: " + string(payload) + "\n\n"))
		flusher.Flush()
	}
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	flusher.Flush()
}

func writeSSEToolCall(w http.ResponseWriter, id, name, args string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher := w.(http.Flusher)
	payload, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{
			"delta": map[string]any{
				"tool_calls": []any{map[string]any{
					"index": 0,
					"id":    id,
					"type":  "function",
					"function": map[string]any{
						"name":      name,
						"arguments": args,
					},
				}},
			},
		}},
	})
	_, _ = w.Write([]byte("data: " + string(payload) + "\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	flusher.Flush()
}

func writeEmbeddings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Input []string `json:"input"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	data := make([]map[string]any, len(req.Input))
	for i := range req.Input {
		data[i] = map[string]any{"index": i, "embedding": []float32{1, float32(i%3) + 0.5, 0.25}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func isEmbeddings(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/embeddings") }

func defaultUpstream() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSEText(w, "В ", "заметках ", "про аккумулятор.")
	})
}

// newAPI starts the API against a temporary SQLite file and a fake LLM.
func newAPI(t *testing.T, token string, upstream http.Handler, mutate func(*config.Config)) (*httptest.Server, *store.Store) {
	t.Helper()
	if upstream == nil {
		upstream = defaultUpstream()
	}
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)

	st, err := store.Open(filepath.Join(t.TempDir(), "notes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Config{
		Addr:             ":0",
		APIToken:         token,
		LLMBaseURL:       up.URL,
		LLMModel:         "fake-model",
		EmbeddingBaseURL: up.URL,
		EmbeddingModel:   "fake-embed",
		ContextNotes:     5,
		ContextChars:     6000,
		RequestTimeout:   10 * time.Second,
		Registration:     "open",
		DefaultTimezone:  "Europe/Moscow",
	}
	if mutate != nil {
		mutate(&cfg)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := metrics.New()
	tracker := &telemetry.Tracker{
		Metrics: m,
		Pricing: telemetry.Pricing{InputPer1M: 1, OutputPer1M: 2, EmbeddingPer1M: 0.5},
		Sink:    st,
	}
	embed := embeddings.New(cfg.EmbeddingBaseURL, "", cfg.EmbeddingModel, 10*time.Second)
	embed.Metrics = m
	embed.Tracker = tracker
	ragSvc := rag.New(st, embed, cfg.EmbeddingModel, logger)
	ragSvc.Metrics = m
	client := llm.New(up.URL, "", cfg.LLMModel, 10*time.Second)
	client.Metrics = m
	client.Tracker = tracker
	api := New(cfg, st, client, ragSvc, logger, m)
	if cfg.LLMCheapModel != "" && cfg.LLMCheapModel != cfg.LLMModel {
		cheap := llm.New(cfg.LLMBaseURL, "", cfg.LLMCheapModel, 10*time.Second)
		cheap.Metrics = m
		cheap.Tracker = tracker
		api.SetCheapLLM(cheap)
	}
	srv := httptest.NewServer(api.Router())
	t.Cleanup(srv.Close)
	return srv, st
}

func doJSON(t *testing.T, method, url, token, body string) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp, data
}

func registerUser(t *testing.T, srv *httptest.Server, handle, password string) string {
	t.Helper()
	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/auth/register", "",
		fmt.Sprintf(`{"handle":%q,"password":%q}`, handle, password))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register %s: want 201, got %d: %s", handle, resp.StatusCode, body)
	}
	var out authResponse
	if err := json.Unmarshal(body, &out); err != nil || out.Token == "" {
		t.Fatalf("register decode: %v %s", err, body)
	}
	return out.Token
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

func TestAuthFlow(t *testing.T) {
	srv, _ := newAPI(t, "", nil, nil)

	// Registration returns a token and a normalized user.
	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/auth/register", "",
		`{"handle":"  Denis ","password":"s3cret-pass"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: %d %s", resp.StatusCode, body)
	}
	var reg authResponse
	if err := json.Unmarshal(body, &reg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if reg.Token == "" || reg.User.Handle != "denis" || reg.User.ID == 0 {
		t.Fatalf("unexpected register response: %+v", reg)
	}

	// Duplicate handle and invalid input.
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/auth/register", "", `{"handle":"denis","password":"another"}`); resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate handle: want 409, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/auth/register", "", `{"handle":"x","password":"another"}`); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("short handle: want 400, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/auth/register", "", `{"handle":"lena","password":"123"}`); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("weak password: want 400, got %d", resp.StatusCode)
	}

	// /me with the session token.
	resp, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/me", reg.Token, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"handle":"denis"`)) {
		t.Fatalf("me: %d %s", resp.StatusCode, body)
	}

	// Protected routes reject missing/rubbish tokens.
	if resp, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: want 401, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", "bogus", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token: want 401, got %d", resp.StatusCode)
	}

	// Wrong password fails, right password rotates the token.
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/auth/login", "", `{"handle":"denis","password":"wrong"}`); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password: want 401, got %d", resp.StatusCode)
	}
	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/auth/login", "", `{"handle":"Denis","password":"s3cret-pass"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login: %d %s", resp.StatusCode, body)
	}
	var login authResponse
	if err := json.Unmarshal(body, &login); err != nil {
		t.Fatalf("decode login: %v", err)
	}
	if login.Token == "" || login.Token == reg.Token {
		t.Fatalf("login must return a fresh token: %+v", login)
	}
	if resp, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", reg.Token, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old token must be revoked, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", login.Token, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("new token must work, got %d", resp.StatusCode)
	}
}

func TestRegistrationModes(t *testing.T) {
	codeSrv, _ := newAPI(t, "", nil, func(c *config.Config) {
		c.Registration = "code"
		c.RegistrationCode = "letmein"
	})
	if resp, _ := doJSON(t, http.MethodPost, codeSrv.URL+"/api/v1/auth/register", "", `{"handle":"denis","password":"s3cret-pass"}`); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("code mode without code: want 403, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, codeSrv.URL+"/api/v1/auth/register", "", `{"handle":"denis","password":"s3cret-pass","code":"nope"}`); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("code mode wrong code: want 403, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, codeSrv.URL+"/api/v1/auth/register", "", `{"handle":"denis","password":"s3cret-pass","code":"letmein"}`); resp.StatusCode != http.StatusCreated {
		t.Fatalf("code mode right code: want 201, got %d", resp.StatusCode)
	}

	closedSrv, _ := newAPI(t, "", nil, func(c *config.Config) { c.Registration = "closed" })
	if resp, _ := doJSON(t, http.MethodPost, closedSrv.URL+"/api/v1/auth/register", "", `{"handle":"denis","password":"s3cret-pass"}`); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("closed mode: want 403, got %d", resp.StatusCode)
	}
}

func TestDevTokenBypassAndOrphanClaim(t *testing.T) {
	srv, _ := newAPI(t, "dev-token", nil, nil)

	// Dev static token works without a user.
	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", "dev-token", `{"title":"Старая","body":"заметка"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("dev create: %d %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/me", "dev-token", "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"handle":"dev"`)) {
		t.Fatalf("dev me: %d %s", resp.StatusCode, body)
	}

	// First registered user claims notes left by the dev bypass.
	userToken := registerUser(t, srv, "denis", "s3cret-pass")
	resp, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", userToken, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"Старая"`)) {
		t.Fatalf("first user must get orphan notes: %d %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", "dev-token", "")
	if resp.StatusCode != http.StatusOK || bytes.Contains(body, []byte(`"Старая"`)) {
		t.Fatalf("orphan notes must move away from dev: %d %s", resp.StatusCode, body)
	}
}

func TestNotesCRUDAndIsolation(t *testing.T) {
	srv, _ := newAPI(t, "", nil, nil)
	denis := registerUser(t, srv, "denis", "s3cret-pass")
	lena := registerUser(t, srv, "lena", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", denis,
		`{"title":"Аккумулятор","body":"Напряжение 14.8 В","tags":"авто"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %s", resp.StatusCode, body)
	}
	var note store.Note
	if err := json.Unmarshal(body, &note); err != nil || note.ID == 0 {
		t.Fatalf("decode note: %v %s", err, body)
	}

	resp, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes?q=14.8", denis, "")
	var list struct {
		Notes []store.Note `json:"notes"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Notes) != 1 {
		t.Fatalf("list denis: %v %d %s", err, resp.StatusCode, body)
	}

	// Lena cannot see or modify Denis's note.
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", lena, "")
	if !bytes.Contains(body, []byte(`"notes":[]`)) {
		t.Fatalf("lena must see no notes: %s", body)
	}
	if resp, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes/"+itoa(note.ID), lena, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("lena get denis note: want 404, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPatch, srv.URL+"/api/v1/notes/"+itoa(note.ID), lena, `{"title":"взлом"}`); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("lena patch denis note: want 404, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodDelete, srv.URL+"/api/v1/notes/"+itoa(note.ID), lena, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("lena delete denis note: want 404, got %d", resp.StatusCode)
	}

	// Denis can update and delete his own note.
	if resp, _ := doJSON(t, http.MethodPatch, srv.URL+"/api/v1/notes/"+itoa(note.ID), denis, `{"title":"АКБ"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("patch: want 200, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodDelete, srv.URL+"/api/v1/notes/"+itoa(note.ID), denis, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: want 204, got %d", resp.StatusCode)
	}
}

func TestAskStreamsAnswer(t *testing.T) {
	srv, _ := newAPI(t, "", nil, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", token,
		`{"title":"Аккумулятор","body":"Плотность электролита 1.27","tags":"авто"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("post note: %d %s", resp.StatusCode, body)
	}

	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"что я писал про аккумулятор?"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("unexpected content type %q", ct)
	}

	events := readSSE(t, bytes.NewReader(body))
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

func TestAskIncludesUpcomingPlans(t *testing.T) {
	var (
		mu     sync.Mutex
		prompt string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		prompt = string(data)
		mu.Unlock()
		writeSSEText(w, "В ", "заметках ", "про аккумулятор.")
	})
	srv, _ := newAPI(t, "", upstream, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")

	if resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", token,
		`{"title":"Аккумулятор","body":"Плотность 1.27"}`); resp.StatusCode != http.StatusCreated {
		t.Fatalf("post note: %d %s", resp.StatusCode, body)
	}
	due := time.Now().Add(24 * time.Hour).Format(time.RFC3339)
	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/plans", token,
		fmt.Sprintf(`{"title":"Стоматолог","due_at":%q}`, due))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("post plan: %d %s", resp.StatusCode, body)
	}

	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"что у меня на этой неделе?"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	events := readSSE(t, bytes.NewReader(body))
	if len(events) < 3 || events[0].Event != "context" {
		t.Fatalf("unexpected events: %+v", events)
	}
	if events[0].Data["plans"].(float64) != 1 {
		t.Fatalf("context must report 1 plan: %+v", events[0].Data)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(prompt, `"tools"`) || !strings.Contains(prompt, "create_note") || !strings.Contains(prompt, "Текущее время") {
		t.Fatalf("request must include the agent tools and current time: %s", prompt)
	}
}

func TestPlansCRUDAndIsolation(t *testing.T) {
	srv, _ := newAPI(t, "", nil, nil)
	denis := registerUser(t, srv, "denis", "s3cret-pass")
	lena := registerUser(t, srv, "lena", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/plans", denis,
		`{"title":"Стоматолог","due_at":"2026-12-16T14:00:00+03:00"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create plan: %d %s", resp.StatusCode, body)
	}
	var plan store.Plan
	if err := json.Unmarshal(body, &plan); err != nil || plan.ID == 0 || plan.Title != "Стоматолог" {
		t.Fatalf("decode plan: %v %s", err, body)
	}
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/plans", denis, `{"title":"","due_at":"2026-12-16T14:00:00+03:00"}`); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty title: want 400, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/plans", denis, `{"title":"x","due_at":"завтра"}`); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad due_at: want 400, got %d", resp.StatusCode)
	}

	// Window filter.
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/plans?from=2026-12-16T00:00:00Z&to=2026-12-17T00:00:00Z", denis, "")
	var list struct {
		Plans []store.Plan `json:"plans"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Plans) != 1 {
		t.Fatalf("list windowed: %v %s", err, body)
	}
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/plans?from=2027-01-01T00:00:00Z", denis, "")
	if err := json.Unmarshal(body, &list); err != nil || len(list.Plans) != 0 {
		t.Fatalf("list empty window: %v %s", err, body)
	}

	// Isolation.
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/plans", lena, "")
	if !bytes.Contains(body, []byte(`"plans":[]`)) {
		t.Fatalf("lena must see no plans: %s", body)
	}
	if resp, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1/plans/"+itoa(plan.ID), lena, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("lena get denis plan: want 404, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPatch, srv.URL+"/api/v1/plans/"+itoa(plan.ID), lena, `{"done":true}`); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("lena patch denis plan: want 404, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodDelete, srv.URL+"/api/v1/plans/"+itoa(plan.ID), lena, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("lena delete denis plan: want 404, got %d", resp.StatusCode)
	}

	// Update and delete by the owner.
	resp, body = doJSON(t, http.MethodPatch, srv.URL+"/api/v1/plans/"+itoa(plan.ID), denis, `{"done":true}`)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"done":true`)) {
		t.Fatalf("patch plan: %d %s", resp.StatusCode, body)
	}
	if resp, _ := doJSON(t, http.MethodDelete, srv.URL+"/api/v1/plans/"+itoa(plan.ID), denis, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete plan: want 204, got %d", resp.StatusCode)
	}
}

func TestParsePlanLLM(t *testing.T) {
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if strings.Contains(string(data), "разбираешь фразу") {
			writeSSEText(w, "```json\n", `{"title": "Стоматолог", "due_at": "2026-12-16T14:00:00+03:00"}`, "\n```")
			return
		}
		writeSSEText(w, "В заметках про аккумулятор.")
	})
	srv, _ := newAPI(t, "", upstream, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/plans/parse", token,
		`{"text":"записался к стоматологу в среду в 14:00"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("parse: %d %s", resp.StatusCode, body)
	}
	var out parseResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode parse: %v %s", err, body)
	}
	if out.Source != "llm" || out.Title != "Стоматолог" || out.DueAt != "2026-12-16T14:00:00+03:00" {
		t.Fatalf("unexpected parse result: %+v", out)
	}

	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/plans/parse", token, `{"text":"   "}`); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty text: want 400, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/plans/parse", "", `{"text":"завтра"}`); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: want 401, got %d", resp.StatusCode)
	}
}

func TestParsePlanFallback(t *testing.T) {
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSEText(w, "Извините, не могу ответить в JSON.")
	})
	srv, _ := newAPI(t, "", upstream, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/plans/parse", token,
		`{"text":"позвонить маме завтра","tz":"Europe/Moscow"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("parse fallback: %d %s", resp.StatusCode, body)
	}
	var out parseResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode: %v %s", err, body)
	}
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Fatalf("tz: %v", err)
	}
	tomorrow := time.Now().In(loc).AddDate(0, 0, 1).Format("2006-01-02")
	if out.Source != "heuristic" {
		t.Fatalf("want heuristic source, got %+v", out)
	}
	if !strings.HasPrefix(out.DueAt, tomorrow+"T10:00:00+03:00") {
		t.Fatalf("want due %sT10:00:00+03:00, got %q", tomorrow, out.DueAt)
	}
	if !strings.Contains(strings.ToLower(out.Title), "маме") {
		t.Fatalf("unexpected title %q", out.Title)
	}
}

func TestAgentReadOnlyToolRunsAutomatically(t *testing.T) {
	var (
		mu         sync.Mutex
		calls      int
		secondBody string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		n := calls
		if n > 1 {
			secondBody = string(data)
		}
		mu.Unlock()
		if n == 1 {
			writeSSEToolCall(w, "call_1", "count", `{"entity":"notes"}`)
			return
		}
		writeSSEText(w, "У ", "тебя ", "1 заметка.")
	})
	srv, _ := newAPI(t, "", upstream, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")
	if resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", token, `{"title":"Аккумулятор"}`); resp.StatusCode != http.StatusCreated {
		t.Fatalf("create note: %d %s", resp.StatusCode, body)
	}

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"сколько у меня заметок?"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	events := readSSE(t, bytes.NewReader(body))
	var sawCall, sawResult, sawDone bool
	for _, ev := range events {
		switch ev.Event {
		case "tool_call":
			sawCall = true
			if ev.Data["name"] != "count" {
				t.Fatalf("unexpected tool call: %+v", ev.Data)
			}
		case "tool_result":
			sawResult = true
			if ev.Data["ok"] != true {
				t.Fatalf("tool failed: %+v", ev.Data)
			}
			result, _ := ev.Data["result"].(map[string]any)
			if result["count"].(float64) != 1 {
				t.Fatalf("unexpected tool result: %+v", ev.Data)
			}
		case "confirm_required":
			t.Fatalf("read-only tool must not ask for confirmation: %+v", ev.Data)
		case "done":
			sawDone = true
		}
	}
	if !sawCall || !sawResult || !sawDone {
		t.Fatalf("missing events: %+v", events)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("want 2 model turns, got %d", calls)
	}
	if !strings.Contains(secondBody, `"role":"tool"`) || !strings.Contains(secondBody, `\"count\":1`) {
		t.Fatalf("second model request must contain the tool result: %s", secondBody)
	}
}

func TestAgentMutationRequiresConfirmation(t *testing.T) {
	var (
		mu         sync.Mutex
		calls      int
		secondBody string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		n := calls
		if n > 1 {
			secondBody = string(data)
		}
		mu.Unlock()
		if n == 1 {
			writeSSEToolCall(w, "call_1", "create_note", `{"title":"Купить хлеб","body":"Из пекарни","tags":"быт"}`)
			return
		}
		writeSSEText(w, "Создал ", "заметку.")
	})
	srv, _ := newAPI(t, "", upstream, nil)
	denis := registerUser(t, srv, "denis", "s3cret-pass")
	lena := registerUser(t, srv, "lena", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", denis, `{"question":"создай заметку купить хлеб"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	events := readSSE(t, bytes.NewReader(body))
	var actionID string
	for _, ev := range events {
		switch ev.Event {
		case "confirm_required":
			actionID, _ = ev.Data["action_id"].(string)
			if actionID == "" || ev.Data["tool"] != "create_note" {
				t.Fatalf("bad confirm event: %+v", ev.Data)
			}
			if summary, _ := ev.Data["summary"].(string); !strings.Contains(summary, "Купить хлеб") {
				t.Fatalf("summary must describe the action: %q", summary)
			}
		case "tool_result", "done":
			t.Fatalf("mutation must not run before confirmation: %+v", ev)
		}
	}
	if actionID == "" {
		t.Fatalf("no confirm_required event: %+v", events)
	}
	// Nothing was written yet.
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", denis, "")
	if !bytes.Contains(body, []byte(`"notes":[]`)) {
		t.Fatalf("note created before confirmation: %s", body)
	}

	// Another user cannot confirm Denis's action.
	confirm := fmt.Sprintf(`{"action_id":%q,"approve":true}`, actionID)
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask/confirm", lena, confirm); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign confirm: want 404, got %d", resp.StatusCode)
	}
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", denis, "")
	if !bytes.Contains(body, []byte(`"notes":[]`)) {
		t.Fatalf("foreign confirm must not execute the action: %s", body)
	}

	// The owner confirms and the agent continues to the final answer.
	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask/confirm", denis, confirm)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("confirm: %d %s", resp.StatusCode, body)
	}
	events = readSSE(t, bytes.NewReader(body))
	var sawResult, sawDone bool
	for _, ev := range events {
		switch ev.Event {
		case "tool_result":
			sawResult = true
			if ev.Data["ok"] != true || ev.Data["name"] != "create_note" {
				t.Fatalf("unexpected tool result: %+v", ev.Data)
			}
			result, _ := ev.Data["result"].(map[string]any)
			if result["title"] != "Купить хлеб" {
				t.Fatalf("unexpected created note: %+v", ev.Data)
			}
		case "done":
			sawDone = true
		}
	}
	if !sawResult || !sawDone {
		t.Fatalf("missing events after confirm: %+v", events)
	}
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", denis, "")
	if !bytes.Contains(body, []byte(`"title":"Купить хлеб"`)) {
		t.Fatalf("note was not created: %s", body)
	}
	mu.Lock()
	if calls != 2 || !strings.Contains(secondBody, `"role":"tool"`) || !strings.Contains(secondBody, "Купить хлеб") {
		t.Fatalf("agent must continue with the tool result, calls=%d body=%s", calls, secondBody)
	}
	mu.Unlock()

	// The same action cannot be replayed.
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask/confirm", denis, confirm); resp.StatusCode != http.StatusConflict {
		t.Fatalf("replay confirm: want 409, got %d", resp.StatusCode)
	}
}

func TestAgentMutationRejected(t *testing.T) {
	var (
		mu         sync.Mutex
		calls      int
		secondBody string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		n := calls
		if n > 1 {
			secondBody = string(data)
		}
		mu.Unlock()
		if n == 1 {
			writeSSEToolCall(w, "call_del", "delete_note", `{"id":1}`)
			return
		}
		writeSSEText(w, "Хорошо, ", "ничего не удаляю.")
	})
	srv, _ := newAPI(t, "", upstream, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")
	if resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", token, `{"title":"Не удалять"}`); resp.StatusCode != http.StatusCreated {
		t.Fatalf("create note: %d %s", resp.StatusCode, body)
	}

	_, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"удали заметку 1"}`)
	events := readSSE(t, bytes.NewReader(body))
	var actionID string
	for _, ev := range events {
		if ev.Event == "confirm_required" {
			actionID, _ = ev.Data["action_id"].(string)
		}
	}
	if actionID == "" {
		t.Fatalf("no confirm_required event: %+v", events)
	}
	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask/confirm", token,
		fmt.Sprintf(`{"action_id":%q,"approve":false}`, actionID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reject confirm: %d %s", resp.StatusCode, body)
	}
	events = readSSE(t, bytes.NewReader(body))
	var sawRejected, sawDone bool
	for _, ev := range events {
		switch ev.Event {
		case "tool_result":
			if ev.Data["ok"] != false {
				t.Fatalf("rejected action must not report ok: %+v", ev.Data)
			}
			result, _ := ev.Data["result"].(map[string]any)
			if result["rejected"] != true {
				t.Fatalf("unexpected reject result: %+v", ev.Data)
			}
			sawRejected = true
		case "done":
			sawDone = true
		}
	}
	if !sawRejected || !sawDone {
		t.Fatalf("missing events after reject: %+v", events)
	}
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", token, "")
	if !bytes.Contains(body, []byte(`"title":"Не удалять"`)) {
		t.Fatalf("note must stay after reject: %s", body)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 || !strings.Contains(secondBody, "rejected") {
		t.Fatalf("model must receive the rejection: calls=%d body=%s", calls, secondBody)
	}
}

func TestAgentInvalidArgumentsReturnedToModel(t *testing.T) {
	var (
		mu         sync.Mutex
		calls      int
		secondBody string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		n := calls
		if n > 1 {
			secondBody = string(data)
		}
		mu.Unlock()
		if n == 1 {
			writeSSEToolCall(w, "call_bad", "count", `{not-json`)
			return
		}
		writeSSEText(w, "Не смог ", "посчитать.")
	})
	srv, _ := newAPI(t, "", upstream, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")
	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"посчитай"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	events := readSSE(t, bytes.NewReader(body))
	var sawError bool
	for _, ev := range events {
		switch ev.Event {
		case "tool_result":
			if ev.Data["ok"] != false {
				t.Fatalf("invalid args must fail: %+v", ev.Data)
			}
			sawError = true
		case "confirm_required", "error":
			t.Fatalf("unexpected event: %+v", ev)
		}
	}
	if !sawError {
		t.Fatalf("missing failed tool_result: %+v", events)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(secondBody, "arguments must be valid JSON") {
		t.Fatalf("model must see the validation error: %s", secondBody)
	}
}

func TestPendingActionExpiryAndUnknown(t *testing.T) {
	srv, st := newAPI(t, "", nil, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")

	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask/confirm", token, `{"action_id":"nope","approve":true}`); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown action: want 404, got %d", resp.StatusCode)
	}
	action, err := st.CreatePendingAction(context.Background(), 1, 0, "create_note", `{"title":"x"}`, "Создать заметку",
		"call_x", `[]`, 10*time.Millisecond)
	if err != nil {
		t.Fatalf("create pending action: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask/confirm", token,
		fmt.Sprintf(`{"action_id":%q,"approve":true}`, action.ID)); resp.StatusCode != http.StatusConflict {
		t.Fatalf("expired action: want 409, got %d", resp.StatusCode)
	}
}

func ragVector(text string) []float32 {
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "казан") || strings.Contains(low, "поезд") || strings.Contains(low, "отел") || strings.Contains(low, "ночлег"):
		return []float32{1, 0, 0}
	case strings.Contains(low, "ремонт") || strings.Contains(low, "розетк") || strings.Contains(low, "плитк"):
		return []float32{0, 1, 0}
	default:
		return []float32{0, 0, 1}
	}
}

func writeRAGEmbeddings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Input []string `json:"input"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	data := make([]map[string]any, len(req.Input))
	for i, in := range req.Input {
		data[i] = map[string]any{"index": i, "embedding": ragVector(in)}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func TestAgentRAGSearchAndTwoTools(t *testing.T) {
	var (
		mu         sync.Mutex
		chatCalls  int
		secondBody string
		thirdBody  string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeRAGEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		chatCalls++
		n := chatCalls
		if n == 2 {
			secondBody = string(data)
		}
		if n >= 3 {
			thirdBody = string(data)
		}
		mu.Unlock()
		switch n {
		case 1:
			writeSSEToolCall(w, "call_rag", "search_notes", `{"query":"где я бронировал ночлег в Казани","limit":3}`)
		case 2:
			writeSSEToolCall(w, "call_plan", "create_plan", `{"title":"Уточнить поздний заезд","due_at":"2026-12-17T20:00:00+03:00"}`)
		default:
			writeSSEText(w, "План ", "добавлен.")
		}
	})
	srv, _ := newAPI(t, "", upstream, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")
	for _, body := range []string{
		`{"title":"Поездка в Казань: отель","body":"Гостиница «Волга», поздний заезд до 23:00, адрес ул. Баумана","tags":"поездка"}`,
		`{"title":"Ремонт: электрика","body":"Розетки на кухне делает мастер Сергей","tags":"ремонт"}`,
	} {
		if resp, out := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", token, body); resp.StatusCode != http.StatusCreated {
			t.Fatalf("create note: %d %s", resp.StatusCode, out)
		}
	}

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token,
		`{"question":"Где я бронировал ночлег в Казани? Добавь план уточнить поздний заезд завтра в 20:00"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	events := readSSE(t, bytes.NewReader(body))
	var actionID string
	var sawRAG, sawConfirm bool
	for _, ev := range events {
		switch ev.Event {
		case "tool_result":
			if ev.Data["name"] == "search_notes" {
				sawRAG = true
				if ev.Data["ok"] != true {
					t.Fatalf("RAG tool failed: %+v", ev.Data)
				}
				result, _ := ev.Data["result"].(map[string]any)
				notes, _ := result["notes"].([]any)
				if len(notes) == 0 {
					t.Fatalf("RAG returned no fragments: %+v", ev.Data)
				}
				first, _ := notes[0].(map[string]any)
				if !strings.Contains(first["title"].(string), "Казань") || !strings.Contains(first["snippet"].(string), "Волга") {
					t.Fatalf("RAG returned wrong note: %+v", first)
				}
			}
		case "confirm_required":
			if ev.Data["tool"] == "create_plan" {
				sawConfirm = true
				actionID, _ = ev.Data["action_id"].(string)
			}
		}
	}
	if !sawRAG || !sawConfirm || actionID == "" {
		t.Fatalf("missing RAG/confirm events: sawRAG=%v sawConfirm=%v %+v", sawRAG, sawConfirm, events)
	}
	_, plansBody := doJSON(t, http.MethodGet, srv.URL+"/api/v1/plans", token, "")
	if !bytes.Contains(plansBody, []byte(`"plans":[]`)) {
		t.Fatalf("plan created before confirmation: %s", plansBody)
	}

	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask/confirm", token,
		fmt.Sprintf(`{"action_id":%q,"approve":true}`, actionID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("confirm: %d %s", resp.StatusCode, body)
	}
	events = readSSE(t, bytes.NewReader(body))
	var sawDone, sawPlanResult bool
	for _, ev := range events {
		if ev.Event == "tool_result" && ev.Data["name"] == "create_plan" && ev.Data["ok"] == true {
			sawPlanResult = true
		}
		if ev.Event == "done" {
			sawDone = true
		}
	}
	if !sawPlanResult || !sawDone {
		t.Fatalf("missing confirm continuation events: %+v", events)
	}
	_, plansBody = doJSON(t, http.MethodGet, srv.URL+"/api/v1/plans", token, "")
	if !bytes.Contains(plansBody, []byte(`"title":"Уточнить поздний заезд"`)) {
		t.Fatalf("plan was not created: %s", plansBody)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(secondBody, `"role":"tool"`) || !strings.Contains(secondBody, "Волга") {
		t.Fatalf("second model turn must receive RAG fragments: %s", secondBody)
	}
	if !strings.Contains(thirdBody, "Уточнить поздний заезд") {
		t.Fatalf("third model turn must receive created plan: %s", thirdBody)
	}
}

func TestAgentRAGFailureReported(t *testing.T) {
	var (
		mu         sync.Mutex
		chatCalls  int
		secondBody string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			http.Error(w, `{"error":{"message":"embedding service is down"}}`, http.StatusBadGateway)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		chatCalls++
		n := chatCalls
		if n > 1 {
			secondBody = string(data)
		}
		mu.Unlock()
		if n == 1 {
			writeSSEToolCall(w, "call_rag", "search_notes", `{"query":"что я писал про поездку"}`)
			return
		}
		writeSSEText(w, "Поиск по заметкам сейчас недоступен — ", "не могу найти данные, попробуй позже.")
	})
	srv, _ := newAPI(t, "", upstream, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")
	// The note is saved even though indexing failed.
	if resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", token, `{"title":"Поездка в Казань","body":"Отель Волга"}`); resp.StatusCode != http.StatusCreated {
		t.Fatalf("note must be created despite embedding failure: %d %s", resp.StatusCode, body)
	}
	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"что я писал про поездку?"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	events := readSSE(t, bytes.NewReader(body))
	var sawFailure bool
	for _, ev := range events {
		switch ev.Event {
		case "tool_result":
			if ev.Data["ok"] != false {
				t.Fatalf("tool failure must be reported as ok=false: %+v", ev.Data)
			}
			result, _ := ev.Data["result"].(map[string]any)
			if msg, _ := result["error"].(string); !strings.Contains(msg, "semantic search failed") {
				t.Fatalf("unexpected tool error: %+v", result)
			}
			sawFailure = true
		case "confirm_required":
			t.Fatalf("unexpected confirm: %+v", ev)
		}
	}
	if !sawFailure {
		t.Fatalf("missing failed tool_result: %+v", events)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(secondBody, "semantic search failed") {
		t.Fatalf("model must receive the tool failure: %s", secondBody)
	}
}

func TestHealth(t *testing.T) {
	srv, _ := newAPI(t, "s3cret", nil, nil)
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

func TestMetricsEndpoint(t *testing.T) {
	srv, _ := newAPI(t, "", nil, nil)
	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/auth/register", "", `{"handle":"metrics","password":"s3cret-pass"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: %d %s", resp.StatusCode, body)
	}
	var reg authResponse
	if err := json.Unmarshal(body, &reg); err != nil {
		t.Fatalf("decode register: %v", err)
	}
	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", reg.Token, `{"question":"привет"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	mresp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	defer mresp.Body.Close()
	mbody, _ := io.ReadAll(mresp.Body)
	if mresp.StatusCode != http.StatusOK {
		t.Fatalf("metrics status: %d %s", mresp.StatusCode, mbody)
	}
	for _, want := range []string{
		`noteai_http_requests_total{method="POST",route="/api/v1/ask",status="200"} 1`,
		`noteai_http_request_duration_seconds_bucket`,
		`noteai_ask_runs_total{outcome="done"} 1`,
		`noteai_ask_deltas_total`,
		`noteai_llm_requests_total{model="fake-model",outcome="ok"} 1`,
		`go_goroutines`,
		`noteai_pending_actions 0`,
	} {
		if !bytes.Contains(mbody, []byte(want)) {
			t.Errorf("metrics output missing %q\n%s", want, mbody)
		}
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}

func TestMonitorAPI(t *testing.T) {
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query_range" || r.URL.Query().Get("query") != "up" {
			t.Errorf("unexpected vm request %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`))
	}))
	defer vm.Close()
	srv, st := newAPI(t, "", nil, func(cfg *config.Config) {
		cfg.ObserverToken = "obs-secret"
		cfg.VMBaseURL = vm.URL
	})
	if resp, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1/monitor/overview", "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("monitor without token: want 401, got %d", resp.StatusCode)
	}
	token := registerUser(t, srv, "monitor", "monitor-pass")
	// Create a note (embedding model call) and ask a question (LLM model call).
	if resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", token, `{"title":"Заметка","body":"Текст заметки про монитор"}`); resp.StatusCode != http.StatusCreated {
		t.Fatalf("create note: %d %s", resp.StatusCode, body)
	}
	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"Что в заметке?"}`)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("event: done")) {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}

	now := time.Now().UTC()
	q := "?from=" + url.QueryEscape(now.Add(-time.Hour).Format(time.RFC3339)) + "&to=" + url.QueryEscape(now.Add(time.Minute).Format(time.RFC3339))
	resp, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/monitor/overview"+q, "obs-secret", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview: %d %s", resp.StatusCode, body)
	}
	var overview monitor.Overview
	if err := json.Unmarshal(body, &overview); err != nil {
		t.Fatalf("overview decode: %v %s", err, body)
	}
	if overview.Requests < 2 || overview.Tokens.Total == 0 || overview.CostUSD <= 0 {
		t.Fatalf("unexpected overview: %+v", overview)
	}
	if len(overview.Models) < 2 {
		t.Fatalf("expected llm + embedding models in overview: %+v", overview)
	}
	resp, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/monitor/requests"+q+"&sort=cost&limit=5", "obs-secret", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("requests: %d %s", resp.StatusCode, body)
	}
	var reqs monitor.RequestsResponse
	if err := json.Unmarshal(body, &reqs); err != nil || len(reqs.Requests) == 0 {
		t.Fatalf("requests decode: %v %s", err, body)
	}
	resp, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/monitor/tools"+q, "obs-secret", "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"tools"`)) {
		t.Fatalf("tools: %d %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/monitor/metrics"+q+"&query=up", "obs-secret", "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"status":"success"`)) {
		t.Fatalf("metrics: %d %s", resp.StatusCode, body)
	}
	if resp, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1/monitor/metrics"+q, "obs-secret", ""); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("metrics without query: want 400, got %d", resp.StatusCode)
	}
	// Sanity: records are persisted in SQLite.
	if calls, err := st.ListModelCalls(context.Background(), now.Add(-time.Hour), now.Add(time.Minute), 100); err != nil || len(calls) == 0 {
		t.Fatalf("model calls not recorded: %v %v", calls, err)
	}
}

func TestConversationsCRUDAndIsolation(t *testing.T) {
	srv, _ := newAPI(t, "", defaultUpstream(), nil)
	denis := registerUser(t, srv, "denis", "s3cret-pass")
	lena := registerUser(t, srv, "lena", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/conversations", denis, `{"title":"  Планы   на неделю "}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create conversation: %d %s", resp.StatusCode, body)
	}
	var conv struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(body, &conv); err != nil || conv.ID == 0 || conv.Title != "Планы на неделю" {
		t.Fatalf("bad conversation: %v %s", err, body)
	}

	_, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/conversations", denis, ``)
	if !bytes.Contains(body, []byte(`"title":"Новый диалог"`)) {
		t.Fatalf("default title missing: %s", body)
	}

	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/conversations", denis, "")
	if !bytes.Contains(body, []byte(`"Планы на неделю"`)) {
		t.Fatalf("list conversations: %s", body)
	}
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/conversations", lena, "")
	if !bytes.Contains(body, []byte(`"conversations":[]`)) {
		t.Fatalf("foreign conversation leaked: %s", body)
	}

	resp, body = doJSON(t, http.MethodGet, fmt.Sprintf("%s/api/v1/conversations/%d", srv.URL, conv.ID), denis, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"messages":[]`)) {
		t.Fatalf("get conversation: %d %s", resp.StatusCode, body)
	}
	if resp, _ := doJSON(t, http.MethodGet, fmt.Sprintf("%s/api/v1/conversations/%d", srv.URL, conv.ID), lena, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign get: want 404, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/conversations/%d", srv.URL, conv.ID), lena, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign delete: want 404, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/conversations/%d", srv.URL, conv.ID), denis, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: want 204, got %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodGet, fmt.Sprintf("%s/api/v1/conversations/%d", srv.URL, conv.ID), denis, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get deleted: want 404, got %d", resp.StatusCode)
	}
}

func conversationIDFromEvents(t *testing.T, events []sseEvent) int64 {
	t.Helper()
	for _, ev := range events {
		if ev.Event != "context" {
			continue
		}
		raw, ok := ev.Data["conversation_id"].(float64)
		if !ok || raw <= 0 {
			t.Fatalf("context has no conversation_id: %+v", ev.Data)
		}
		return int64(raw)
	}
	t.Fatalf("no context event: %+v", events)
	return 0
}

func conversationMessages(t *testing.T, srv *httptest.Server, token string, id int64) []conversationMessageView {
	t.Helper()
	resp, body := doJSON(t, http.MethodGet, fmt.Sprintf("%s/api/v1/conversations/%d", srv.URL, id), token, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get conversation: %d %s", resp.StatusCode, body)
	}
	var detail struct {
		Messages []conversationMessageView `json:"messages"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatalf("decode conversation: %v %s", err, body)
	}
	return detail.Messages
}

func TestAskPersistsConversationAndSendsHistory(t *testing.T) {
	var (
		mu      sync.Mutex
		bodies  []string
		replies = []string{"Первый ответ.", "Второй ответ.", "Третий ответ."}
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		n := len(bodies)
		bodies = append(bodies, string(data))
		mu.Unlock()
		if n >= len(replies) {
			t.Errorf("unexpected model call %d", n+1)
			writeSSEText(w, "лишний")
			return
		}
		writeSSEText(w, replies[n])
	})
	srv, _ := newAPI(t, "", upstream, nil)
	denis := registerUser(t, srv, "denis", "s3cret-pass")
	lena := registerUser(t, srv, "lena", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", denis, `{"question":"Первая тема"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first ask: %d %s", resp.StatusCode, body)
	}
	convID := conversationIDFromEvents(t, readSSE(t, bytes.NewReader(body)))
	msgs := conversationMessages(t, srv, denis, convID)
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[0].Content != "Первая тема" || msgs[1].Role != "assistant" || msgs[1].Content != "Первый ответ." {
		t.Fatalf("unexpected saved turn: %+v", msgs)
	}

	req := fmt.Sprintf(`{"question":"А что я спрашивал до этого?","conversation_id":%d}`, convID)
	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", denis, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("follow-up ask: %d %s", resp.StatusCode, body)
	}
	if got := conversationIDFromEvents(t, readSSE(t, bytes.NewReader(body))); got != convID {
		t.Fatalf("follow-up used conversation %d, want %d", got, convID)
	}
	mu.Lock()
	secondBody := bodies[1]
	mu.Unlock()
	for _, want := range []string{"Первая тема", "Первый ответ.", "А что я спрашивал до этого?"} {
		if !strings.Contains(secondBody, want) {
			t.Fatalf("follow-up model request missing %q: %s", want, secondBody)
		}
	}
	msgs = conversationMessages(t, srv, denis, convID)
	if len(msgs) != 4 || msgs[2].Content != "А что я спрашивал до этого?" || msgs[3].Content != "Второй ответ." {
		t.Fatalf("unexpected follow-up turn: %+v", msgs)
	}

	// A question without conversation_id starts a fresh dialog.
	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", denis, `{"question":"Новая тема"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("new dialog ask: %d %s", resp.StatusCode, body)
	}
	otherID := conversationIDFromEvents(t, readSSE(t, bytes.NewReader(body)))
	if otherID == convID {
		t.Fatalf("new dialog reused conversation id %d", convID)
	}
	// A fresh conversation must not carry history from the previous one.
	mu.Lock()
	thirdBody := bodies[2]
	mu.Unlock()
	if strings.Contains(thirdBody, "Первая тема") || strings.Contains(thirdBody, "Второй ответ.") {
		t.Fatalf("new conversation leaked previous history: %s", thirdBody)
	}
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/conversations", denis, "")
	if !bytes.Contains(body, []byte(`"Новая тема"`)) || !bytes.Contains(body, []byte(`"Первая тема"`)) {
		t.Fatalf("expected both conversations: %s", body)
	}
	if resp, _ := doJSON(t, http.MethodGet, fmt.Sprintf("%s/api/v1/conversations/%d", srv.URL, convID), lena, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign conversation history leaked: %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", lena, fmt.Sprintf(`{"question":"чужое","conversation_id":%d}`, convID)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign ask into conversation: want 404, got %d", resp.StatusCode)
	}
}

func TestConfirmationPersistsInConversationAndContinuesHistory(t *testing.T) {
	var (
		mu     sync.Mutex
		calls  int
		bodies []string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		n := calls
		bodies = append(bodies, string(data))
		mu.Unlock()
		switch n {
		case 1:
			writeSSEToolCall(w, "call_1", "create_note", `{"title":"Купить хлеб"}`)
		case 2:
			writeSSEText(w, "Создал заметку.")
		default:
			writeSSEText(w, "Да, заметку создал.")
		}
	})
	srv, _ := newAPI(t, "", upstream, nil)
	denis := registerUser(t, srv, "denis", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", denis, `{"question":"создай заметку купить хлеб"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	events := readSSE(t, bytes.NewReader(body))
	convID := conversationIDFromEvents(t, events)
	var actionID string
	for _, ev := range events {
		if ev.Event == "confirm_required" {
			actionID, _ = ev.Data["action_id"].(string)
		}
	}
	if actionID == "" {
		t.Fatalf("no confirm event: %+v", events)
	}
	msgs := conversationMessages(t, srv, denis, convID)
	if len(msgs) != 1 || msgs[0].Content != "создай заметку купить хлеб" {
		t.Fatalf("pending turn should show only user question: %+v", msgs)
	}

	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask/confirm", denis, fmt.Sprintf(`{"action_id":%q,"approve":true}`, actionID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("confirm: %d %s", resp.StatusCode, body)
	}
	msgs = conversationMessages(t, srv, denis, convID)
	if len(msgs) != 2 || msgs[1].Role != "assistant" || msgs[1].Content != "Создал заметку." {
		t.Fatalf("confirmation answer not saved: %+v", msgs)
	}

	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", denis, fmt.Sprintf(`{"question":"Точно создал?","conversation_id":%d}`, convID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("follow-up after confirm: %d %s", resp.StatusCode, body)
	}
	if got := conversationIDFromEvents(t, readSSE(t, bytes.NewReader(body))); got != convID {
		t.Fatalf("follow-up changed conversation: %d != %d", got, convID)
	}
	mu.Lock()
	followBody := bodies[len(bodies)-1]
	mu.Unlock()
	for _, want := range []string{"создай заметку купить хлеб", "Создал заметку.", "Точно создал?"} {
		if !strings.Contains(followBody, want) {
			t.Fatalf("follow-up after confirm missing %q: %s", want, followBody)
		}
	}
}

func TestNewQuestionCancelsPendingActionInConversation(t *testing.T) {
	var (
		mu    sync.Mutex
		calls int
		third string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		n := calls
		if n == 3 {
			third = string(data)
		}
		mu.Unlock()
		switch n {
		case 1:
			writeSSEToolCall(w, "call_stale", "create_note", `{"title":"Старое действие"}`)
		case 2:
			writeSSEText(w, "Отвечаю на новый вопрос.")
		default:
			writeSSEText(w, "Продолжаю без старого действия.")
		}
	})
	srv, _ := newAPI(t, "", upstream, nil)
	denis := registerUser(t, srv, "denis", "s3cret-pass")

	resp, body := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", denis, `{"question":"создай заметку старое действие"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	events := readSSE(t, bytes.NewReader(body))
	convID := conversationIDFromEvents(t, events)
	actionID := ""
	for _, ev := range events {
		if ev.Event == "confirm_required" {
			actionID, _ = ev.Data["action_id"].(string)
		}
	}
	if actionID == "" {
		t.Fatalf("no confirm event: %+v", events)
	}

	// A new question in the same dialog invalidates the stale confirmation.
	resp, body = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", denis, fmt.Sprintf(`{"question":"передумал, расскажи про планы","conversation_id":%d}`, convID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second ask: %d %s", resp.StatusCode, body)
	}
	_ = readSSE(t, bytes.NewReader(body))
	resp, _ = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask/confirm", denis, fmt.Sprintf(`{"action_id":%q,"approve":true}`, actionID))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale action confirm: want 409, got %d", resp.StatusCode)
	}
	_, body = doJSON(t, http.MethodGet, srv.URL+"/api/v1/notes", denis, "")
	if !bytes.Contains(body, []byte(`"notes":[]`)) {
		t.Fatalf("stale action must not create note: %s", body)
	}
	mu.Lock()
	thirdBody := third
	mu.Unlock()
	if strings.Contains(thirdBody, "Старое действие") && strings.Contains(thirdBody, "create_note") {
		t.Logf("history includes stale tool call (expected; it was cancelled, not executed): %s", thirdBody)
	}
}

func TestParsePlanCacheAndCheapModel(t *testing.T) {
	var (
		mu        sync.Mutex
		chatCalls int
		models    []string
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(data, &req)
		mu.Lock()
		chatCalls++
		models = append(models, req.Model)
		mu.Unlock()
		writeSSEText(w, `{"title":"Записаться к врачу","due_at":"2030-01-02T14:00:00+03:00"}`)
	})
	srv, _ := newAPI(t, "", upstream, func(cfg *config.Config) {
		cfg.LLMModel = "primary-model"
		cfg.LLMCheapModel = "cheap-model"
	})
	token := registerUser(t, srv, "denis", "s3cret-pass")
	body := `{"text":"записаться к врачу в среду в 14:00","tz":"Europe/Moscow"}`
	for i := 0; i < 2; i++ {
		resp, raw := doJSON(t, http.MethodPost, srv.URL+"/api/v1/plans/parse", token, body)
		if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"source":"llm"`)) {
			t.Fatalf("parse #%d: %d %s", i+1, resp.StatusCode, raw)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if chatCalls != 1 {
		t.Fatalf("repeated identical plan phrase should hit cache: calls=%d models=%v", chatCalls, models)
	}
	if len(models) != 1 || models[0] != "cheap-model" {
		t.Fatalf("plan parse must use cheap model, got %v", models)
	}
	resp, metricsBody := doJSON(t, http.MethodGet, srv.URL+"/metrics", token, "")
	_ = resp
	if !bytes.Contains(metricsBody, []byte(`noteai_cache_events_total{kind="plan_parse",result="hit"} 1`)) ||
		!bytes.Contains(metricsBody, []byte(`noteai_cache_events_total{kind="plan_parse",result="miss"} 1`)) {
		t.Fatalf("plan cache metrics missing: %s", metricsBody)
	}
}

func TestAskCacheAndCheapModelRouting(t *testing.T) {
	var (
		mu     sync.Mutex
		calls  []string
		answer = "В планах на неделю: позвонить врачу."
	)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(data, &req)
		mu.Lock()
		calls = append(calls, req.Model)
		mu.Unlock()
		writeSSEText(w, answer)
	})
	srv, _ := newAPI(t, "", upstream, func(cfg *config.Config) {
		cfg.LLMModel = "primary-model"
		cfg.LLMCheapModel = "cheap-model"
	})
	token := registerUser(t, srv, "denis", "s3cret-pass")

	ask := func(question string) string {
		resp, raw := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, fmt.Sprintf(`{"question":%q}`, question))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("ask %q: %d %s", question, resp.StatusCode, raw)
		}
		return string(raw)
	}
	first := ask("Что у меня в планах на неделю?")
	if !strings.Contains(first, answer) {
		t.Fatalf("first ask answer missing: %s", first)
	}
	second := ask("Что у меня в планах на неделю?")
	if !strings.Contains(second, answer) || !strings.Contains(second, `"cached":true`) {
		t.Fatalf("second ask should be served from cache: %s", second)
	}
	mu.Lock()
	if len(calls) != 1 || calls[0] != "cheap-model" {
		t.Fatalf("simple ask must hit cheap model once via cache, got %v", calls)
	}
	mu.Unlock()

	// A mutating phrase stays on the reliable primary model.
	_ = ask("Создай заметку про встречу")
	mu.Lock()
	if len(calls) != 2 || calls[1] != "primary-model" {
		t.Fatalf("mutating question must use primary model, got %v", calls)
	}
	mu.Unlock()

	// Data changes invalidate cached answers even for the same simple question.
	if resp, raw := doJSON(t, http.MethodPost, srv.URL+"/api/v1/notes", token, `{"title":"Новая","body":"Текст"}`); resp.StatusCode != http.StatusCreated {
		t.Fatalf("create note: %d %s", resp.StatusCode, raw)
	}
	_ = ask("Что у меня в планах на неделю?")
	mu.Lock()
	if len(calls) != 3 || calls[2] != "cheap-model" {
		t.Fatalf("changed data must bypass ask cache, got %v", calls)
	}
	mu.Unlock()

	resp, metricsBody := doJSON(t, http.MethodGet, srv.URL+"/metrics", token, "")
	_ = resp
	if !bytes.Contains(metricsBody, []byte(`noteai_cache_events_total{kind="ask",result="hit"} 1`)) {
		t.Fatalf("ask cache hit metric missing: %s", metricsBody)
	}
}

func TestUserRateLimitMessageAndRetryAfter(t *testing.T) {
	srv, _ := newAPI(t, "", defaultUpstream(), func(cfg *config.Config) {
		cfg.UserRatePerMinute = 1
		cfg.UserRatePerDay = 0
	})
	token := registerUser(t, srv, "denis", "s3cret-pass")
	body := `{"question":"Что у меня в планах на этой неделе?"}`
	if resp, raw := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, body); resp.StatusCode != http.StatusOK {
		t.Fatalf("first ask: %d %s", resp.StatusCode, raw)
	}
	resp, raw := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, body)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("rate limited ask: want 429, got %d %s", resp.StatusCode, raw)
	}
	if !bytes.Contains(raw, []byte(`"error":"user_rate_limit"`)) || !bytes.Contains(raw, []byte("Слишком много запросов")) {
		t.Fatalf("unclear rate limit body: %s", raw)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("Retry-After header is missing")
	}
}

func TestDailyBudgetRejectsModelCallButServesCache(t *testing.T) {
	srv, _ := newAPI(t, "", defaultUpstream(), func(cfg *config.Config) {
		cfg.DailyBudgetUSD = 1e-9
	})
	token := registerUser(t, srv, "denis", "s3cret-pass")
	first := `{"question":"Что у меня в планах на этой неделе?"}`
	if resp, raw := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, first); resp.StatusCode != http.StatusOK {
		t.Fatalf("first ask: %d %s", resp.StatusCode, raw)
	}
	// A different question needs the model, but the daily budget is exhausted.
	resp, raw := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"Какие у меня планы на завтра?"}`)
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("budget exceeded ask: want 402, got %d %s", resp.StatusCode, raw)
	}
	if !bytes.Contains(raw, []byte(`"error":"daily_budget_exceeded"`)) || !bytes.Contains(raw, []byte("дневной бюджет")) {
		t.Fatalf("unclear budget body: %s", raw)
	}
	// The cached answer still works without spending model budget.
	resp, raw = doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, first)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"cached":true`)) {
		t.Fatalf("cached ask should bypass budget: %d %s", resp.StatusCode, raw)
	}
}

func TestQueueFullReturnsClearServiceBusyError(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		once.Do(func() { close(started) })
		<-release
		writeSSEText(w, "Готово.")
	})
	srv, _ := newAPI(t, "", upstream, func(cfg *config.Config) {
		cfg.QueueConcurrency = 1
		cfg.QueueMaxWaiting = 0
	})
	token := registerUser(t, srv, "denis", "s3cret-pass")
	firstDone := make(chan int, 1)
	go func() {
		resp, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"Что у меня в планах?"}`)
		firstDone <- resp.StatusCode
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first request did not reach model")
	}
	resp, raw := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"Какие планы на завтра?"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("overloaded ask: want 503, got %d %s", resp.StatusCode, raw)
	}
	if !bytes.Contains(raw, []byte(`"error":"queue_full"`)) || !bytes.Contains(raw, []byte("перегружен")) {
		t.Fatalf("unclear queue full body: %s", raw)
	}
	close(release)
	if code := <-firstDone; code != http.StatusOK {
		t.Fatalf("first ask: got %d", code)
	}
}

func TestModelOutageProducesFriendlySSEError(t *testing.T) {
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEmbeddings(r) {
			writeEmbeddings(w, r)
			return
		}
		http.Error(w, `{"error":{"message":"upstream exploded"}}`, http.StatusServiceUnavailable)
	})
	srv, _ := newAPI(t, "", upstream, nil)
	token := registerUser(t, srv, "denis", "s3cret-pass")
	resp, raw := doJSON(t, http.MethodPost, srv.URL+"/api/v1/ask", token, `{"question":"Что в планах?"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask with model outage should start SSE: %d %s", resp.StatusCode, raw)
	}
	events := readSSE(t, bytes.NewReader(raw))
	var errMsg string
	for _, ev := range events {
		if ev.Event == "error" {
			errMsg, _ = ev.Data["message"].(string)
		}
	}
	if errMsg == "" || !strings.Contains(errMsg, "Модель сейчас недоступна") {
		t.Fatalf("want friendly model outage SSE error, got events=%+v", events)
	}
}
