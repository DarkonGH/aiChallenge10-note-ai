// Package httpapi exposes the REST and streaming API of note-ai.
package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"noteai/internal/config"
	"noteai/internal/llm"
	"noteai/internal/store"
)

// API holds the dependencies of the HTTP layer.
type API struct {
	cfg   config.Config
	store *store.Store
	llm   *llm.Client
	log   *slog.Logger
}

// New builds the HTTP API.
func New(cfg config.Config, st *store.Store, client *llm.Client, log *slog.Logger) *API {
	return &API{cfg: cfg, store: st, llm: client, log: log}
}

// Router wires all routes and middleware.
func (a *API) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(a.cors)
	r.Use(a.requestLog)

	r.Get("/healthz", a.health)

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(a.auth)
		r.Get("/notes", a.listNotes)
		r.Post("/notes", a.createNote)
		r.Get("/notes/{id}", a.getNote)
		r.Patch("/notes/{id}", a.updateNote)
		r.Delete("/notes/{id}", a.deleteNote)
		r.Post("/ask", a.ask)
	})
	return r
}

func (a *API) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"model":  a.cfg.LLMModel,
		"time":   time.Now().UTC(),
	})
}

func (a *API) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.APIToken == "" {
			next.ServeHTTP(w, r)
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			token = r.Header.Get("X-Api-Token")
		}
		if token != a.cfg.APIToken {
			writeErr(w, http.StatusUnauthorized, "invalid api token")
			return
		}
		next.ServeHTTP(w, r)
	})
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
