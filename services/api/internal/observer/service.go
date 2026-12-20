package observer

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"noteai/internal/llm"
	"noteai/internal/monitor"
)

var (
	reDisableReports = regexp.MustCompile(`(?i)(?:отключ|выключ)[а-яa-z]*\s+(?:отчет|отчёт|сводк|рассылк)`)
	reEnableReports  = regexp.MustCompile(`(?i)(?:включ|возобнов)[а-яa-z]*\s+(?:отчет|отчёт|сводк|рассылк)`)
	reSendNow        = regexp.MustCompile(`(?i)(?:пришли|отправь|скинь|дай|покажи)\s+(?:мне\s+)?(?:отчет|отчёт|сводк|статус)`)
	reEveryHours     = regexp.MustCompile(`(?i)(?:раз\s+в|каждые|каждый)\s+(\d+)\s*(?:час(?:а|ов)?|ч)`)
	reEveryHour      = regexp.MustCompile(`(?i)(?:раз\s+в|каждый)\s+час`)
	reEveryMinutes   = regexp.MustCompile(`(?i)(?:раз\s+в|каждые|каждый)\s+(\d+)\s*мин(?:уту|уты|ут)?`)
	reHalfHour       = regexp.MustCompile(`(?i)раз\s+в\s+полчаса`)
	reBudget         = regexp.MustCompile(`(?i)бюджет\D{0,16}(\d+(?:[.,]\d+)?)`)
	reShowSettings   = regexp.MustCompile(`(?i)(?:покажи\s+)?(?:расписан|настройк|какой\s+бюджет|когда\s+.*отчет|когда\s+.*отчёт)`)
	reAdaptiveClause = regexp.MustCompile(`(?i)(?:если|когда)[^.;]*?(?:раз\s+в\s+полчаса|раз\s+в\s*(\d+)\s*(час(?:а|ов)?|ч|мин(?:уту|уты|ут)?))`)
)

// parseAdaptiveSchedule extracts intervals from phrases like
// «если данных нет присылай раз в 6ч а если есть нагрузка то раз в 2ч».
func parseAdaptiveSchedule(norm string) (idle, busy int, ok bool) {
	for _, m := range reAdaptiveClause.FindAllStringSubmatch(norm, -1) {
		clause := m[0]
		minutes := 0
		if strings.Contains(clause, "полчаса") {
			minutes = 30
		} else if m[1] != "" {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				continue
			}
			minutes = n
			unit := m[2]
			if strings.HasPrefix(unit, "ч") || strings.HasPrefix(unit, "час") {
				minutes *= 60
			}
		}
		if minutes < 1 || minutes > 7*24*60 {
			continue
		}
		if strings.Contains(clause, "нет") || strings.Contains(clause, "пусто") || strings.Contains(clause, "тихо") || strings.Contains(clause, "без нагрузки") {
			idle = minutes
		} else if strings.Contains(clause, "нагруз") || strings.Contains(clause, "есть") || strings.Contains(clause, "актив") {
			busy = minutes
		}
	}
	return idle, busy, idle > 0 || busy > 0
}

// Service runs the VK channel, scheduler and alert checks.
type Service struct {
	cfg     Config
	store   *Store
	monitor *MonitorClient
	agent   *Agent
	vk      *VKClient
	loc     *time.Location
	adminID int64
	log     *slog.Logger
}

// NewService builds the observer service.
func NewService(cfg Config, store *Store, monitorClient *MonitorClient, agent *Agent, vk *VKClient, log *slog.Logger) *Service {
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	adminID, _ := strconv.ParseInt(strings.TrimSpace(cfg.VKAdminUserID), 10, 64)
	return &Service{
		cfg:     cfg,
		store:   store,
		monitor: monitorClient,
		agent:   agent,
		vk:      vk,
		loc:     loc,
		adminID: adminID,
		log:     log,
	}
}

