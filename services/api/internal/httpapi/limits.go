package httpapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"noteai/internal/limits"
)

func writeLimitError(w http.ResponseWriter, status int, code, message string, retryAfter time.Duration) {
	body := map[string]any{"error": code, "message": message}
	if retryAfter > 0 {
		secs := int(math.Ceil(retryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		body["retry_after"] = secs
	}
	writeJSON(w, status, body)
}

// allowRate enforces the per-user request limits. It is checked for every
// user request (including cache hits) so one user cannot flood the API.
func (a *API) allowRate(w http.ResponseWriter, r *http.Request, userID int64) bool {
	if a.limiter == nil {
		return true
	}
	d := a.limiter.Allow(userID, time.Now())
	if d.Allowed {
		return true
	}
	a.metrics.ObserveLimit(d.Reason)
	writeLimitError(w, http.StatusTooManyRequests, d.Reason, d.Message, d.RetryAfter)
	return false
}

// checkBudget enforces the service-wide daily model budget. Cached answers do
// not spend money and are intentionally allowed even when the budget is spent.
func (a *API) checkBudget(w http.ResponseWriter, r *http.Request, userID int64) bool {
	if a.cfg.DailyBudgetUSD <= 0 {
		return true
	}
	loc := a.location("")
	now := time.Now().In(loc)
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	spent, err := a.store.ModelCostSince(r.Context(), dayStart)
	if err != nil {
		a.log.Warn("check daily budget", "err", err)
		return true
	}
	if spent < a.cfg.DailyBudgetUSD {
		return true
	}
	msg := fmt.Sprintf("Исчерпан дневной бюджет сервиса: потрачено $%.4f из $%.2f. Модель недоступна до завтра — кэшированные ответы продолжают работать.", spent, a.cfg.DailyBudgetUSD)
	a.metrics.ObserveLimit(limits.ReasonDailyBudget)
	writeLimitError(w, http.StatusPaymentRequired, limits.ReasonDailyBudget, msg, 0)
	return false
}

// acquireQueue reserves a model execution slot bounded by the configured
// concurrency and waiting limits. On failure it writes a user-facing JSON error.
func (a *API) acquireQueue(w http.ResponseWriter, r *http.Request) (func(), bool) {
	if a.queue == nil {
		return func() {}, true
	}
	release, waited, err := a.queue.Acquire(r.Context())
	if err == nil {
		result := "acquired"
		if waited > 0 {
			result = "waited"
		}
		a.metrics.ObserveQueue(result, waited)
		return release, true
	}
	if errors.Is(err, limits.ErrQueueFull) {
		a.metrics.ObserveQueue("queue_full", waited)
		writeLimitError(w, http.StatusServiceUnavailable, limits.ReasonQueueFull,
			"Сервис сейчас перегружен: все слоты и очередь запросов к модели заняты. Повторите запрос через несколько секунд.", 2*time.Second)
		return nil, false
	}
	if errors.Is(err, limits.ErrQueueTimeout) {
		a.metrics.ObserveQueue("queue_timeout", waited)
		msg := fmt.Sprintf("Не удалось дождаться очереди к модели за %s. Повторите запрос чуть позже или уменьшите число одновременных запросов.", a.cfg.QueueWaitTimeout)
		writeLimitError(w, http.StatusGatewayTimeout, limits.ReasonQueueTimeout, msg, 2*time.Second)
		return nil, false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		a.metrics.ObserveQueue("cancelled", waited)
		writeLimitError(w, http.StatusRequestTimeout, "queue_cancelled", "Ожидание очереди к модели отменено. Повторите запрос.", 0)
		return nil, false
	}
	a.log.Warn("queue acquire", "err", err)
	writeLimitError(w, http.StatusServiceUnavailable, "queue_error", "Очередь запросов к модели временно недоступна. Повторите запрос чуть позже.", time.Second)
	return nil, false
}
