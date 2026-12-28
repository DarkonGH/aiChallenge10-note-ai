package observer

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

const (
	minScheduleMinutes = 1
	maxScheduleMinutes = 7 * 24 * 60
)

type scheduleUpdate struct {
	IntervalMinutes     *int
	ReportsEnabled      *bool
	AdaptiveEnabled     *bool
	IdleIntervalMinutes *int
	BusyIntervalMinutes *int
	Source              string
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

// applyScheduleUpdate changes observer settings in one place so regex
// commands and the LLM agent tool behave identically and are logged.
func applyScheduleUpdate(ctx context.Context, store *Store, cfg Config, monitor *MonitorClient, loc *time.Location, log *slog.Logger, now time.Time, upd scheduleUpdate) (Settings, error) {
	if upd.IntervalMinutes != nil && (*upd.IntervalMinutes < minScheduleMinutes || *upd.IntervalMinutes > maxScheduleMinutes) {
		return Settings{}, fmt.Errorf("интервал должен быть от 1 минуты до 7 дней")
	}
	if upd.IdleIntervalMinutes != nil && (*upd.IdleIntervalMinutes < minScheduleMinutes || *upd.IdleIntervalMinutes > maxScheduleMinutes) {
		return Settings{}, fmt.Errorf("интервал без нагрузки должен быть от 1 минуты до 7 дней")
	}
	if upd.BusyIntervalMinutes != nil && (*upd.BusyIntervalMinutes < minScheduleMinutes || *upd.BusyIntervalMinutes > maxScheduleMinutes) {
		return Settings{}, fmt.Errorf("интервал при нагрузке должен быть от 1 минуты до 7 дней")
	}
	settings, err := store.LoadSettings(cfg)
	if err != nil {
		return settings, err
	}
	old := settings
	recomputeNext := false

	if upd.IdleIntervalMinutes != nil {
		settings.IdleIntervalMinutes = *upd.IdleIntervalMinutes
	}
	if upd.BusyIntervalMinutes != nil {
		settings.BusyIntervalMinutes = *upd.BusyIntervalMinutes
	}
	if upd.AdaptiveEnabled != nil {
		settings.AdaptiveEnabled = *upd.AdaptiveEnabled
		if settings.AdaptiveEnabled {
			if settings.IdleIntervalMinutes <= 0 {
				settings.IdleIntervalMinutes = 360
			}
			if settings.BusyIntervalMinutes <= 0 {
				settings.BusyIntervalMinutes = 120
			}
			recomputeNext = true
		}
	}
	if upd.IntervalMinutes != nil {
		settings.IntervalMinutes = *upd.IntervalMinutes
		if upd.AdaptiveEnabled == nil {
			settings.AdaptiveEnabled = false
		}
		recomputeNext = true
	}
	if settings.AdaptiveEnabled {
		if settings.IdleIntervalMinutes < minScheduleMinutes || settings.IdleIntervalMinutes > maxScheduleMinutes ||
			settings.BusyIntervalMinutes < minScheduleMinutes || settings.BusyIntervalMinutes > maxScheduleMinutes {
			return Settings{}, fmt.Errorf("интервал должен быть от 1 минуты до 7 дней")
		}
		if recomputeNext {
			effective := settings.IdleIntervalMinutes
			if monitor != nil {
				if overview, err := monitor.Overview(ctx, now.Add(-cfg.AlertWindow), now); err == nil && overview.Requests > 0 {
					effective = settings.BusyIntervalMinutes
				}
			}
			settings.IntervalMinutes = effective
		}
	}
	if settings.IntervalMinutes < minScheduleMinutes || settings.IntervalMinutes > maxScheduleMinutes {
		return Settings{}, fmt.Errorf("интервал должен быть от 1 минуты до 7 дней")
	}
	if upd.ReportsEnabled != nil {
		wasEnabled := settings.ReportsEnabled
		settings.ReportsEnabled = *upd.ReportsEnabled
		if !wasEnabled && settings.ReportsEnabled && (settings.NextReportAt.IsZero() || settings.NextReportAt.Before(now)) {
			recomputeNext = true
		}
	}
	if recomputeNext {
		settings.NextReportAt = now.Add(time.Duration(settings.IntervalMinutes) * time.Minute)
	}
	if err := store.SaveSettings(settings); err != nil {
		return settings, err
	}
	if log != nil {
		log.Info("observer schedule updated",
			"source", upd.Source,
			"old_interval_minutes", old.IntervalMinutes,
			"new_interval_minutes", settings.IntervalMinutes,
			"old_reports_enabled", old.ReportsEnabled,
			"new_reports_enabled", settings.ReportsEnabled,
			"old_adaptive_enabled", old.AdaptiveEnabled,
			"new_adaptive_enabled", settings.AdaptiveEnabled,
			"old_idle_interval_minutes", old.IdleIntervalMinutes,
			"new_idle_interval_minutes", settings.IdleIntervalMinutes,
			"old_busy_interval_minutes", old.BusyIntervalMinutes,
			"new_busy_interval_minutes", settings.BusyIntervalMinutes,
			"next_report_at", settings.NextReportAt.UTC().Format(time.RFC3339),
		)
	}
	return settings, nil
}

func scheduleSnapshot(st Settings, loc *time.Location) map[string]any {
	tz := "UTC"
	if loc != nil {
		tz = loc.String()
	}
	next := ""
	if !st.NextReportAt.IsZero() {
		next = st.NextReportAt.UTC().Format(time.RFC3339)
	}
	last := ""
	if !st.LastReportAt.IsZero() {
		last = st.LastReportAt.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"interval_minutes":      st.IntervalMinutes,
		"reports_enabled":       st.ReportsEnabled,
		"adaptive_enabled":      st.AdaptiveEnabled,
		"idle_interval_minutes": st.IdleIntervalMinutes,
		"busy_interval_minutes": st.BusyIntervalMinutes,
		"next_report_at":        next,
		"last_report_at":        last,
		"budget_daily_usd":      st.BudgetDailyUSD,
		"timezone":              tz,
	}
}