// Run starts the VK poller and scheduler until the context is cancelled.
func (s *Service) Run(ctx context.Context) error {
	settings, err := s.store.LoadSettings(s.cfg)
	if err != nil {
		return err
	}
	if settings.NextReportAt.IsZero() {
		settings.NextReportAt = time.Now().UTC().Add(time.Duration(settings.IntervalMinutes) * time.Minute)
		if err := s.store.SaveSettings(settings); err != nil {
			return err
		}
	}
	s.log.Info("observer starting", "vk_configured", s.vk != nil, "interval_minutes", settings.IntervalMinutes,
		"reports_enabled", settings.ReportsEnabled, "budget_daily_usd", settings.BudgetDailyUSD,
		"check_interval", s.cfg.CheckInterval.String(), "db", s.cfg.DBPath)

	messages := make(chan VKMessage, 16)
	if s.vk != nil && s.adminID == 0 {
		s.log.Warn("VK_ADMIN_USER_ID is empty; VK disabled to avoid accepting commands from anyone")
		s.vk = nil
	}
	if s.vk != nil {
		go s.pollVK(ctx, messages)
	} else {
		s.log.Warn("VK is not configured; observer messages will be logged only")
	}

	s.tick(ctx, time.Now().UTC())
	ticker := time.NewTicker(s.cfg.CheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg := <-messages:
			s.handleMessage(ctx, msg)
		case now := <-ticker.C:
			s.tick(ctx, now.UTC())
		}
	}
}

func (s *Service) tick(ctx context.Context, now time.Time) {
	settings, err := s.store.LoadSettings(s.cfg)
	if err != nil {
		s.log.Error("load observer settings", "err", err)
		return
	}
	if s.adjustAdaptive(ctx, &settings, now) {
		if err := s.store.SaveSettings(settings); err != nil {
			s.log.Error("save adaptive observer settings", "err", err)
		}
	}
	if settings.ReportsEnabled && !settings.NextReportAt.IsZero() && !now.Before(settings.NextReportAt) {
		interval := time.Duration(settings.IntervalMinutes) * time.Minute
		from := now.Add(-interval)
		text := s.buildReport(ctx, from, now, now)
		s.sendText(ctx, s.adminID, text)
		settings.LastReportAt = now
		if settings.AdaptiveEnabled {
			next := settings.IntervalMinutes
			if s.monitor != nil {
				if overview, err := s.monitor.Overview(ctx, from, now); err == nil {
					if overview.Requests > 0 && settings.BusyIntervalMinutes > 0 {
						next = settings.BusyIntervalMinutes
					} else if overview.Requests == 0 && settings.IdleIntervalMinutes > 0 {
						next = settings.IdleIntervalMinutes
					}
				}
			}
			settings.IntervalMinutes = next
		}
		settings.NextReportAt = now.Add(time.Duration(settings.IntervalMinutes) * time.Minute)
		if err := s.store.SaveSettings(settings); err != nil {
			s.log.Error("save observer settings after report", "err", err)
		}
	}
	s.checkAlerts(ctx, now, settings)
}

// adjustAdaptive shortens an idle schedule when user traffic appears. The
// return value reports whether settings changed and need to be saved.
func (s *Service) adjustAdaptive(ctx context.Context, settings *Settings, now time.Time) bool {
	if !settings.ReportsEnabled || !settings.AdaptiveEnabled || s.monitor == nil {
		return false
	}
	if settings.BusyIntervalMinutes <= 0 || settings.IdleIntervalMinutes <= 0 {
		return false
	}
	overview, err := s.monitor.Overview(ctx, now.Add(-s.cfg.AlertWindow), now)
	if err != nil || overview.Requests <= 0 {
		return false
	}
	desired := settings.BusyIntervalMinutes
	target := now.Add(time.Duration(desired) * time.Minute)
	changed := false
	if settings.IntervalMinutes != desired {
		settings.IntervalMinutes = desired
		changed = true
	}
	if settings.NextReportAt.IsZero() || settings.NextReportAt.After(target) {
		settings.NextReportAt = target
		changed = true
	}
	return changed
}

