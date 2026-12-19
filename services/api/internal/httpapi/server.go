// Package httpapi exposes the REST and streaming API of note-ai.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"noteai/internal/auth"
	"noteai/internal/cache"
	"noteai/internal/config"
	"noteai/internal/limits"
	"noteai/internal/llm"
	"noteai/internal/metrics"
	"noteai/internal/rag"
	"noteai/internal/store"
)

// API holds the dependencies of the HTTP layer.
type API struct {
	cfg        config.Config
	store      *store.Store
	llm        *llm.Client
	cheapLLM   *llm.Client
	rag        *rag.Service
	log        *slog.Logger
	metrics    *metrics.Metrics
	parseCache *cache.Cache[parseResult]
	askCache   *cache.Cache[cachedAskAnswer]
	limiter    *limits.Limiter
	queue      *limits.Queue
}

// New builds the HTTP API.
func New(cfg config.Config, st *store.Store, client *llm.Client, ragSvc *rag.Service, log *slog.Logger, m *metrics.Metrics) *API {
	if m == nil {
		m = metrics.New()
	}
	api := &API{
		cfg: cfg, store: st, llm: client, rag: ragSvc, log: log, metrics: m,
		parseCache: cache.New[parseResult](30*time.Minute, 512),
		askCache:   cache.New[cachedAskAnswer](30*time.Minute, 256),
	}
	if cfg.UserRatePerMinute > 0 || cfg.UserRatePerDay > 0 {
		loc, err := time.LoadLocation(cfg.DefaultTimezone)
		if err != nil || loc == nil {
			loc = time.UTC
		}
		api.limiter = limits.NewLimiter(cfg.UserRatePerMinute, cfg.UserRatePerDay, loc)
	}
	if cfg.QueueConcurrency > 0 {
		api.queue = limits.NewQueue(cfg.QueueConcurrency, cfg.QueueMaxWaiting, cfg.QueueWaitTimeout)
	}
	return api
}

// SetCheapLLM attaches the lower-cost model used for simple scenarios.
// It is optional: when not set all requests stay on the primary model.
func (a *API) SetCheapLLM(client *llm.Client) { a.cheapLLM = client }

type userCtxKey struct{}

// Router wires all routes and middleware.
func (a *API) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(a.cors)
	r.Use(a.metrics.Middleware)
	r.Use(a.requestLog)

	// Internal endpoint: the production reverse proxy returns 404 for /metrics.
	r.Get("/metrics", a.metricsHandler())
	r.Get("/healthz", a.health)

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", a.register)
		r.Post("/auth/login", a.login)

		r.Group(func(r chi.Router) {
			r.Use(a.requireObserver)
			r.Get("/monitor/health", a.monitorHealth)
			r.Get("/monitor/overview", a.monitorOverview)
			r.Get("/monitor/requests", a.monitorRequests)
			r.Get("/monitor/tools", a.monitorTools)
			r.Get("/monitor/metrics", a.monitorMetrics)
		})

		r.Group(func(r chi.Router) {
			r.Use(a.requireUser)

			r.Get("/me", a.me)

			r.Get("/notes", a.listNotes)
			r.Post("/notes", a.createNote)
			r.Get("/notes/{id}", a.getNote)
			r.Patch("/notes/{id}", a.updateNote)
			r.Delete("/notes/{id}", a.deleteNote)

			r.Get("/plans", a.listPlans)
			r.Post("/plans", a.createPlan)
			r.Post("/plans/parse", a.parsePlan)
			r.Get("/plans/{id}", a.getPlan)
			r.Patch("/plans/{id}", a.updatePlan)
			r.Delete("/plans/{id}", a.deletePlan)

			r.Post("/ask", a.ask)
			r.Post("/ask/confirm", a.confirmAsk)

			r.Get("/conversations", a.listConversations)
			r.Post("/conversations", a.createConversation)
			r.Get("/conversations/{id}", a.getConversation)
			r.Delete("/conversations/{id}", a.deleteConversation)
		})
	})
	return r
}

func (a *API) metricsHandler() http.HandlerFunc {
	handler := a.metrics.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n, err := a.store.CountActivePendingActions(r.Context(), time.Now().UTC()); err == nil {
			a.metrics.PendingActions.Set(float64(n))
		} else {
			a.log.Warn("count pending actions for metrics", "err", err)
		}
		handler.ServeHTTP(w, r)
	})
}

func (a *API) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"model":  a.cfg.LLMModel,
		"time":   time.Now().UTC(),
	})
}

func bearerToken(r *http.Request) string {
	authz := r.Header.Get("Authorization")
	if strings.HasPrefix(authz, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
	}
	return strings.TrimSpace(r.Header.Get("X-Api-Token"))
}

// requireUser resolves the session token into a user id. The static
// NOTEAI_API_TOKEN (if configured) is accepted as a dev bypass with user id 0,
// which also owns notes created before multi-user support.
func (a *API) requireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" {
			writeErr(w, http.StatusUnauthorized, "authentication required")
			return
		}
		user, err := a.store.UserByTokenHash(r.Context(), auth.HashToken(token))
		if err == nil {
			ctx := context.WithValue(r.Context(), userCtxKey{}, user.ID)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if !errors.Is(err, store.ErrNotFound) {
			a.log.Error("lookup token", "err", err)
			writeErr(w, http.StatusInternalServerError, "cannot verify token")
			return
		}
		if a.cfg.APIToken != "" && auth.EqualSecret(token, a.cfg.APIToken) {
			ctx := context.WithValue(r.Context(), userCtxKey{}, int64(0))
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		writeErr(w, http.StatusUnauthorized, "invalid or expired token")
	})
}

func userIDFrom(ctx context.Context) int64 {
	if v, ok := ctx.Value(userCtxKey{}).(int64); ok {
		return v
	}
	return 0
}

func (a *API) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Api-Token")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) requestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		next.ServeHTTP(w, r)
		a.log.Info("request", "method", r.Method, "path", r.URL.Path, "dur_ms", time.Since(start).Milliseconds())
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func parseID(r *http.Request) (int64, error) {
	return strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
}
