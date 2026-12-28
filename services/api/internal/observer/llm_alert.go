package observer

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"noteai/internal/llm"
)

const (
	llmDownSinceStateKey = "llm_down_since"
	llmLastAlertStateKey = "llm_last_alert_at"
)

// classifyLLMError turns transport/provider failures into a human-readable
// Russian reason without exposing the API key or raw provider response body.
func classifyLLMError(err error) string {
	if err == nil {
		return "неизвестная ошибка LLM"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "LLM не ответил вовремя (таймаут)"
	}
	if errors.Is(err, context.Canceled) {
		return "запрос к LLM был отменён"
	}
	if status, ok := llm.StatusCode(err); ok {
		switch {
		case status == 401 || status == 403:
			return fmt.Sprintf("провайдер отклонил ключ API (HTTP %d). Проверьте OPENAI_API_KEY и LLM_EXTRA_HEADERS на VPS; при необходимости перевыпустите ключ", status)
		case status == 402:
			return fmt.Sprintf("у провайдера LLM закончились средства или лимит оплаты (HTTP %d). Пополните баланс или проверьте тариф", status)
		case status == 429:
			return fmt.Sprintf("провайдер LLM ограничил запросы или квоту (HTTP %d). Проверьте лимиты и баланс провайдера, повторим позже", status)
		case status >= 500:
			return fmt.Sprintf("сервис LLM временно недоступен (HTTP %d). Повторим позже", status)
		default:
			return fmt.Sprintf("провайдер LLM отклонил запрос (HTTP %d). Проверьте LLM_MODEL и настройки подключения", status)
		}
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline") {
		return "LLM не ответил вовремя (таймаут)"
	}
	if strings.Contains(msg, "too many steps") {
		return "агент-наблюдатель не завершил ответ за допустимое число шагов"
	}
	if strings.Contains(msg, "пустой ответ") {
		return "LLM вернула пустой ответ"
	}
	return "не удалось связаться с LLM (сетевая ошибка или недоступен endpoint)"
}

// agentResultError treats an empty answer as an LLM failure too.
func agentResultError(err error, answer string) error {
	if err != nil {
		return err
	}
	if strings.TrimSpace(answer) == "" {
		return errors.New("пустой ответ LLM")
	}
	return nil
}

// handleLLMFailure persists the outage state and optionally sends a VK alert
// (first failure and then at most once per AlertCooldown). It returns the
// human-readable reason callers can include in a fallback report/reply.
func (s *Service) handleLLMFailure(ctx context.Context, now time.Time, err error, sendAlert bool) string {
	reason := classifyLLMError(err)
	s.log.Warn("observer llm request failed", "reason", reason)

	downSinceRaw, _ := s.store.State(llmDownSinceStateKey, "")
	if downSinceRaw == "" {
		downSinceRaw = strconv.FormatInt(now.UTC().UnixMilli(), 10)
		if setErr := s.store.SetState(llmDownSinceStateKey, downSinceRaw); setErr != nil {
			s.log.Warn("save llm down state", "err", setErr)
		}
	}
	if !sendAlert {
		return reason
	}

	lastRaw, _ := s.store.State(llmLastAlertStateKey, "")
	lastMS, _ := strconv.ParseInt(lastRaw, 10, 64)
	cooldown := s.cfg.AlertCooldown
	if cooldown <= 0 {
		cooldown = 30 * time.Minute
	}
	if lastMS != 0 && now.Sub(time.UnixMilli(lastMS).UTC()) < cooldown {
		return reason
	}

	text := fmt.Sprintf("⚠️ LLM недоступна: %s.\nСводки и ответы агента-наблюдателя временно работают без ИИ. Пришлю сообщение, когда LLM восстановится.", reason)
	if lastMS != 0 {
		sinceMS, _ := strconv.ParseInt(downSinceRaw, 10, 64)
		duration := now.Sub(time.UnixMilli(sinceMS).UTC())
		if duration < 0 {
			duration = 0
		}
		text = fmt.Sprintf("⚠️ LLM всё ещё недоступна (уже %s): %s.\nСводки и ответы агента-наблюдателя работают без ИИ.", formatDurationShort(duration), reason)
	}
	s.sendText(ctx, s.adminID, text)
	if setErr := s.store.SetState(llmLastAlertStateKey, strconv.FormatInt(now.UTC().UnixMilli(), 10)); setErr != nil {
		s.log.Warn("save llm alert state", "err", setErr)
	}
	return reason
}

// handleLLMSuccess clears the outage state and sends one recovery message if
// the observer previously recorded an LLM failure.
func (s *Service) handleLLMSuccess(ctx context.Context, now time.Time) {
	downSinceRaw, _ := s.store.State(llmDownSinceStateKey, "")
	if downSinceRaw == "" {
		return
	}
	msg := "✅ LLM снова доступна\nАгент-наблюдатель снова отвечает и формирует сводки с ИИ."
	if sinceMS, err := strconv.ParseInt(downSinceRaw, 10, 64); err == nil && sinceMS > 0 {
		since := time.UnixMilli(sinceMS).UTC()
		duration := now.Sub(since)
		if duration < 0 {
			duration = 0
		}
		msg += fmt.Sprintf("\nНедоступность длилась %s (с %s).", formatDurationShort(duration), formatLocal(since, s.loc))
	}
	s.log.Info("observer llm restored")
	s.sendText(ctx, s.adminID, msg)
	if err := s.store.SetState(llmDownSinceStateKey, ""); err != nil {
		s.log.Warn("clear llm down state", "err", err)
	}
	if err := s.store.SetState(llmLastAlertStateKey, ""); err != nil {
		s.log.Warn("clear llm alert state", "err", err)
	}
}