func (s *Service) checkAlerts(ctx context.Context, now time.Time, settings Settings) {
	s.checkNginxHealth(ctx, now)
	if !s.checkAppHealth(ctx, now) {
		return
	}
	overview, err := s.monitor.Overview(ctx, now.Add(-s.cfg.AlertWindow), now)
	if err != nil {
		s.log.Warn("observer alert overview failed", "err", err)
		return
	}
	if overview.Errors >= s.cfg.MinErrors && overview.ErrorRate >= s.cfg.ErrorRateThreshold {
		lastRaw, _ := s.store.State("last_error_alert_at", "0")
		lastMS, _ := strconv.ParseInt(lastRaw, 10, 64)
		last := time.UnixMilli(lastMS).UTC()
		if lastMS == 0 || now.Sub(last) >= s.cfg.AlertCooldown {
			text := fmt.Sprintf("⚠️ Всплеск ошибок в Note AI\nЗа последние %d мин: %d ошибок из %d запросов (%.1f%%), ретраев: %d.\nПорог: %.0f%% при минимум %d ошибках.",
				int(s.cfg.AlertWindow.Minutes()), overview.Errors, overview.Requests, overview.ErrorRate*100, overview.Retries,
				s.cfg.ErrorRateThreshold*100, s.cfg.MinErrors)
			s.sendText(ctx, s.adminID, text)
			if err := s.store.SetState("last_error_alert_at", strconv.FormatInt(now.UTC().UnixMilli(), 10)); err != nil {
				s.log.Warn("save error alert state", "err", err)
			}
		}
	}
	if settings.BudgetDailyUSD > 0 {
		nowLoc := now.In(s.loc)
		dayStart := time.Date(nowLoc.Year(), nowLoc.Month(), nowLoc.Day(), 0, 0, 0, 0, s.loc)
		dayOverview, err := s.monitor.Overview(ctx, dayStart.UTC(), now)
		if err != nil {
			s.log.Warn("observer budget overview failed", "err", err)
			return
		}
		if dayOverview.CostUSD >= settings.BudgetDailyUSD {
			dayKey := nowLoc.Format("2006-01-02")
			prev, _ := s.store.State("budget_alert_date", "")
			if prev != dayKey {
				text := fmt.Sprintf("⚠️ Превышен дневной бюджет Note AI\nРасход за сегодня: $%.4f при лимите $%.2f.\nЗапросов: %d, ошибок: %d.",
					dayOverview.CostUSD, settings.BudgetDailyUSD, dayOverview.Requests, dayOverview.Errors)
				s.sendText(ctx, s.adminID, text)
				if err := s.store.SetState("budget_alert_date", dayKey); err != nil {
					s.log.Warn("save budget alert state", "err", err)
				}
			}
		}
	}
}

func (s *Service) handleMessage(ctx context.Context, msg VKMessage) {
	if s.adminID == 0 || msg.FromID != s.adminID {
		s.log.Info("observer ignores non-admin message", "from_id", msg.FromID)
		return
	}
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return
	}
	now := time.Now().UTC()
	reply, handled, sendNow := s.applyCommand(ctx, text, now)
	if handled {
		if sendNow {
			from := now.Add(-3 * time.Hour)
			answer := s.buildReport(ctx, from, now, now)
			s.sendText(ctx, msg.PeerID, answer)
			return
		}
		s.sendText(ctx, msg.PeerID, reply)
		return
	}
	summary, healthy := s.statusSummary(ctx, now)
	if !healthy {
		s.sendText(ctx, msg.PeerID, summary)
		return
	}
	settingsNote := ""
	if settings, err := s.store.LoadSettings(s.cfg); err == nil {
		state := "выключены"
		if settings.ReportsEnabled {
			state = "включены"
		}
		next := "не запланирован"
		if !settings.NextReportAt.IsZero() {
			next = formatLocal(settings.NextReportAt.UTC(), s.loc)
		}
		adaptive := "выключено"
		if settings.AdaptiveEnabled {
			adaptive = fmt.Sprintf("включено: без нагрузки %s, при нагрузке %s", intervalLabel(settings.IdleIntervalMinutes), intervalLabel(settings.BusyIntervalMinutes))
		}
		settingsNote = fmt.Sprintf("Текущие настройки наблюдателя: отчёты %s, интервал %s, адаптивное расписание %s, следующий отчёт %s, дневной бюджет $%.2f. Собственные запросы наблюдателя к LLM не записываются в model_calls note-ai, поэтому нулевые requests в get_overview не означают, что отчётов не было.",
			state, intervalLabel(settings.IntervalMinutes), adaptive, next, settings.BudgetDailyUSD)
	}
	answer, err := s.agent.Run(ctx, fmt.Sprintf(`Вопрос администратора о состоянии сервиса Note AI: %s

%s

Ответь с помощью инструментов мониторинга. Если в вопросе не указан период, используй последние 3 часа (с %s по %s).`,
		text, settingsNote, now.Add(-3*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339)))
	if err != nil || strings.TrimSpace(answer) == "" {
		s.log.Warn("observer agent answer failed", "err", err)
		s.sendText(ctx, msg.PeerID, "Не удалось получить ответ агента-наблюдателя. Попробуйте позже.")
		return
	}
	s.sendText(ctx, msg.PeerID, answer)
}

