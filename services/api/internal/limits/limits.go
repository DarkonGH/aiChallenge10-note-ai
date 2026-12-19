// Package limits provides per-user request limits and a bounded queue for
// expensive model work. It is intentionally in-memory: a single API process
// is the unit of deployment, and counters reset on restart.
package limits

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Reason values for rejected requests.
const (
	ReasonRateLimit    = "user_rate_limit"
	ReasonDailyLimit   = "user_daily_limit"
	ReasonDailyBudget  = "daily_budget_exceeded"
	ReasonQueueFull    = "queue_full"
	ReasonQueueTimeout = "queue_timeout"
)

// Decision is the result of a limiter check.
type Decision struct {
	Allowed    bool
	Reason     string
	Message    string
	RetryAfter time.Duration
	Limit      int
}

type userWindow struct {
	minuteStart time.Time
	minuteCount int
	dayKey      string
	dayCount    int
}

// Limiter enforces fixed-window per-minute and per-day request limits per user.
type Limiter struct {
	mu        sync.Mutex
	perMinute int
	perDay    int
	loc       *time.Location
	users     map[int64]*userWindow
}

// NewLimiter creates a limiter. A non-positive limit disables that dimension.
func NewLimiter(perMinute, perDay int, loc *time.Location) *Limiter {
	if loc == nil {
		loc = time.UTC
	}
	return &Limiter{perMinute: perMinute, perDay: perDay, loc: loc, users: make(map[int64]*userWindow)}
}

// Allow checks and consumes one request for userID at now.
func (l *Limiter) Allow(userID int64, now time.Time) Decision {
	if l == nil {
		return Decision{Allowed: true}
	}
	now = now.UTC()
	nowLoc := now.In(l.loc)
	minuteStart := now.Truncate(time.Minute)
	dayKey := nowLoc.Format("2006-01-02")
	l.mu.Lock()
	defer l.mu.Unlock()
	u := l.users[userID]
	if u == nil {
		u = &userWindow{}
		l.users[userID] = u
	}
	if !u.minuteStart.Equal(minuteStart) {
		u.minuteStart = minuteStart
		u.minuteCount = 0
	}
	if u.dayKey != dayKey {
		u.dayKey = dayKey
		u.dayCount = 0
	}
	if l.perMinute > 0 && u.minuteCount >= l.perMinute {
		retry := minuteStart.Add(time.Minute).Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return Decision{Allowed: false, Reason: ReasonRateLimit, Limit: l.perMinute, RetryAfter: retry,
			Message: "Слишком много запросов: превышен лимит " + itoa(l.perMinute) + " запросов в минуту на пользователя. Повторите через " + secondsLabel(retry) + "."}
	}
	if l.perDay > 0 && u.dayCount >= l.perDay {
		y, m, d := nowLoc.Date()
		next := time.Date(y, m, d+1, 0, 0, 0, 0, l.loc)
		retry := next.Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return Decision{Allowed: false, Reason: ReasonDailyLimit, Limit: l.perDay, RetryAfter: retry,
			Message: "Исчерпан дневной лимит " + itoa(l.perDay) + " запросов на пользователя. Лимит обновится через " + secondsLabel(retry) + "."}
	}
	u.minuteCount++
	u.dayCount++
	return Decision{Allowed: true}
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func secondsLabel(d time.Duration) string {
	sec := int(d.Round(time.Second).Seconds())
	if sec < 1 {
		sec = 1
	}
	if sec < 60 {
		return itoa(sec) + " сек"
	}
	min := (sec + 59) / 60
	if min < 60 {
		return itoa(min) + " мин"
	}
	h := min / 60
	m := min % 60
	if m == 0 {
		return itoa(h) + " ч"
	}
	return itoa(h) + " ч " + itoa(m) + " мин"
}

// Queue errors.
var (
	ErrQueueFull    = errors.New("queue is full")
	ErrQueueTimeout = errors.New("queue wait timed out")
)

// Queue bounds concurrent model requests. Callers wait up to Wait for a slot;
// the wait ends when the caller's context is cancelled or the queue is full.
type Queue struct {
	sem        chan struct{}
	maxWaiting int
	wait       time.Duration

	mu      sync.Mutex
	waiting int
}

// NewQueue creates a bounded queue. maxConcurrent and maxWaiting must be
// positive; wait <= 0 means no extra wait (only an immediately free slot).
func NewQueue(maxConcurrent, maxWaiting int, wait time.Duration) *Queue {
	if maxConcurrent <= 0 {
		maxConcurrent = 1
	}
	if maxWaiting < 0 {
		maxWaiting = 0
	}
	return &Queue{sem: make(chan struct{}, maxConcurrent), maxWaiting: maxWaiting, wait: wait}
}

// Acquire reserves an execution slot. It returns a release function, the time
// spent waiting, and an error when the queue is full or the wait times out.
func (q *Queue) Acquire(ctx context.Context) (func(), time.Duration, error) {
	if q == nil {
		return func() {}, 0, nil
	}
	start := time.Now()
	select {
	case q.sem <- struct{}{}:
		return q.releaseFunc(), 0, nil
	default:
	}
	q.mu.Lock()
	if q.waiting >= q.maxWaiting {
		q.mu.Unlock()
		return nil, time.Since(start), ErrQueueFull
	}
	q.waiting++
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.waiting--
		q.mu.Unlock()
	}()
	if q.wait <= 0 {
		return nil, time.Since(start), ErrQueueTimeout
	}
	timer := time.NewTimer(q.wait)
	defer timer.Stop()
	select {
	case q.sem <- struct{}{}:
		return q.releaseFunc(), time.Since(start), nil
	case <-timer.C:
		return nil, time.Since(start), ErrQueueTimeout
	case <-ctx.Done():
		return nil, time.Since(start), ctx.Err()
	}
}

func (q *Queue) releaseFunc() func() {
	var once sync.Once
	return func() {
		once.Do(func() { <-q.sem })
	}
}

// Stats returns active and waiting counts (for metrics/tests).
func (q *Queue) Stats() (active, waiting int) {
	if q == nil {
		return 0, 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.sem), q.waiting
}
