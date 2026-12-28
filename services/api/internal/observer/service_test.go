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

	"noteai/internal/llm"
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

func TestDayScheduleCommandAndAgentTools(t *testing.T) {
	svc, st := testService(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	for _, phrase := range []string{"Присылай сводку раз в день", "каждый день", "ежедневно"} {
		reply, handled, sendNow := svc.applyCommand(context.Background(), phrase, now)
		if !handled || sendNow || !strings.Contains(reply, "раз в 1 день") {
			t.Fatalf("day command %q: reply=%q handled=%v sendNow=%v", phrase, reply, handled, sendNow)
		}
		settings, err := st.LoadSettings(svc.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if settings.IntervalMinutes != 1440 || !settings.ReportsEnabled || settings.AdaptiveEnabled {
			t.Fatalf("day command %q settings: %+v", phrase, settings)
		}
		if diff := settings.NextReportAt.Sub(now); diff != 24*time.Hour {
			t.Fatalf("day command %q next diff: %v", phrase, diff)
		}
	}

	reply, handled, _ := svc.applyCommand(context.Background(), "присылай еженедельно", now)
	if !handled || !strings.Contains(reply, "раз в 7 дней") {
		t.Fatalf("week reply: %q handled=%v", reply, handled)
	}
	settings, _ := st.LoadSettings(svc.cfg)
	if settings.IntervalMinutes != 7*24*60 || settings.NextReportAt.Sub(now) != 7*24*time.Hour {
		t.Fatalf("week settings: %+v", settings)
	}

	loc, _ := time.LoadLocation(svc.cfg.Timezone)
	agent := &Agent{Store: st, Config: svc.cfg, Loc: loc}
	raw, err := agent.executeTool(context.Background(), "get_schedule", `{}`)
	if err != nil {
		t.Fatalf("get_schedule: %v", err)
	}
	snapshot, ok := raw.(map[string]any)
	if !ok || snapshot["interval_minutes"] != 10080 || snapshot["timezone"] != "Europe/Moscow" {
		t.Fatalf("bad schedule snapshot: %#v", raw)
	}

	if _, err := agent.executeTool(context.Background(), "set_schedule", `{"interval_minutes":180}`); err != nil {
		t.Fatalf("set_schedule interval: %v", err)
	}
	settings, _ = st.LoadSettings(svc.cfg)
	if settings.IntervalMinutes != 180 || !settings.ReportsEnabled || settings.AdaptiveEnabled || settings.NextReportAt.IsZero() {
		t.Fatalf("agent interval settings: %+v", settings)
	}

	raw, err = agent.executeTool(context.Background(), "set_schedule", `{"adaptive_enabled":true,"idle_interval_minutes":360,"busy_interval_minutes":120}`)
	if err != nil {
		t.Fatalf("set_schedule adaptive: %v", err)
	}
	snapshot = raw.(map[string]any)
	settings, _ = st.LoadSettings(svc.cfg)
	if !settings.AdaptiveEnabled || settings.IdleIntervalMinutes != 360 || settings.BusyIntervalMinutes != 120 ||
		settings.IntervalMinutes != 360 || !settings.ReportsEnabled || snapshot["interval_minutes"] != 360 {
		t.Fatalf("agent adaptive settings: %+v snapshot=%#v", settings, snapshot)
	}

	if _, err := agent.executeTool(context.Background(), "set_schedule", `{"reports_enabled":false}`); err != nil {
		t.Fatalf("set_schedule reports_enabled: %v", err)
	}
	settings, _ = st.LoadSettings(svc.cfg)
	if settings.ReportsEnabled {
		t.Fatal("reports should be disabled by agent tool")
	}

	for _, args := range []string{`{}`, `{"interval_minutes":0}`, `{"interval_minutes":10081}`, `{"idle_interval_minutes":0}`, `{"busy_interval_minutes":10081}`} {
		if _, err := agent.executeTool(context.Background(), "set_schedule", args); err == nil {
			t.Fatalf("set_schedule %s should fail", args)
		}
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

func writeVMValue(w http.ResponseWriter, value string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1790000000,"` + value + `"]}]}}`))
}

func TestAlertsAreSentAndDeduplicated(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query":
			writeVMValue(w, "1")
			return
		case "/healthz":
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
		APIURL:              fake.URL,
		HealthURL:           fake.URL + "/healthz",
		VMURL:               fake.URL,
		HealthTimeout:       time.Second,
		HealthFailThreshold: 3,
		Token:               "obs",
		Timezone:            "Europe/Moscow",
		AlertWindow:         5 * time.Minute,
		ErrorRateThreshold:  0.2,
		MinErrors:           3,
		AlertCooldown:       30 * time.Minute,
		DefaultIntervalMin:  180,
		DefaultBudgetUSD:    1.0,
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
		appUp         = "0"
		overviewCalls int
		healthCalls   int
		vkMessages    []string
	)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query":
			if q := r.URL.Query().Get("query"); q != appUpMetric {
				t.Errorf("unexpected metric query %q", q)
			}
			mu.Lock()
			v := appUp
			mu.Unlock()
			writeVMValue(w, v)
		case "/healthz":
			mu.Lock()
			healthCalls++
			mu.Unlock()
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
		APIURL:              fake.URL,
		HealthURL:           fake.URL + "/healthz",
		VMURL:               fake.URL,
		HealthTimeout:       time.Second,
		HealthFailThreshold: 3,
		Token:               "obs",
		VKAPIToken:          "vk-token",
		VKGroupID:           "1",
		VKAdminUserID:       "42",
		VKAPIBase:           fake.URL,
		Timezone:            "Europe/Moscow",
		AlertWindow:         5 * time.Minute,
		ErrorRateThreshold:  0.2,
		MinErrors:           3,
		AlertCooldown:       30 * time.Minute,
		DefaultIntervalMin:  180,
		DefaultBudgetUSD:    1.0,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	vk := NewVKClient(cfg.VKAPIToken, cfg.VKGroupID, cfg.VKAPIBase, time.Second)
	svc := NewService(cfg, st, NewMonitorClient(fake.URL, "obs", time.Second), nil, vk, logger)
	now := time.Date(2026, 12, 18, 18, 40, 0, 0, time.UTC)
	settings, _ := st.LoadSettings(cfg)
	settings.ReportsEnabled = false

	// The up metric is 0: no HTTP probe is made and the first two bad ticks
	// only increment the failure counter without alerting.
	svc.checkAlerts(context.Background(), now, settings)
	svc.checkAlerts(context.Background(), now.Add(time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 0 || overviewCalls != 0 || healthCalls != 0 {
		t.Fatalf("transient failures must not alert or probe: messages=%v overview=%d health=%d", vkMessages, overviewCalls, healthCalls)
	}
	mu.Unlock()
	if count, _ := st.State("service_health_fail_count", ""); count != "2" {
		t.Fatalf("fail count = %q, want 2", count)
	}

	// Third consecutive bad tick reaches the threshold and sends one alert.
	svc.checkAlerts(context.Background(), now.Add(2*time.Minute), settings)
	svc.checkAlerts(context.Background(), now.Add(3*time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 1 {
		t.Fatalf("want exactly one outage alert, got %d: %v", len(vkMessages), vkMessages)
	}
	if !strings.Contains(vkMessages[0], "Note AI недоступен") || !strings.Contains(vkMessages[0], `up{job="note-ai"} = 0`) {
		t.Fatalf("bad outage alert: %q", vkMessages[0])
	}
	if overviewCalls != 0 || healthCalls != 0 {
		t.Fatalf("down service must not trigger monitor API or HTTP probe: overview=%d health=%d", overviewCalls, healthCalls)
	}
	mu.Unlock()
	if since, _ := st.State("service_down_since", ""); since == "" {
		t.Fatal("down transition was not persisted")
	}

	// Scheduled report during the outage is short deterministic text, not an LLM essay.
	report := svc.buildReport(context.Background(), now.Add(-time.Hour), now.Add(5*time.Minute), now.Add(5*time.Minute))
	if !strings.Contains(report, "Note AI недоступен") || !strings.Contains(report, "уже 3 мин") {
		t.Fatalf("bad outage report: %q", report)
	}
	if strings.Contains(report, "Не удалось получить метрики мониторинга") {
		t.Fatalf("outage report should not include monitor API fallback error: %q", report)
	}

	// Service recovers: one recovery message, state cleared, monitoring resumes.
	mu.Lock()
	appUp = "1"
	mu.Unlock()
	svc.checkAlerts(context.Background(), now.Add(6*time.Minute), settings)
	svc.checkAlerts(context.Background(), now.Add(7*time.Minute), settings)
	mu.Lock()
	defer mu.Unlock()
	if len(vkMessages) != 2 {
		t.Fatalf("want outage + recovery messages, got %d: %v", len(vkMessages), vkMessages)
	}
	if !strings.Contains(vkMessages[1], "Note AI снова доступен") || !strings.Contains(vkMessages[1], "4 мин") {
		t.Fatalf("bad recovery message: %q", vkMessages[1])
	}
	if overviewCalls == 0 || healthCalls == 0 {
		t.Fatalf("monitor API or HTTP probe was not called after recovery: overview=%d health=%d", overviewCalls, healthCalls)
	}
	if since, _ := st.State("service_down_since", ""); since != "" {
		t.Fatalf("down state not cleared: %q", since)
	}
	if count, _ := st.State("service_health_fail_count", ""); count != "0" {
		t.Fatalf("fail count not reset: %q", count)
	}
}

func TestHealthRequiresMetricThenHTTPAndIgnoresUnknown(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var (
		mu           sync.Mutex
		metricValue  = "0"
		vmError      bool
		healthStatus = http.StatusOK
		healthCalls  int
		vkMessages   []string
	)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query":
			mu.Lock()
			fail := vmError
			v := metricValue
			mu.Unlock()
			if fail {
				http.Error(w, "vm unavailable", http.StatusInternalServerError)
				return
			}
			writeVMValue(w, v)
		case "/healthz":
			mu.Lock()
			healthCalls++
			status := healthStatus
			mu.Unlock()
			if status != http.StatusOK {
				http.Error(w, "unhealthy", status)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/api/v1/monitor/overview":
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
		APIURL:              fake.URL,
		HealthURL:           fake.URL + "/healthz",
		VMURL:               fake.URL,
		HealthTimeout:       time.Second,
		HealthFailThreshold: 2,
		Token:               "obs",
		VKAPIToken:          "vk-token",
		VKGroupID:           "1",
		VKAdminUserID:       "42",
		VKAPIBase:           fake.URL,
		Timezone:            "Europe/Moscow",
		AlertWindow:         5 * time.Minute,
		ErrorRateThreshold:  0.2,
		MinErrors:           3,
		AlertCooldown:       30 * time.Minute,
		DefaultIntervalMin:  180,
		DefaultBudgetUSD:    1.0,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	vk := NewVKClient(cfg.VKAPIToken, cfg.VKGroupID, cfg.VKAPIBase, time.Second)
	svc := NewService(cfg, st, NewMonitorClient(fake.URL, "obs", time.Second), nil, vk, logger)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	settings, _ := st.LoadSettings(cfg)
	settings.ReportsEnabled = false

	// metric 0: no HTTP probe, transient failure clears on the next good tick.
	svc.checkAlerts(context.Background(), now, settings)
	mu.Lock()
	mu.Unlock()
	if count, _ := st.State("service_health_fail_count", ""); count != "1" {
		t.Fatalf("fail count = %q, want 1", count)
	}
	mu.Lock()
	metricValue = "1"
	mu.Unlock()
	svc.checkAlerts(context.Background(), now.Add(time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 0 || healthCalls != 1 {
		t.Fatalf("transient metric dip should not alert: messages=%v health=%d", vkMessages, healthCalls)
	}
	mu.Unlock()
	if count, _ := st.State("service_health_fail_count", ""); count != "0" {
		t.Fatalf("fail count after recovery = %q, want 0", count)
	}

	// metric 1 but /healthz 503: probe is made, alert after two failures.
	mu.Lock()
	healthStatus = http.StatusServiceUnavailable
	mu.Unlock()
	svc.checkAlerts(context.Background(), now.Add(2*time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 0 {
		t.Fatalf("first HTTP failure must not alert: %v", vkMessages)
	}
	mu.Unlock()
	svc.checkAlerts(context.Background(), now.Add(3*time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 1 || !strings.Contains(vkMessages[0], "Note AI недоступен") ||
		!strings.Contains(vkMessages[0], `up{job="note-ai"} = 1`) || !strings.Contains(vkMessages[0], "health HTTP 503") {
		t.Fatalf("bad HTTP outage alert: %v", vkMessages)
	}
	beforeHealth := healthCalls
	mu.Unlock()

	// Unknown VM state must not alert and must not probe HTTP.
	mu.Lock()
	vmError = true
	mu.Unlock()
	svc.checkAlerts(context.Background(), now.Add(4*time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 1 || healthCalls != beforeHealth {
		t.Fatalf("unknown metric state must not alert or probe: messages=%v health=%d", vkMessages, healthCalls)
	}
	vmError = false
	healthStatus = http.StatusOK
	mu.Unlock()

	svc.checkAlerts(context.Background(), now.Add(5*time.Minute), settings)
	mu.Lock()
	defer mu.Unlock()
	if len(vkMessages) != 2 || !strings.Contains(vkMessages[1], "Note AI снова доступен") || !strings.Contains(vkMessages[1], "2 мин") {
		t.Fatalf("bad recovery after HTTP outage: %v", vkMessages)
	}
	if v, _ := st.State("service_down_since", ""); v != "" {
		t.Fatalf("down state not cleared: %q", v)
	}
}

func TestNginxOutageAlertAndRecoveryWhileAPIHealthy(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var (
		mu              sync.Mutex
		appUp           = "1"
		nginxActive     = "0"
		nginxStatus     = http.StatusBadGateway
		nginxProbeCalls int
		overview        int
		vkMessages      []string
	)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query":
			q := r.URL.Query().Get("query")
			mu.Lock()
			switch q {
			case appUpMetric:
				writeVMValue(w, appUp)
			case nginxActiveMetric:
				writeVMValue(w, nginxActive)
			default:
				t.Errorf("unexpected metric query %q", q)
			}
			mu.Unlock()
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/nginx/":
			mu.Lock()
			nginxProbeCalls++
			status := nginxStatus
			mu.Unlock()
			if status != http.StatusOK {
				http.Error(w, "bad gateway", status)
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
		APIURL:              fake.URL,
		HealthURL:           fake.URL + "/healthz",
		NginxURL:            fake.URL + "/nginx/",
		VMURL:               fake.URL,
		HealthTimeout:       time.Second,
		HealthFailThreshold: 2,
		Token:               "obs",
		VKAPIToken:          "vk-token",
		VKGroupID:           "1",
		VKAdminUserID:       "42",
		VKAPIBase:           fake.URL,
		Timezone:            "Europe/Moscow",
		AlertWindow:         5 * time.Minute,
		ErrorRateThreshold:  0.2,
		MinErrors:           3,
		AlertCooldown:       30 * time.Minute,
		DefaultIntervalMin:  180,
		DefaultBudgetUSD:    1.0,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	vk := NewVKClient(cfg.VKAPIToken, cfg.VKGroupID, cfg.VKAPIBase, time.Second)
	svc := NewService(cfg, st, NewMonitorClient(fake.URL, "obs", time.Second), nil, vk, logger)
	now := time.Date(2026, 12, 18, 19, 0, 0, 0, time.UTC)
	settings, _ := st.LoadSettings(cfg)
	settings.ReportsEnabled = false

	// nginx metric is 0: no HTTP probe, first bad tick is below the threshold.
	svc.checkAlerts(context.Background(), now, settings)
	mu.Lock()
	if len(vkMessages) != 0 || nginxProbeCalls != 0 {
		t.Fatalf("nginx metric 0 must not probe or alert: messages=%v probes=%d", vkMessages, nginxProbeCalls)
	}
	mu.Unlock()
	// Second bad tick triggers one alert; note-ai monitor API is still polled.
	svc.checkAlerts(context.Background(), now.Add(time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 1 || !strings.Contains(vkMessages[0], "Nginx недоступен") ||
		!strings.Contains(vkMessages[0], `node_systemd_unit_state{job="node",name="nginx.service",state="active"} = 0`) {
		t.Fatalf("want one nginx outage alert, got %v", vkMessages)
	}
	if nginxProbeCalls != 0 {
		t.Fatalf("nginx metric 0 must not trigger HTTP probe, got %d", nginxProbeCalls)
	}
	if overview == 0 {
		t.Fatal("note-ai monitor API should still be polled while only nginx is down")
	}
	mu.Unlock()
	if v, _ := st.State("nginx_down_since", ""); v == "" {
		t.Fatal("nginx down state not persisted")
	}
	svc.checkAlerts(context.Background(), now.Add(2*time.Minute), settings)
	mu.Lock()
	if len(vkMessages) != 1 {
		t.Fatalf("nginx alert must be deduplicated, got %v", vkMessages)
	}
	mu.Unlock()

	report := svc.buildReport(context.Background(), now.Add(-time.Hour), now.Add(5*time.Minute), now.Add(5*time.Minute))
	if !strings.Contains(report, "Nginx недоступен") || !strings.Contains(report, "уже 4 мин") {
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
	// Once the metric is 1, nginx HTTP is actually probed (still failing here).
	nginxActive = "1"
	mu.Unlock()
	svc.checkAlerts(context.Background(), now.Add(3*time.Minute), settings)
	mu.Lock()
	if nginxProbeCalls == 0 {
		t.Fatal("HTTP probe must run after nginx metric becomes 1")
	}
	if len(vkMessages) != 2 {
		t.Fatalf("already-down nginx must not repeat alert, got %v", vkMessages)
	}
	nginxStatus = http.StatusOK
	mu.Unlock()

	svc.checkAlerts(context.Background(), now.Add(6*time.Minute), settings)
	svc.checkAlerts(context.Background(), now.Add(7*time.Minute), settings)
	mu.Lock()
	defer mu.Unlock()
	if len(vkMessages) != 3 {
		t.Fatalf("want nginx outage + answer + recovery, got %v", vkMessages)
	}
	if !strings.Contains(vkMessages[2], "Nginx снова доступен") || !strings.Contains(vkMessages[2], "5 мин") {
		t.Fatalf("bad nginx recovery message: %q", vkMessages[2])
	}
	if v, _ := st.State("nginx_down_since", ""); v != "" {
		t.Fatalf("nginx down state not cleared: %q", v)
	}
}

func TestNginxHTTPFailureAfterMetricActive(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var (
		mu          sync.Mutex
		nginxProbes int
		vkMessages  []string
	)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query":
			if q := r.URL.Query().Get("query"); q == appUpMetric {
				writeVMValue(w, "1")
			} else if q == nginxActiveMetric {
				writeVMValue(w, "1")
			} else {
				t.Errorf("unexpected metric query %q", q)
			}
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/nginx/":
			mu.Lock()
			nginxProbes++
			mu.Unlock()
			http.Error(w, "bad gateway", http.StatusServiceUnavailable)
		case "/api/v1/monitor/overview":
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
		APIURL:              fake.URL,
		HealthURL:           fake.URL + "/healthz",
		NginxURL:            fake.URL + "/nginx/",
		VMURL:               fake.URL,
		HealthTimeout:       time.Second,
		HealthFailThreshold: 2,
		Token:               "obs",
		VKAPIToken:          "vk-token",
		VKGroupID:           "1",
		VKAdminUserID:       "42",
		VKAPIBase:           fake.URL,
		Timezone:            "Europe/Moscow",
		AlertWindow:         5 * time.Minute,
		ErrorRateThreshold:  0.2,
		MinErrors:           3,
		AlertCooldown:       30 * time.Minute,
		DefaultIntervalMin:  180,
		DefaultBudgetUSD:    1.0,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	vk := NewVKClient(cfg.VKAPIToken, cfg.VKGroupID, cfg.VKAPIBase, time.Second)
	svc := NewService(cfg, st, NewMonitorClient(fake.URL, "obs", time.Second), nil, vk, logger)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	settings, _ := st.LoadSettings(cfg)
	settings.ReportsEnabled = false

	svc.checkAlerts(context.Background(), now, settings)
	mu.Lock()
	if len(vkMessages) != 0 || nginxProbes != 1 {
		t.Fatalf("first HTTP failure below threshold: messages=%v probes=%d", vkMessages, nginxProbes)
	}
	mu.Unlock()
	svc.checkAlerts(context.Background(), now.Add(time.Minute), settings)
	mu.Lock()
	defer mu.Unlock()
	if len(vkMessages) != 1 || !strings.Contains(vkMessages[0], "Nginx недоступен") ||
		!strings.Contains(vkMessages[0], "= 1") || !strings.Contains(vkMessages[0], "health HTTP 503") {
		t.Fatalf("bad nginx HTTP alert: %v", vkMessages)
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

func TestClassifyLLMErrorDoesNotLeakSecrets(t *testing.T) {
	var (
		mu     sync.Mutex
		status = http.StatusUnauthorized
	)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		code := status
		mu.Unlock()
		w.WriteHeader(code)
		_, _ = w.Write([]byte("provider-raw-body-secret sk-secret-key-should-not-leak"))
	}))
	defer fake.Close()

	client := llm.New(fake.URL, "sk-secret-key-should-not-leak", "test-model", time.Second)
	client.MaxAttempts = 1
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusUnauthorized, "отклонил ключ API (HTTP 401)"},
		{http.StatusForbidden, "отклонил ключ API (HTTP 403)"},
		{http.StatusPaymentRequired, "закончились средства или лимит оплаты (HTTP 402)"},
		{http.StatusTooManyRequests, "ограничил запросы или квоту (HTTP 429)"},
		{http.StatusInternalServerError, "временно недоступен (HTTP 500)"},
		{http.StatusServiceUnavailable, "временно недоступен (HTTP 503)"},
	}
	for _, tc := range cases {
		mu.Lock()
		status = tc.status
		mu.Unlock()
		err := client.Stream(context.Background(), []llm.Message{{Role: "user", Content: "hi"}}, func(string) error { return nil })
		if err == nil {
			t.Fatalf("status %d: expected error", tc.status)
		}
		reason := classifyLLMError(err)
		if !strings.Contains(reason, tc.want) {
			t.Fatalf("status %d: reason %q does not contain %q", tc.status, reason, tc.want)
		}
		if strings.Contains(reason, "provider-raw-body-secret") || strings.Contains(reason, "sk-secret-key") {
			t.Fatalf("status %d: reason leaked secret/raw body: %q", tc.status, reason)
		}
	}
}

func TestLLMFailureAlertsOnceAndRecovers(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var (
		mu         sync.Mutex
		llmStatus  = http.StatusUnauthorized
		vkMessages []string
	)
	const secretKey = "sk-observer-secret-key"
	const providerMarker = "provider-raw-body-secret"
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query":
			writeVMValue(w, "1")
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/api/v1/monitor/overview":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"requests":2,"errors":0,"error_rate":0,"retries":0,"cost_usd":0.01,"tokens":{"prompt":10,"completion":5,"total":15},"avg_duration_ms":100,"p95_duration_ms":200}`))
		case "/api/v1/monitor/requests":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case "/chat/completions":
			// Check the secret is only sent in the Authorization header.
			if r.Header.Get("Authorization") != "Bearer "+secretKey {
				t.Errorf("unexpected authorization header")
			}
			mu.Lock()
			code := llmStatus
			mu.Unlock()
			if code != http.StatusOK {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(providerMarker + " " + secretKey))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Короткий ответ LLM\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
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
		APIURL:              fake.URL,
		HealthURL:           fake.URL + "/healthz",
		VMURL:               fake.URL,
		HealthTimeout:       time.Second,
		HealthFailThreshold: 3,
		Token:               "obs",
		VKAPIToken:          "vk-token",
		VKGroupID:           "1",
		VKAdminUserID:       "42",
		VKAPIBase:           fake.URL,
		Timezone:            "Europe/Moscow",
		AlertWindow:         5 * time.Minute,
		ErrorRateThreshold:  0.2,
		MinErrors:           3,
		AlertCooldown:       30 * time.Minute,
		DefaultIntervalMin:  180,
		DefaultBudgetUSD:    1.0,
		LLMTimeout:          time.Second,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	llmClient := llm.New(fake.URL, secretKey, "test-model", time.Second)
	llmClient.MaxAttempts = 1
	agent := &Agent{LLM: llmClient, Monitor: NewMonitorClient(fake.URL, "obs", time.Second), Store: st, Config: cfg, Loc: time.UTC, Log: logger}
	vk := NewVKClient(cfg.VKAPIToken, cfg.VKGroupID, cfg.VKAPIBase, time.Second)
	svc := NewService(cfg, st, NewMonitorClient(fake.URL, "obs", time.Second), agent, vk, logger)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	report := svc.buildReport(context.Background(), now.Add(-time.Hour), now, now)
	if !strings.Contains(report, "⚠️ Сводка сформирована без LLM:") || !strings.Contains(report, "отклонил ключ API (HTTP 401)") {
		t.Fatalf("bad fallback report: %q", report)
	}
	if !strings.Contains(report, "Запросов к моделям: 2") {
		t.Fatalf("fallback report should still include metrics: %q", report)
	}
	if strings.Contains(report, secretKey) || strings.Contains(report, providerMarker) {
		t.Fatalf("fallback report leaked secret/raw body: %q", report)
	}

	mu.Lock()
	if len(vkMessages) != 1 {
		t.Fatalf("want one LLM alert, got %d: %v", len(vkMessages), vkMessages)
	}
	alert := vkMessages[0]
	if !strings.Contains(alert, "⚠️ LLM недоступна:") || !strings.Contains(alert, "HTTP 401") {
		t.Fatalf("bad LLM alert: %q", alert)
	}
	if strings.Contains(alert, secretKey) || strings.Contains(alert, providerMarker) {
		t.Fatalf("LLM alert leaked secret/raw body: %q", alert)
	}
	mu.Unlock()
	if v, _ := st.State(llmDownSinceStateKey, ""); v == "" {
		t.Fatal("llm_down_since not saved")
	}
	if v, _ := st.State(llmLastAlertStateKey, ""); v == "" {
		t.Fatal("llm_last_alert_at not saved")
	}

	// Repeated failures within the cooldown do not spam VK with new alerts.
	svc.buildReport(context.Background(), now.Add(-time.Hour), now.Add(5*time.Minute), now.Add(5*time.Minute))
	mu.Lock()
	if len(vkMessages) != 1 {
		t.Fatalf("LLM alert must be deduplicated/cooldown, got %d: %v", len(vkMessages), vkMessages)
	}
	mu.Unlock()

	// A free-form admin question also reports the concrete reason (no raw body).
	svc.handleMessage(context.Background(), VKMessage{PeerID: 42, FromID: 42, Text: "как дела?"})
	mu.Lock()
	if len(vkMessages) != 2 {
		t.Fatalf("want alert + direct question failure reply, got %d: %v", len(vkMessages), vkMessages)
	}
	direct := vkMessages[1]
	if !strings.Contains(direct, "Не удалось получить ответ агента-наблюдателя:") || !strings.Contains(direct, "HTTP 401") {
		t.Fatalf("bad direct LLM failure reply: %q", direct)
	}
	if strings.Contains(direct, secretKey) || strings.Contains(direct, providerMarker) {
		t.Fatalf("direct reply leaked secret/raw body: %q", direct)
	}
	mu.Unlock()

	// Recovery is reported once after the next successful LLM call.
	mu.Lock()
	llmStatus = http.StatusOK
	mu.Unlock()
	recovered := svc.buildReport(context.Background(), now.Add(-time.Hour), now.Add(10*time.Minute), now.Add(10*time.Minute))
	if !strings.Contains(recovered, "Короткий ответ LLM") || strings.Contains(recovered, "без LLM") {
		t.Fatalf("bad recovered report: %q", recovered)
	}
	mu.Lock()
	if len(vkMessages) != 3 || !strings.Contains(vkMessages[2], "✅ LLM снова доступна") {
		t.Fatalf("want one recovery message, got %d: %v", len(vkMessages), vkMessages)
	}
	mu.Unlock()
	if v, _ := st.State(llmDownSinceStateKey, ""); v != "" {
		t.Fatalf("llm_down_since not cleared: %q", v)
	}
	if v, _ := st.State(llmLastAlertStateKey, ""); v != "" {
		t.Fatalf("llm_last_alert_at not cleared: %q", v)
	}

	svc.buildReport(context.Background(), now.Add(-time.Hour), now.Add(20*time.Minute), now.Add(20*time.Minute))
	mu.Lock()
	if len(vkMessages) != 3 {
		t.Fatalf("recovery must be sent once, got %d: %v", len(vkMessages), vkMessages)
	}
	mu.Unlock()
}