func (s *Service) applyCommand(ctx context.Context, text string, now time.Time) (reply string, handled bool, sendNow bool) {
	norm := strings.ToLower(strings.ReplaceAll(text, "ё", "е"))
	if reDisableReports.MatchString(norm) {
		settings, err := s.store.LoadSettings(s.cfg)
		if err != nil {
			return "Не удалось прочитать настройки.", true, false
		}
		settings.ReportsEnabled = false
		if err := s.store.SaveSettings(settings); err != nil {
			s.log.Error("save observer settings", "err", err)
			return "Не удалось сохранить настройки.", true, false
		}
		return "Отчёты по расписанию отключены. Включить снова: «включи отчёты».", true, false
	}
	if reEnableReports.MatchString(norm) {
		settings, err := s.store.LoadSettings(s.cfg)
		if err != nil {
			return "Не удалось прочитать настройки.", true, false
		}
		settings.ReportsEnabled = true
		if settings.NextReportAt.IsZero() || settings.NextReportAt.Before(now) {
			settings.NextReportAt = now.Add(time.Duration(settings.IntervalMinutes) * time.Minute)
		}
		if err := s.store.SaveSettings(settings); err != nil {
			s.log.Error("save observer settings", "err", err)
			return "Не удалось сохранить настройки.", true, false
		}
		return fmt.Sprintf("Отчёты включены (%s). Следующий отчёт — %s.", intervalLabel(settings.IntervalMinutes), formatLocal(settings.NextReportAt, s.loc)), true, false
	}
	if reSendNow.MatchString(norm) {
		return "", true, true
	}
	if idle, busy, ok := parseAdaptiveSchedule(norm); ok {
		settings, err := s.store.LoadSettings(s.cfg)
		if err != nil {
			return "Не удалось прочитать настройки.", true, false
		}
		if settings.IdleIntervalMinutes <= 0 {
			settings.IdleIntervalMinutes = 360
		}
		if settings.BusyIntervalMinutes <= 0 {
			settings.BusyIntervalMinutes = 120
		}
		if idle > 0 {
			settings.IdleIntervalMinutes = idle
		}
		if busy > 0 {
			settings.BusyIntervalMinutes = busy
		}
		if settings.IdleIntervalMinutes < 1 || settings.BusyIntervalMinutes < 1 ||
			settings.IdleIntervalMinutes > 7*24*60 || settings.BusyIntervalMinutes > 7*24*60 {
			return "Интервал должен быть от 1 минуты до 7 дней.", true, false
		}
		settings.AdaptiveEnabled = true
		settings.ReportsEnabled = true
		effective := settings.IdleIntervalMinutes
		if s.monitor != nil {
			if overview, err := s.monitor.Overview(ctx, now.Add(-s.cfg.AlertWindow), now); err == nil && overview.Requests > 0 {
				effective = settings.BusyIntervalMinutes
			}
		}
		settings.IntervalMinutes = effective
		settings.NextReportAt = now.Add(time.Duration(effective) * time.Minute)
		if err := s.store.SaveSettings(settings); err != nil {
			s.log.Error("save adaptive observer settings", "err", err)
			return "Не удалось сохранить настройки.", true, false
		}
		return fmt.Sprintf("Хорошо, адаптивное расписание включено: без нагрузки — %s, при нагрузке — %s. Сейчас выбран интервал %s, следующий отчёт — %s.",
			intervalLabel(settings.IdleIntervalMinutes), intervalLabel(settings.BusyIntervalMinutes), intervalLabel(effective), formatLocal(settings.NextReportAt, s.loc)), true, false
	}
	var intervalMinutes int
	switch {
	case reHalfHour.MatchString(norm):
		intervalMinutes = 30
	case reEveryHours.MatchString(norm):
		if m := reEveryHours.FindStringSubmatch(norm); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				intervalMinutes = n * 60
			}
		}
	case reEveryHour.MatchString(norm):
		intervalMinutes = 60
	case reEveryMinutes.MatchString(norm):
		if m := reEveryMinutes.FindStringSubmatch(norm); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				intervalMinutes = n
			}
		}
	}
	if intervalMinutes > 0 {
		if intervalMinutes < 1 || intervalMinutes > 7*24*60 {
			return "Интервал должен быть от 1 минуты до 7 дней.", true, false
		}
		settings, err := s.store.LoadSettings(s.cfg)
		if err != nil {
			return "Не удалось прочитать настройки.", true, false
		}
		settings.IntervalMinutes = intervalMinutes
		settings.AdaptiveEnabled = false
		settings.ReportsEnabled = true
		settings.NextReportAt = now.Add(time.Duration(intervalMinutes) * time.Minute)
		if err := s.store.SaveSettings(settings); err != nil {
			s.log.Error("save observer settings", "err", err)
			return "Не удалось сохранить настройки.", true, false
		}
		return fmt.Sprintf("Хорошо, буду присылать сводку %s. Следующий отчёт — %s.", intervalLabel(intervalMinutes), formatLocal(settings.NextReportAt, s.loc)), true, false
	}
	if m := reBudget.FindStringSubmatch(norm); len(m) == 2 {
		raw := strings.ReplaceAll(m[1], ",", ".")
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || v <= 0 || v > 1_000_000 {
			return "Не понял сумму бюджета. Например: «бюджет 2 доллара в день».", true, false
		}
		settings, err := s.store.LoadSettings(s.cfg)
		if err != nil {
			return "Не удалось прочитать настройки.", true, false
		}
		settings.BudgetDailyUSD = v
		if err := s.store.SaveSettings(settings); err != nil {
			s.log.Error("save observer settings", "err", err)
			return "Не удалось сохранить настройки.", true, false
		}
		return fmt.Sprintf("Дневной бюджет установлен: $%.2f. При превышении пришлю предупреждение.", v), true, false
	}
	if reShowSettings.MatchString(norm) {
		settings, err := s.store.LoadSettings(s.cfg)
		if err != nil {
			return "Не удалось прочитать настройки.", true, false
		}
		status := "включены"
		if !settings.ReportsEnabled {
			status = "отключены"
		}
		next := "—"
		if settings.ReportsEnabled && !settings.NextReportAt.IsZero() {
			next = formatLocal(settings.NextReportAt, s.loc)
		}
		adaptive := "выключено"
		if settings.AdaptiveEnabled {
			adaptive = fmt.Sprintf("включено: без нагрузки %s, при нагрузке %s", intervalLabel(settings.IdleIntervalMinutes), intervalLabel(settings.BusyIntervalMinutes))
		}
		return fmt.Sprintf("Настройки наблюдателя:\nОтчёты: %s, %s.\nАдаптивное расписание: %s.\nСледующий отчёт: %s.\nДневной бюджет: $%.2f.\nАлерты: ошибок не меньше %d при доле %.0f%% за %d мин, пауза %d мин.",
			status, intervalLabel(settings.IntervalMinutes), adaptive, next, settings.BudgetDailyUSD,
			s.cfg.MinErrors, s.cfg.ErrorRateThreshold*100, int(s.cfg.AlertWindow.Minutes()), int(s.cfg.AlertCooldown.Minutes())), true, false
	}
	return "", false, false
}

