package httpapi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"noteai/internal/config"
	"noteai/internal/llm"
	"noteai/internal/store"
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
		Addr:            ":0",
		APIToken:        token,
		LLMBaseURL:      up.URL,
		LLMModel:        "fake-model",
		ContextNotes:    5,
		ContextChars:    6000,
		RequestTimeout:  10 * time.Second,
		Registration:    "open",
		DefaultTimezone: "Europe/Moscow",
	}
	if mutate != nil {
		mutate(&cfg)
	}
	api := New(cfg, st, llm.New(up.URL, "", "fake-model", 10*time.Second), slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	if !strings.Contains(prompt, "Стоматолог") || !strings.Contains(prompt, "Ближайшие планы") {
		t.Fatalf("prompt must include upcoming plans: %s", prompt)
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

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
