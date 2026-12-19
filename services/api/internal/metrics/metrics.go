// Package metrics defines Prometheus metrics for Note AI.
package metrics

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	httpBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}
	askBuckets  = []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}
)

// Metrics holds all Prometheus collectors of the service.
type Metrics struct {
	registry *prometheus.Registry

	HTTPRequests *prometheus.CounterVec
	HTTPDuration *prometheus.HistogramVec

	AskRuns     *prometheus.CounterVec
	AskDuration prometheus.Histogram
	AskDeltas   prometheus.Counter

	AgentToolCalls     *prometheus.CounterVec
	AgentConfirmations *prometheus.CounterVec
	PendingActions     prometheus.Gauge

	LLMRequests       *prometheus.CounterVec
	LLMDuration       *prometheus.HistogramVec
	LLMTokens         *prometheus.CounterVec
	LLMCost           *prometheus.CounterVec
	LLMRetries        *prometheus.CounterVec
	LLMErrors         *prometheus.CounterVec
	EmbeddingRequests *prometheus.CounterVec
	EmbeddingDuration *prometheus.HistogramVec
	EmbeddingTokens   *prometheus.CounterVec
	EmbeddingCost     *prometheus.CounterVec
	EmbeddingRetries  *prometheus.CounterVec
	EmbeddingErrors   *prometheus.CounterVec
	RAGSearch         *prometheus.CounterVec
	RAGIndex          *prometheus.CounterVec
	RAGSearchDuration prometheus.Histogram
	CacheEvents       *prometheus.CounterVec
	LimitRejections   *prometheus.CounterVec
	QueueEvents       *prometheus.CounterVec
	QueueWait         prometheus.Histogram
}

// New creates an isolated Prometheus registry with Go/process metrics and all
// Note AI collectors registered.
func New() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		registry: reg,
		CacheEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_cache_events_total",
			Help: "Cache lookups by kind and result.",
		}, []string{"kind", "result"}),
		LimitRejections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_limit_rejections_total",
			Help: "Requests rejected by rate, budget or queue limits.",
		}, []string{"reason"}),
		QueueEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_queue_events_total",
			Help: "Queue acquisitions by result.",
		}, []string{"result"}),
		QueueWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "noteai_queue_wait_seconds",
			Help:    "Time spent waiting for an execution slot.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30},
		}),
		HTTPRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_http_requests_total",
			Help: "Total HTTP requests by method, route and status.",
		}, []string{"method", "route", "status"}),
		HTTPDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "noteai_http_request_duration_seconds",
			Help:    "HTTP request duration in seconds.",
			Buckets: httpBuckets,
		}, []string{"method", "route"}),
		AskRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_ask_runs_total",
			Help: "Completed agent ask runs by outcome.",
		}, []string{"outcome"}),
		AskDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "noteai_ask_duration_seconds",
			Help:    "Agent ask run duration in seconds.",
			Buckets: askBuckets,
		}),
		AskDeltas: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "noteai_ask_deltas_total",
			Help: "Total streamed answer deltas sent to clients.",
		}),
		AgentToolCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_agent_tool_calls_total",
			Help: "Agent tool calls by tool and outcome.",
		}, []string{"tool", "outcome"}),
		AgentConfirmations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_agent_confirmations_total",
			Help: "Agent confirmation decisions by result.",
		}, []string{"result"}),
		PendingActions: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "noteai_pending_actions",
			Help: "Number of active agent actions waiting for confirmation.",
		}),
		LLMRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_llm_requests_total",
			Help: "LLM streaming requests by model and outcome.",
		}, []string{"model", "outcome"}),
		LLMDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "noteai_llm_request_duration_seconds",
			Help:    "LLM streaming request duration in seconds.",
			Buckets: askBuckets,
		}, []string{"model"}),
		LLMTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_llm_tokens_total",
			Help: "LLM tokens by model and type (prompt/completion).",
		}, []string{"model", "type"}),
		LLMCost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_llm_cost_usd_total",
			Help: "Estimated LLM cost in USD by model.",
		}, []string{"model"}),
		LLMRetries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_llm_retries_total",
			Help: "LLM retry attempts by model and reason.",
		}, []string{"model", "reason"}),
		LLMErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_llm_errors_total",
			Help: "LLM failed requests by model and outcome.",
		}, []string{"model", "outcome"}),
		EmbeddingRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_embedding_requests_total",
			Help: "Embeddings requests by model and outcome.",
		}, []string{"model", "outcome"}),
		EmbeddingDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "noteai_embedding_request_duration_seconds",
			Help:    "Embeddings request duration in seconds.",
			Buckets: askBuckets,
		}, []string{"model"}),
		EmbeddingTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_embedding_tokens_total",
			Help: "Embedding tokens by model.",
		}, []string{"model"}),
		EmbeddingCost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_embedding_cost_usd_total",
			Help: "Estimated embedding cost in USD by model.",
		}, []string{"model"}),
		EmbeddingRetries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_embedding_retries_total",
			Help: "Embedding retry attempts by model and reason.",
		}, []string{"model", "reason"}),
		EmbeddingErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_embedding_errors_total",
			Help: "Embedding failed requests by model and outcome.",
		}, []string{"model", "outcome"}),
		RAGSearch: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_rag_search_total",
			Help: "RAG search operations by outcome.",
		}, []string{"outcome"}),
		RAGIndex: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "noteai_rag_index_total",
			Help: "RAG note indexing operations by outcome.",
		}, []string{"outcome"}),
		RAGSearchDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "noteai_rag_search_duration_seconds",
			Help:    "RAG search duration in seconds.",
			Buckets: askBuckets,
		}),
	}

	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.HTTPRequests,
		m.HTTPDuration,
		m.AskRuns,
		m.AskDuration,
		m.AskDeltas,
		m.AgentToolCalls,
		m.AgentConfirmations,
		m.PendingActions,
		m.LLMRequests,
		m.LLMDuration,
		m.LLMTokens,
		m.LLMCost,
		m.LLMRetries,
		m.LLMErrors,
		m.EmbeddingRequests,
		m.EmbeddingDuration,
		m.EmbeddingTokens,
		m.EmbeddingCost,
		m.EmbeddingRetries,
		m.EmbeddingErrors,
		m.RAGSearch,
		m.RAGIndex,
		m.RAGSearchDuration,
		m.CacheEvents,
		m.LimitRejections,
		m.QueueEvents,
		m.QueueWait,
	)
	return m
}