func intervalLabel(minutes int) string {
	if minutes%60 == 0 {
		return fmt.Sprintf("раз в %d ч", minutes/60)
	}
	return fmt.Sprintf("раз в %d мин", minutes)
}

func fmtCost(v float64) string {
	if v < 0.01 {
		return fmt.Sprintf("$%.6f", v)
	}
	return fmt.Sprintf("$%.4f", v)
}

func formatLocal(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format("02.01.2006 15:04 MST")
}

func (s *Service) buildReport(ctx context.Context, from, to, now time.Time) string {
	header := fmt.Sprintf("📊 Сводка Note AI за %s — %s", from.In(s.loc).Format("02.01 15:04"), to.In(s.loc).Format("02.01 15:04 MST"))
	if summary, healthy := s.statusSummary(ctx, now); !healthy {
		return header + "\n" + summary
	}
	prompt := fmt.Sprintf(`Сформируй сводку состояния сервиса Note AI за период с %s по %s (RFC3339).
Обязательно используй инструменты API мониторинга с этим периодом.
В сводке укажи: расход на модели и токены, долю ошибок и количество ошибок/ретраев, самые дорогие запросы, самые медленные запросы, какие инструменты вызывались и сколько раз. Если данных нет — так и скажи. Будь кратким, но конкретным.`,
		from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	if s.agent != nil && s.agent.LLM != nil {
		answer, err := s.agent.Run(ctx, prompt)
		if err == nil && strings.TrimSpace(answer) != "" {
			return header + "\n" + strings.TrimSpace(answer)
		}
		if err != nil {
			s.log.Warn("observer report agent failed, using fallback", "err", err)
		}
	}
	return header + "\n" + s.fallbackSummary(ctx, from, to)
}

func (s *Service) checkAppHealth(ctx context.Context, now time.Time) bool {
	downSinceRaw, _ := s.store.State("service_down_since", "")
	if err := s.probeHealth(ctx); err != nil {
		if downSinceRaw == "" {
			if setErr := s.store.SetState("service_down_since", strconv.FormatInt(now.UTC().UnixMilli(), 10)); setErr != nil {
				s.log.Warn("save service down state", "err", setErr)
			}
			s.log.Warn("service health check failed; sending outage alert", "err", err)
			s.sendText(ctx, s.adminID, s.outageSummary(now, err))
		}
		return false
	}
	if downSinceRaw != "" {
		sinceMS, _ := strconv.ParseInt(downSinceRaw, 10, 64)
		since := time.UnixMilli(sinceMS).UTC()
		duration := now.Sub(since)
		if duration < 0 {
			duration = 0
		}
		text := fmt.Sprintf("✅ Note AI снова доступен\nHealth-check %s снова отвечает 200. Недоступность длилась %s (с %s).",
			s.healthURL(), formatDurationShort(duration), formatLocal(since, s.loc))
		s.sendText(ctx, s.adminID, text)
		if err := s.store.SetState("service_down_since", ""); err != nil {
			s.log.Warn("clear service down state", "err", err)
		}
		s.log.Info("service health restored", "down_since", since.Format(time.RFC3339))
	}
	return true
}

func (s *Service) nginxEnabled() bool {
	return strings.TrimSpace(s.cfg.NginxURL) != ""
}

func (s *Service) nginxURL() string {
	return strings.TrimSpace(s.cfg.NginxURL)
}

func (s *Service) checkNginxHealth(ctx context.Context, now time.Time) bool {
	if !s.nginxEnabled() {
		return true
	}
	downSinceRaw, _ := s.store.State("nginx_down_since", "")
	if err := s.probeNginx(ctx); err != nil {
		if downSinceRaw == "" {
			if setErr := s.store.SetState("nginx_down_since", strconv.FormatInt(now.UTC().UnixMilli(), 10)); setErr != nil {
				s.log.Warn("save nginx down state", "err", setErr)
			}
			s.log.Warn("nginx health check failed; sending outage alert", "err", err)
			s.sendText(ctx, s.adminID, s.nginxOutageText(now, err))
		}
		return false
	}
	if downSinceRaw != "" {
		sinceMS, _ := strconv.ParseInt(downSinceRaw, 10, 64)
		since := time.UnixMilli(sinceMS).UTC()
		duration := now.Sub(since)
		if duration < 0 {
			duration = 0
		}
		text := fmt.Sprintf("✅ Nginx снова доступен\nПроверка %s снова отвечает 200. Недоступность длилась %s (с %s).",
			s.nginxURL(), formatDurationShort(duration), formatLocal(since, s.loc))
		s.sendText(ctx, s.adminID, text)
		if err := s.store.SetState("nginx_down_since", ""); err != nil {
			s.log.Warn("clear nginx down state", "err", err)
		}
		s.log.Info("nginx health restored", "down_since", since.Format(time.RFC3339))
	}
	return true
}

// statusSummary probes both public components independently. It is used for
// reports and admin questions: when note-ai or nginx is down the observer must
// return a short deterministic diagnosis instead of calling the LLM and tools,
// which depend on the unavailable service.
func (s *Service) statusSummary(ctx context.Context, now time.Time) (string, bool) {
	sections := make([]string, 0, 2)
	if err := s.probeHealth(ctx); err != nil {
		sections = append(sections, s.outageSummary(now, err))
	}
	if err := s.probeNginx(ctx); err != nil {
		sections = append(sections, s.nginxOutageText(now, err))
	}
	if len(sections) == 0 {
		return "", true
	}
	return strings.Join(sections, "\n\n"), false
}

func (s *Service) nginxOutageText(now time.Time, healthErr error) string {
	lines := []string{
		fmt.Sprintf("⚠️ Nginx недоступен или не отвечает: проверка %s не прошла — %v", s.nginxURL(), healthErr),
	}
	if raw, _ := s.store.State("nginx_down_since", ""); raw != "" {
		if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
			since := time.UnixMilli(ms).UTC()
			duration := now.Sub(since)
			if duration < 0 {
				duration = 0
			}
			lines = append(lines, fmt.Sprintf("Недоступен с %s (уже %s).", formatLocal(since, s.loc), formatDurationShort(duration)))
		}
	}
	lines = append(lines,
		"Note AI API при этом может быть доступен, но сайт и /api через nginx сейчас не работают.",
		"Проверьте на VPS: systemctl status nginx; nginx -t; journalctl -u nginx -n 50 --no-pager; ss -ltnp | grep -E ':80|:443'",
	)
	return strings.Join(lines, "\n")
}

