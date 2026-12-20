package observer

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store keeps observer settings and state in a small SQLite database.
type Store struct {
	db *sql.DB
}

const observerSchema = `
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS state (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// OpenStore opens the observer SQLite database and creates its schema.
func OpenStore(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create observer db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open observer db: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(context.Background(), "PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("observer pragmas: %w", err)
	}
	if _, err := db.ExecContext(context.Background(), observerSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("observer schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) get(table, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(context.Background(), `SELECT value FROM `+table+` WHERE key = ?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (s *Store) set(table, key, value string) error {
	_, err := s.db.ExecContext(context.Background(),
		`INSERT INTO `+table+` (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Setting returns a settings value or fallback when absent.
func (s *Store) Setting(key, fallback string) (string, error) {
	v, ok, err := s.get("settings", key)
	if err != nil || !ok {
		return fallback, err
	}
	return v, nil
}

// SetSetting writes a settings value.
func (s *Store) SetSetting(key, value string) error { return s.set("settings", key, value) }

// State returns a runtime state value or fallback when absent.
func (s *Store) State(key, fallback string) (string, error) {
	v, ok, err := s.get("state", key)
	if err != nil || !ok {
		return fallback, err
	}
	return v, nil
}

// SetState writes a runtime state value.
func (s *Store) SetState(key, value string) error { return s.set("state", key, value) }

// Settings is the resolved observer configuration stored in the database.
type Settings struct {
	IntervalMinutes     int
	ReportsEnabled      bool
	BudgetDailyUSD      float64
	NextReportAt        time.Time
	LastReportAt        time.Time
	AdaptiveEnabled     bool
	IdleIntervalMinutes int
	BusyIntervalMinutes int
}

// LoadSettings reads settings applying config defaults for missing keys.
func (s *Store) LoadSettings(cfg Config) (Settings, error) {
	out := Settings{
		IntervalMinutes: cfg.DefaultIntervalMin,
		ReportsEnabled:  true,
		BudgetDailyUSD:  cfg.DefaultBudgetUSD,
	}
	if raw, err := s.Setting("interval_minutes", strconv.Itoa(out.IntervalMinutes)); err != nil {
		return out, err
	} else if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		out.IntervalMinutes = n
	}
	if raw, err := s.Setting("reports_enabled", "true"); err != nil {
		return out, err
	} else {
		out.ReportsEnabled = !strings.EqualFold(raw, "false") && raw != "0"
	}
	if raw, err := s.Setting("budget_daily_usd", strconv.FormatFloat(out.BudgetDailyUSD, 'f', -1, 64)); err != nil {
		return out, err
	} else if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 {
		out.BudgetDailyUSD = v
	}
	if raw, err := s.Setting("next_report_at", "0"); err != nil {
		return out, err
	} else if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 {
		out.NextReportAt = time.UnixMilli(ms).UTC()
	}
	if raw, err := s.Setting("last_report_at", "0"); err != nil {
		return out, err
	} else if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 {
		out.LastReportAt = time.UnixMilli(ms).UTC()
	}
	if raw, err := s.Setting("adaptive_enabled", "false"); err != nil {
		return out, err
	} else {
		out.AdaptiveEnabled = strings.EqualFold(raw, "true") || raw == "1"
	}
	if raw, err := s.Setting("idle_interval_minutes", "0"); err != nil {
		return out, err
	} else if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		out.IdleIntervalMinutes = n
	}
	if raw, err := s.Setting("busy_interval_minutes", "0"); err != nil {
		return out, err
	} else if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		out.BusyIntervalMinutes = n
	}
	return out, nil
}

// SaveSettings persists all observer settings.
func (s *Store) SaveSettings(st Settings) error {
	if err := s.SetSetting("interval_minutes", strconv.Itoa(st.IntervalMinutes)); err != nil {
		return err
	}
	if err := s.SetSetting("reports_enabled", strconv.FormatBool(st.ReportsEnabled)); err != nil {
		return err
	}
	if err := s.SetSetting("budget_daily_usd", strconv.FormatFloat(st.BudgetDailyUSD, 'f', -1, 64)); err != nil {
		return err
	}
	if err := s.SetSetting("next_report_at", strconv.FormatInt(st.NextReportAt.UTC().UnixMilli(), 10)); err != nil {
		return err
	}
	if err := s.SetSetting("last_report_at", strconv.FormatInt(st.LastReportAt.UTC().UnixMilli(), 10)); err != nil {
		return err
	}
	if err := s.SetSetting("adaptive_enabled", strconv.FormatBool(st.AdaptiveEnabled)); err != nil {
		return err
	}
	if err := s.SetSetting("idle_interval_minutes", strconv.Itoa(st.IdleIntervalMinutes)); err != nil {
		return err
	}
	return s.SetSetting("busy_interval_minutes", strconv.Itoa(st.BusyIntervalMinutes))
}