// Handler returns the Prometheus exposition handler.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// Outcome maps an operation error to a low-cardinality outcome label.
func Outcome(err error) string {
	if err == nil {
		return "ok"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "error"
}

// ObserveAsk records one finished agent ask run.
func (m *Metrics) ObserveAsk(outcome string, elapsed time.Duration) {
	if m == nil {
		return
	}
	m.AskRuns.WithLabelValues(outcome).Inc()
	m.AskDuration.Observe(elapsed.Seconds())
}

// ObserveToolCall records one agent tool call attempt.
func (m *Metrics) ObserveToolCall(tool, outcome string) {
	if m == nil {
		return
	}
	m.AgentToolCalls.WithLabelValues(tool, outcome).Inc()
}

// ObserveConfirmation records a confirmation decision or lookup result.
func (m *Metrics) ObserveConfirmation(result string) {
	if m == nil {
		return
	}
	m.AgentConfirmations.WithLabelValues(result).Inc()
}

// ObserveLLM records one LLM streaming request.
func (m *Metrics) ObserveLLM(model string, err error, elapsed time.Duration) {
	if m == nil {
		return
	}
	outcome := Outcome(err)
	m.LLMRequests.WithLabelValues(model, outcome).Inc()
	m.LLMDuration.WithLabelValues(model).Observe(elapsed.Seconds())
}

// ObserveLLMTokens records prompt and completion token counts.
func (m *Metrics) ObserveLLMTokens(model string, prompt, completion int) {
	if m == nil {
		return
	}
	if prompt > 0 {
		m.LLMTokens.WithLabelValues(model, "prompt").Add(float64(prompt))
	}
	if completion > 0 {
		m.LLMTokens.WithLabelValues(model, "completion").Add(float64(completion))
	}
}

// ObserveLLMCost records estimated request cost in USD.
func (m *Metrics) ObserveLLMCost(model string, cost float64) {
	if m == nil || cost <= 0 {
		return
	}
	m.LLMCost.WithLabelValues(model).Add(cost)
}

// ObserveLLMRetry records a retry attempt.
func (m *Metrics) ObserveLLMRetry(model, reason string) {
	if m == nil {
		return
	}
	m.LLMRetries.WithLabelValues(model, reason).Inc()
}

// ObserveLLMError records a failed LLM request.
func (m *Metrics) ObserveLLMError(model, outcome string) {
	if m == nil {
		return
	}
	m.LLMErrors.WithLabelValues(model, outcome).Inc()
}

// ObserveEmbeddingTokens records embedding token usage.
func (m *Metrics) ObserveEmbeddingTokens(model string, tokens int) {
	if m == nil || tokens <= 0 {
		return
	}
	m.EmbeddingTokens.WithLabelValues(model).Add(float64(tokens))
}

// ObserveEmbeddingCost records estimated embedding cost.
func (m *Metrics) ObserveEmbeddingCost(model string, cost float64) {
	if m == nil || cost <= 0 {
		return
	}
	m.EmbeddingCost.WithLabelValues(model).Add(cost)
}

// ObserveEmbeddingRetry records an embedding retry attempt.
func (m *Metrics) ObserveEmbeddingRetry(model, reason string) {
	if m == nil {
		return
	}
	m.EmbeddingRetries.WithLabelValues(model, reason).Inc()
}

// ObserveEmbeddingError records a failed embedding request.
func (m *Metrics) ObserveEmbeddingError(model, outcome string) {
	if m == nil {
		return
	}
	m.EmbeddingErrors.WithLabelValues(model, outcome).Inc()
}

// ObserveEmbedding records one embeddings request.
func (m *Metrics) ObserveEmbedding(model string, err error, elapsed time.Duration) {
	if m == nil {
		return
	}
	outcome := Outcome(err)
	m.EmbeddingRequests.WithLabelValues(model, outcome).Inc()
	m.EmbeddingDuration.WithLabelValues(model).Observe(elapsed.Seconds())
}

// ObserveRAGSearch records one RAG search operation.
func (m *Metrics) ObserveCache(kind string, hit bool) {
	if m == nil || m.CacheEvents == nil {
		return
	}
	result := "miss"
	if hit {
		result = "hit"
	}
	m.CacheEvents.WithLabelValues(kind, result).Inc()
}

func (m *Metrics) ObserveLimit(reason string) {
	if m == nil || m.LimitRejections == nil {
		return
	}
	m.LimitRejections.WithLabelValues(reason).Inc()
}

func (m *Metrics) ObserveQueue(result string, waited time.Duration) {
	if m == nil {
		return
	}
	if m.QueueEvents != nil {
		m.QueueEvents.WithLabelValues(result).Inc()
	}
	if m.QueueWait != nil && waited > 0 {
		m.QueueWait.Observe(waited.Seconds())
	}
}

func (m *Metrics) ObserveRAGSearch(err error, elapsed time.Duration) {
	if m == nil {
		return
	}
	m.RAGSearch.WithLabelValues(Outcome(err)).Inc()
	m.RAGSearchDuration.Observe(elapsed.Seconds())
}

// ObserveRAGIndex records one RAG indexing operation.
func (m *Metrics) ObserveRAGIndex(err error) {
	if m == nil {
		return
	}
	m.RAGIndex.WithLabelValues(Outcome(err)).Inc()
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status = code
		r.wrote = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.status = http.StatusOK
		r.wrote = true
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func routePattern(r *http.Request) string {
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		if pattern := rctx.RoutePattern(); pattern != "" {
			return pattern
		}
	}
	return "unmatched"
}

// Middleware records HTTP request counts, statuses and durations. The /metrics
// endpoint itself is excluded to keep scrape noise out of dashboards.
func (m *Metrics) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		route := routePattern(r)
		m.HTTPRequests.WithLabelValues(r.Method, route, strconv.Itoa(rec.status)).Inc()
		m.HTTPDuration.WithLabelValues(r.Method, route).Observe(time.Since(start).Seconds())
	})
}