func (s *Service) healthURL() string {
	if u := strings.TrimSpace(s.cfg.HealthURL); u != "" {
		return u
	}
	base := strings.TrimRight(strings.TrimSpace(s.cfg.APIURL), "/")
	if base == "" {
		base = "http://127.0.0.1:8080"
	}
	return base + "/healthz"
}

// probeHealth checks that note-ai itself is reachable. It intentionally does
// not use the internal monitoring API: that API lives inside note-ai, so when
// the service is down it cannot report its own outage.
func (s *Service) probeHealth(ctx context.Context) error {
	return s.probeURL(ctx, s.healthURL())
}

func (s *Service) probeNginx(ctx context.Context) error {
	if !s.nginxEnabled() {
		return nil
	}
	return s.probeURL(ctx, s.nginxURL())
}

func (s *Service) probeURL(ctx context.Context, url string) error {
	timeout := s.cfg.HealthTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(hctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health HTTP %d", resp.StatusCode)
	}
	return nil
}

// outageSummary is a deterministic short report used while note-ai is down.
// It never calls the LLM or monitoring tools: both depend on the unavailable
// service and would only waste time producing a long diagnostic answer.
func (s *Service) outageSummary(now time.Time, healthErr error) string {
	lines := []string{
		"⚠️ Note AI недоступен: health-check не прошёл — " + healthErr.Error(),
		"Проверка: " + s.healthURL(),
	}
	if raw, _ := s.store.State("service_down_since", ""); raw != "" {
		if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
			since := time.UnixMilli(ms).UTC()
			duration := now.Sub(since)
			if duration < 0 {
				duration = 0
			}
			lines = append(lines, fmt.Sprintf("Недоступен с %s (уже %s).", formatLocal(since, s.loc), formatDurationShort(duration)))
		}
	}
	lines = append(lines,
		"Метрики запросов и расходов сейчас недоступны: API мониторинга работает внутри note-ai.",
		"Проверьте на VPS: systemctl status note-ai; journalctl -u note-ai -n 50 --no-pager; ss -ltnp | grep 8080",
	)
	return strings.Join(lines, "\n")
}

