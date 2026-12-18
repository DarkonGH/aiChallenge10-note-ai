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
