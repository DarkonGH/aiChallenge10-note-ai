package observer

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testService(t *testing.T) (*Service, *Store) {
	t.Helper()
	st, err := OpenStore(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := Config{
		DefaultIntervalMin: 180,
		DefaultBudgetUSD:   1.0,
		AlertWindow:        5 * time.Minute,
		ErrorRateThreshold: 0.2,
		MinErrors:          3,
		AlertCooldown:      30 * time.Minute,
		Timezone:           "Europe/Moscow",
	}
	loc, _ := time.LoadLocation(cfg.Timezone)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return &Service{cfg: cfg, store: st, loc: loc, log: logger}, st
}

func TestCommandsScheduleBudgetAndToggle(t *testing.T) {
	svc, st := testService(t)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	reply, handled, sendNow := svc.applyCommand(context.Background(), "Присылай отчёты раз в 3 часа", now)
	if !handled || sendNow || !strings.Contains(reply, "раз в 3 ч") {
		t.Fatalf("schedule reply: %q handled=%v sendNow=%v", reply, handled, sendNow)
	}
	settings, err := st.LoadSettings(svc.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if settings.IntervalMinutes != 180 || !settings.ReportsEnabled {
		t.Fatalf("unexpected settings: %+v", settings)
	}
	if diff := settings.NextReportAt.Sub(now); diff != 3*time.Hour {
		t.Fatalf("next report diff: %v", diff)
	}

	// Short form «раз в 4ч» and «каждые 4ч» must also be understood.
	for _, phrase := range []string{"делай раз в 4ч", "каждые 4 ч"} {
		reply, handled, sendNow = svc.applyCommand(context.Background(), phrase, now)
		if !handled || sendNow || !strings.Contains(reply, "раз в 4 ч") {
			t.Fatalf("short schedule %q: reply=%q handled=%v sendNow=%v", phrase, reply, handled, sendNow)
		}
		settings, err = st.LoadSettings(svc.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if settings.IntervalMinutes != 240 || !settings.ReportsEnabled {
			t.Fatalf("short schedule %q settings: %+v", phrase, settings)
		}
		if diff := settings.NextReportAt.Sub(now); diff != 4*time.Hour {
			t.Fatalf("short schedule %q next diff: %v", phrase, diff)
		}
	}

	reply, handled, _ = svc.applyCommand(context.Background(), "каждые 30 минут", now)
	if !handled || !strings.Contains(reply, "30 мин") {
		t.Fatalf("minutes reply: %q", reply)
	}
	settings, _ = st.LoadSettings(svc.cfg)
	if settings.IntervalMinutes != 30 {
		t.Fatalf("interval: %d", settings.IntervalMinutes)
	}

	reply, handled, _ = svc.applyCommand(context.Background(), "бюджет $2.5 в день", now)
	if !handled || !strings.Contains(reply, "2.50") {
		t.Fatalf("budget reply: %q", reply)
	}
	settings, _ = st.LoadSettings(svc.cfg)
	if settings.BudgetDailyUSD != 2.5 {
		t.Fatalf("budget: %v", settings.BudgetDailyUSD)
	}

	if _, handled, _ = svc.applyCommand(context.Background(), "отключи отчёты", now); !handled {
		t.Fatal("disable not handled")
	}
	settings, _ = st.LoadSettings(svc.cfg)
	if settings.ReportsEnabled {
		t.Fatal("reports should be disabled")
	}
	if _, handled, _ = svc.applyCommand(context.Background(), "включи отчёты", now); !handled {
		t.Fatal("enable not handled")
	}
	settings, _ = st.LoadSettings(svc.cfg)
	if !settings.ReportsEnabled {
		t.Fatal("reports should be enabled")
	}

	reply, handled, _ = svc.applyCommand(context.Background(), "покажи настройки", now)
	if !handled || !strings.Contains(reply, "$2.50") || !strings.Contains(reply, "раз в 30 мин") {
		t.Fatalf("settings reply: %q", reply)
	}

	_, handled, sendNow = svc.applyCommand(context.Background(), "пришли отчёт сейчас", now)
	if !handled || !sendNow {
		t.Fatalf("send now: handled=%v sendNow=%v", handled, sendNow)
	}

	if _, handled, _ = svc.applyCommand(context.Background(), "как дела у сервиса?", now); handled {
		t.Fatal("non-command should not be handled")
	}
}

func TestVKMessageParsing(t *testing.T) {
	wrapped := json.RawMessage(`{"message":{"id":1,"peer_id":2000000001,"from_id":42,"text":" привет "}}`)
	msg, ok := parseVKMessage(wrapped)
	if !ok || msg.PeerID != 2000000001 || msg.FromID != 42 || msg.Text != "привет" {
		t.Fatalf("wrapped parse: %+v ok=%v", msg, ok)
	}
	direct := json.RawMessage(`{"id":2,"peer_id":42,"from_id":42,"text":"hi"}`)
	msg, ok = parseVKMessage(direct)
	if !ok || msg.PeerID != 42 || msg.Text != "hi" {
		t.Fatalf("direct parse: %+v ok=%v", msg, ok)
	}
	if _, ok := parseVKMessage(json.RawMessage(`{"foo":"bar"}`)); ok {
		t.Fatal("invalid object must not parse")
	}
}

func TestAlertsAreSentAndDeduplicated(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path != "/api/v1/monitor/overview" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		// High error rate and high spend for both alert window and day budget.
		_, _ = w.Write([]byte(`{"requests":10,"errors":5,"error_rate":0.5,"retries":2,"cost_usd":3.0,"tokens":{"prompt":10,"completion":5,"total":15},"avg_duration_ms":100,"p95_duration_ms":200}`))
	}))
	defer fake.Close()

	cfg := Config{
		APIURL:             fake.URL,
		HealthURL:          fake.URL + "/healthz",
		HealthTimeout:      time.Second,
		Token:              "obs",
		Timezone:           "Europe/Moscow",
		AlertWindow:        5 * time.Minute,
		ErrorRateThreshold: 0.2,
		MinErrors:          3,
		AlertCooldown:      30 * time.Minute,
		DefaultIntervalMin: 180,
		DefaultBudgetUSD:   1.0,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(cfg, st, NewMonitorClient(fake.URL, "obs", time.Second), nil, nil, logger)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	settings, _ := st.LoadSettings(cfg)
	settings.ReportsEnabled = false
	_ = st.SaveSettings(settings)

	svc.checkAlerts(context.Background(), now, settings)
	if v, _ := st.State("last_error_alert_at", ""); v == "" {
		t.Fatal("error alert state not saved")
	}
	if v, _ := st.State("budget_alert_date", ""); v != "2026-12-17" {
		t.Fatalf("budget alert date: %q", v)
	}

	// Remove error alert state but keep cooldown? Instead verify budget alert is
	// not repeated on the same day by checking state stays and second check
	// doesn't change it.
	svc.checkAlerts(context.Background(), now.Add(5*time.Minute), settings)
	if v, _ := st.State("budget_alert_date", ""); v != "2026-12-17" {
		t.Fatalf("budget alert date changed: %q", v)
	}
}

func TestOutageAlertAndRecoveryWithoutMonitorAPI(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var (
		mu            sync.Mutex
		healthy       = false
		overviewCalls int
		vkMessages    []string
	)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			mu.Lock()
			ok := healthy
			mu.Unlock()
			if !ok {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/api/v1/monitor/overview":
			mu.Lock()
			overviewCalls++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"requests":0,"errors":0,"error_rate":0,"retries":0,"cost_usd":0,"tokens":{"prompt":0,"completion":0,"total":0},"avg_duration_ms":0,"p95_duration_ms":0}`))
		case "/messages.send":
			_ = r.ParseForm()
			mu.Lock()
			vkMessages = append(vkMessages, r.Form.Get("message"))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"response":1}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()

	cfg := Config{
		APIURL:             fake.URL,
		HealthURL:          fake.URL + "/healthz",
		HealthTimeout:      time.Second,
		Token:              "obs",
		VKAPIToken:         "vk-token",
		VKGroupID:          "1",
		VKAdminUserID:      "42",
		VKAPIBase:          fake.URL,
		Timezone:           "Europe/Moscow",
		AlertWindow:        5 * time.Minute,
		ErrorRateThreshold: 0.2,
		MinErrors:          3,
		AlertCooldown:      30 * time.Minute,
		DefaultIntervalMin: 180,
		DefaultBudgetUSD:   1.0,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	vk := NewVKClient(cfg.VKAPIToken, cfg.VKGroupID, cfg.VKAPIBase, time.Second)
	svc := NewService(cfg, st, NewMonitorClient(fake.URL, "obs", time.Second), nil, vk, logger)
	now := time.Date(2026, 12, 18, 18, 40, 0, 0, time.UTC)
	settings, _ := st.LoadSettings(cfg)
	settings.ReportsEnabled = false

	// note-ai is down: alert must be sent without touching monitor API or LLM.
	svc.checkAlerts(context.Background(), now, settings)
	svc.checkAlerts(context.Background(), now.Add(time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 1 {
		t.Fatalf("want exactly one outage alert, got %d: %v", len(vkMessages), vkMessages)
	}
	if !strings.Contains(vkMessages[0], "Note AI недоступен") || !strings.Contains(vkMessages[0], "health HTTP 503") {
		t.Fatalf("bad outage alert: %q", vkMessages[0])
	}
	if overviewCalls != 0 {
		t.Fatalf("monitor API called %d times while down", overviewCalls)
	}
	mu.Unlock()
	if since, _ := st.State("service_down_since", ""); since == "" {
		t.Fatal("down transition was not persisted")
	}

	// Scheduled report during the outage is short deterministic text, not an LLM essay.
	report := svc.buildReport(context.Background(), now.Add(-time.Hour), now.Add(5*time.Minute), now.Add(5*time.Minute))
	if !strings.Contains(report, "Note AI недоступен") || !strings.Contains(report, "уже 5 мин") {
		t.Fatalf("bad outage report: %q", report)
	}
	if strings.Contains(report, "Не удалось получить метрики мониторинга") {
		t.Fatalf("outage report should not include monitor API fallback error: %q", report)
	}

	// Service recovers: one recovery message, state cleared, monitoring resumes.
	mu.Lock()
	healthy = true
	mu.Unlock()
	svc.checkAlerts(context.Background(), now.Add(6*time.Minute), settings)
	svc.checkAlerts(context.Background(), now.Add(7*time.Minute), settings)
	mu.Lock()
	defer mu.Unlock()
	if len(vkMessages) != 2 {
		t.Fatalf("want outage + recovery messages, got %d: %v", len(vkMessages), vkMessages)
	}
	if !strings.Contains(vkMessages[1], "Note AI снова доступен") || !strings.Contains(vkMessages[1], "6 мин") {
		t.Fatalf("bad recovery message: %q", vkMessages[1])
	}
	if overviewCalls == 0 {
		t.Fatal("monitor API was not called after recovery")
	}
	if since, _ := st.State("service_down_since", ""); since != "" {
		t.Fatalf("down state not cleared: %q", since)
	}
}

func TestNginxOutageAlertAndRecoveryWhileAPIHealthy(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var (
		mu         sync.Mutex
		nginxOK    = false
		overview   int
		vkMessages []string
	)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/nginx/":
			mu.Lock()
			ok := nginxOK
			mu.Unlock()
			if !ok {
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/api/v1/monitor/overview":
			mu.Lock()
			overview++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"requests":0,"errors":0,"error_rate":0,"retries":0,"cost_usd":0,"tokens":{"prompt":0,"completion":0,"total":0},"avg_duration_ms":0,"p95_duration_ms":0}`))
		case "/messages.send":
			_ = r.ParseForm()
			mu.Lock()
			vkMessages = append(vkMessages, r.Form.Get("message"))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"response":1}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()

	cfg := Config{
		APIURL:             fake.URL,
		HealthURL:          fake.URL + "/healthz",
		NginxURL:           fake.URL + "/nginx/",
		HealthTimeout:      time.Second,
		Token:              "obs",
		VKAPIToken:         "vk-token",
		VKGroupID:          "1",
		VKAdminUserID:      "42",
		VKAPIBase:          fake.URL,
		Timezone:           "Europe/Moscow",
		AlertWindow:        5 * time.Minute,
		ErrorRateThreshold: 0.2,
		MinErrors:          3,
		AlertCooldown:      30 * time.Minute,
		DefaultIntervalMin: 180,
		DefaultBudgetUSD:   1.0,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	vk := NewVKClient(cfg.VKAPIToken, cfg.VKGroupID, cfg.VKAPIBase, time.Second)
	svc := NewService(cfg, st, NewMonitorClient(fake.URL, "obs", time.Second), nil, vk, logger)
	now := time.Date(2026, 12, 18, 19, 0, 0, 0, time.UTC)
	settings, _ := st.LoadSettings(cfg)
	settings.ReportsEnabled = false

	// note-ai is healthy, nginx is down: alert must still fire and be deduplicated.
	svc.checkAlerts(context.Background(), now, settings)
	svc.checkAlerts(context.Background(), now.Add(time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 1 || !strings.Contains(vkMessages[0], "Nginx недоступен") || !strings.Contains(vkMessages[0], "health HTTP 502") {
		t.Fatalf("want one nginx outage alert, got %v", vkMessages)
	}
	if overview == 0 {
		t.Fatal("note-ai monitor API should still be polled while only nginx is down")
	}
	mu.Unlock()
	if v, _ := st.State("nginx_down_since", ""); v == "" {
		t.Fatal("nginx down state not persisted")
	}

	report := svc.buildReport(context.Background(), now.Add(-time.Hour), now.Add(5*time.Minute), now.Add(5*time.Minute))
	if !strings.Contains(report, "Nginx недоступен") || !strings.Contains(report, "уже 5 мин") {
		t.Fatalf("bad nginx outage report: %q", report)
	}
	if strings.Contains(report, "Note AI недоступен") || strings.Contains(report, "Метрики запросов и расходов сейчас недоступны") {
		t.Fatalf("nginx-only report should not claim note-ai API is down: %q", report)
	}

	// An admin question while nginx is down gets the same short diagnosis and
	// never reaches the LLM agent (agent is nil here; reaching it would panic).
	svc.handleMessage(context.Background(), VKMessage{PeerID: 42, FromID: 42, Text: "что с сервисом?"})
	mu.Lock()
	if len(vkMessages) != 2 || !strings.Contains(vkMessages[1], "Nginx недоступен") {
		t.Fatalf("admin question should return nginx status, got %v", vkMessages)
	}
	nginxOK = true
	mu.Unlock()

	svc.checkAlerts(context.Background(), now.Add(6*time.Minute), settings)
	svc.checkAlerts(context.Background(), now.Add(7*time.Minute), settings)
	mu.Lock()
	defer mu.Unlock()
	if len(vkMessages) != 3 {
		t.Fatalf("want nginx outage + answer + recovery, got %v", vkMessages)
	}
	if !strings.Contains(vkMessages[2], "Nginx снова доступен") || !strings.Contains(vkMessages[2], "6 мин") {
		t.Fatalf("bad nginx recovery message: %q", vkMessages[2])
	}
	if v, _ := st.State("nginx_down_since", ""); v != "" {
		t.Fatalf("nginx down state not cleared: %q", v)
	}
}

func TestAdaptiveScheduleCommandAndTick(t *testing.T) {
	svc, st := testService(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	reply, handled, sendNow := svc.applyCommand(context.Background(),
		"если данных нет присылай раз в 6ч а если есть нагрузка то раз в 2ч", now)
	if !handled || sendNow {
		t.Fatalf("adaptive command: handled=%v sendNow=%v reply=%q", handled, sendNow, reply)
	}
	if !strings.Contains(reply, "без нагрузки — раз в 6 ч") || !strings.Contains(reply, "при нагрузке — раз в 2 ч") {
		t.Fatalf("unexpected reply: %q", reply)
	}
	settings, err := st.LoadSettings(svc.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.AdaptiveEnabled || settings.IdleIntervalMinutes != 360 || settings.BusyIntervalMinutes != 120 {
		t.Fatalf("unexpected adaptive settings: %+v", settings)
	}
	if settings.IntervalMinutes != 360 || settings.NextReportAt.Sub(now) != 6*time.Hour {
		t.Fatalf("unexpected initial adaptive schedule: %+v", settings)
	}

	var (
		mu       sync.Mutex
		requests = 5
	)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/monitor/overview" {
			t.Errorf("unexpected path %s", r.URL.Path)
			return
		}
		mu.Lock()
		n := requests
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"requests": n, "errors": 0, "error_rate": 0})
	}))
	defer fake.Close()
	svc.monitor = NewMonitorClient(fake.URL, "obs", time.Second)

	// A scheduled report with traffic in its window switches next interval to 2h.
	settings.NextReportAt = now
	settings.IntervalMinutes = 360
	if err := st.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	svc.tick(context.Background(), now)
	settings, _ = st.LoadSettings(svc.cfg)
	if settings.IntervalMinutes != 120 || settings.NextReportAt.Sub(now) != 2*time.Hour {
		t.Fatalf("after busy report: %+v", settings)
	}

	// No traffic in the next 2h window switches the next interval back to 6h.
	mu.Lock()
	requests = 0
	mu.Unlock()
	later := now.Add(2 * time.Hour)
	svc.tick(context.Background(), later)
	settings, _ = st.LoadSettings(svc.cfg)
	if settings.IntervalMinutes != 360 || settings.NextReportAt.Sub(later) != 6*time.Hour {
		t.Fatalf("after idle report: %+v", settings)
	}

	// Traffic appearing before an idle report shortens the wait to 2h.
	mu.Lock()
	requests = 3
	mu.Unlock()
	soon := later.Add(10 * time.Minute)
	svc.tick(context.Background(), soon)
	settings, _ = st.LoadSettings(svc.cfg)
	if settings.IntervalMinutes != 120 || settings.NextReportAt.Sub(soon) != 2*time.Hour {
		t.Fatalf("traffic should shorten idle schedule: %+v", settings)
	}

	// A manual interval command turns adaptive mode off.
	if _, handled, _ = svc.applyCommand(context.Background(), "раз в 3 часа", now); !handled {
		t.Fatal("manual schedule not handled")
	}
	settings, _ = st.LoadSettings(svc.cfg)
	if settings.AdaptiveEnabled || settings.IntervalMinutes != 180 {
		t.Fatalf("manual schedule should disable adaptive: %+v", settings)
	}
}