func formatDurationShort(d time.Duration) string {
	if d < time.Minute {
		return "меньше минуты"
	}
	minutes := int(d.Round(time.Minute).Minutes())
	if minutes < 60 {
		return fmt.Sprintf("%d мин", minutes)
	}
	hours := minutes / 60
	rest := minutes % 60
	if rest == 0 {
		return fmt.Sprintf("%d ч", hours)
	}
	return fmt.Sprintf("%d ч %d мин", hours, rest)
}

func (s *Service) fallbackSummary(ctx context.Context, from, to time.Time) string {
	overview, err := s.monitor.Overview(ctx, from, to)
	if err != nil {
		return "Не удалось получить метрики мониторинга: " + err.Error()
	}
	lines := []string{
		fmt.Sprintf("Запросов к моделям: %d", overview.Requests),
		fmt.Sprintf("Расход: %s; токены: всего %d (prompt %d, completion %d)", fmtCost(overview.CostUSD), overview.Tokens.Total, overview.Tokens.Prompt, overview.Tokens.Completion),
		fmt.Sprintf("Ошибки: %d (%.1f%%); отменено: %d; ретраев: %d", overview.Errors, overview.ErrorRate*100, overview.Cancelled, overview.Retries),
		fmt.Sprintf("Время ответа: среднее %.0f мс, p95 %d мс", overview.AvgDurationMS, overview.P95DurationMS),
	}
	if len(overview.Tools) > 0 {
		parts := make([]string, 0, len(overview.Tools))
		for _, t := range overview.Tools {
			parts = append(parts, fmt.Sprintf("%s/%s: %d", t.Tool, t.Outcome, t.Count))
		}
		lines = append(lines, "Инструменты: "+strings.Join(parts, ", "))
	} else {
		lines = append(lines, "Инструменты: вызовов нет")
	}
	if top, err := s.monitor.TopRequests(ctx, from, to, "cost", 3); err == nil && len(top) > 0 {
		parts := make([]string, 0, len(top))
		for _, c := range top {
			parts = append(parts, fmt.Sprintf("#%d %s %s %s %d мс", c.ID, c.Kind, c.Model, fmtCost(c.CostUSD), c.DurationMS))
		}
		lines = append(lines, "Самые дорогие: "+strings.Join(parts, "; "))
	}
	if slow, err := s.monitor.TopRequests(ctx, from, to, "duration", 3); err == nil && len(slow) > 0 {
		parts := make([]string, 0, len(slow))
		for _, c := range slow {
			parts = append(parts, fmt.Sprintf("#%d %s %s %d мс %s", c.ID, c.Kind, c.Model, c.DurationMS, fmtCost(c.CostUSD)))
		}
		lines = append(lines, "Самые медленные: "+strings.Join(parts, "; "))
	}
	if len(overview.Models) > 0 {
		parts := make([]string, 0, len(overview.Models))
		for _, m := range overview.Models {
			parts = append(parts, fmt.Sprintf("%s: %d запросов, %d ошибок, %s, %d токенов", m.Model, m.Requests, m.Errors, fmtCost(m.CostUSD), m.Tokens.Total))
		}
		lines = append(lines, "По моделям: "+strings.Join(parts, "; "))
	}
	return strings.Join(lines, "\n")
}

func (s *Service) sendText(ctx context.Context, peerID int64, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if s.vk == nil || peerID == 0 {
		s.log.Info("observer message (log-only)", "peer_id", peerID, "text", text)
		return
	}
	const maxChunk = 3900
	runes := []rune(text)
	for start := 0; start < len(runes); start += maxChunk {
		end := start + maxChunk
		if end > len(runes) {
			end = len(runes)
		}
		if err := s.vk.SendMessage(ctx, peerID, string(runes[start:end])); err != nil {
			s.log.Error("send vk message", "peer_id", peerID, "err", err)
			return
		}
	}
}

func (s *Service) pollVK(ctx context.Context, out chan<- VKMessage) {
	sleep := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	server, _ := s.store.State("vk_server", "")
	key, _ := s.store.State("vk_key", "")
	ts, _ := s.store.State("vk_ts", "")
	for ctx.Err() == nil {
		if server == "" || key == "" || ts == "" {
			srv, k, t, err := s.vk.GetLongPollServer(ctx)
			if err != nil {
				s.log.Warn("vk getLongPollServer failed", "err", err)
				if !sleep(5 * time.Second) {
					return
				}
				continue
			}
			server, key, ts = srv, k, t
			_ = s.store.SetState("vk_server", server)
			_ = s.store.SetState("vk_key", key)
			_ = s.store.SetState("vk_ts", ts)
		}
		newTS, messages, failed, err := s.vk.Check(ctx, server, key, ts, 25)
		if err != nil {
			s.log.Warn("vk long poll failed", "err", err)
			if !sleep(3 * time.Second) {
				return
			}
			server, key, ts = "", "", ""
			continue
		}
		if failed != 0 {
			s.log.Warn("vk long poll failed code", "failed", failed)
			server, key, ts = "", "", ""
			continue
		}
		if newTS != "" && newTS != ts {
			ts = newTS
			_ = s.store.SetState("vk_ts", ts)
		}
		for _, msg := range messages {
			if s.adminID == 0 || msg.FromID != s.adminID {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case out <- msg:
			}
		}
	}
}

// MonitorOverview / Types aliases used by tests.
type Overview = monitor.Overview

// NewLLM builds the observer LLM client from inherited environment variables.
func NewLLM(cfg Config) *llm.Client {
	base := envString("LLM_BASE_URL", "http://127.0.0.1:11434/v1")
	model := envString("LLM_MODEL", "qwen2.5:7b")
	client := llm.New(base, envString("OPENAI_API_KEY", ""), model, cfg.LLMTimeout)
	client.Extra = parseExtraHeaders(envString("LLM_EXTRA_HEADERS", ""))
	return client
}

func parseExtraHeaders(raw string) map[string]string {
	headers := map[string]string{}
	for _, part := range strings.Split(raw, ";") {
		name, value, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if name != "" && value != "" {
			headers[name] = value
		}
	}
	return headers
}
