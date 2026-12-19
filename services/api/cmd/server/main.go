// Command server starts the note-ai API.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
	_ "time/tzdata"

	"noteai/internal/config"
	"noteai/internal/embeddings"
	"noteai/internal/httpapi"
	"noteai/internal/llm"
	"noteai/internal/metrics"
	"noteai/internal/rag"
	"noteai/internal/store"
	"noteai/internal/telemetry"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg := config.Load()
	if dir := filepath.Dir(cfg.DBPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			logger.Error("create database directory", "err", err)
			os.Exit(1)
		}
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		logger.Error("open database", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	metricsSvc := metrics.New()
	tracker := &telemetry.Tracker{
		Metrics: metricsSvc,
		Pricing: telemetry.Pricing{
			InputPer1M:     cfg.LLMInputPricePer1M,
			OutputPer1M:    cfg.LLMOutputPricePer1M,
			EmbeddingPer1M: cfg.EmbeddingPricePer1M,
			ModelPrices: map[string]telemetry.ModelPrice{
				cfg.LLMModel: {InputPer1M: cfg.LLMInputPricePer1M, OutputPer1M: cfg.LLMOutputPricePer1M},
			},
		},
		Sink: st,
	}
	if cfg.LLMCheapModel != "" {
		tracker.Pricing.ModelPrices[cfg.LLMCheapModel] = telemetry.ModelPrice{
			InputPer1M: cfg.LLMCheapInputPricePer1M, OutputPer1M: cfg.LLMCheapOutputPricePer1M,
		}
	}
	client := llm.New(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel, cfg.RequestTimeout)
	client.Extra = cfg.LLMExtraHeaders
	client.Metrics = metricsSvc
	client.Tracker = tracker
	client.AttemptTimeout = cfg.LLMAttemptTimeout
	client.MaxAttempts = cfg.LLMMaxAttempts
	var cheap *llm.Client
	if cfg.LLMCheapModel != "" {
		cheap = llm.New(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMCheapModel, cfg.RequestTimeout)
		cheap.Extra = cfg.LLMExtraHeaders
		cheap.Metrics = metricsSvc
		cheap.Tracker = tracker
		cheap.ReasoningEffort = cfg.LLMCheapReasoningEffort
		cheap.AttemptTimeout = cfg.LLMAttemptTimeout
		cheap.MaxAttempts = cfg.LLMMaxAttempts
	}
	embed := embeddings.New(cfg.EmbeddingBaseURL, cfg.EmbeddingAPIKey, cfg.EmbeddingModel, 20*time.Second)
	embed.Extra = cfg.EmbeddingExtraHeaders
	embed.Metrics = metricsSvc
	embed.Tracker = tracker
	ragSvc := rag.New(st, embed, cfg.EmbeddingModel, logger)
	ragSvc.Metrics = metricsSvc
	api := httpapi.New(cfg, st, client, ragSvc, logger, metricsSvc)
	api.SetCheapLLM(cheap)

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           api.Router(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		logger.Info("listening", "addr", cfg.Addr, "model", cfg.LLMModel, "cheap_model", cfg.LLMCheapModel, "llm", cfg.LLMBaseURL, "embedding_model", cfg.EmbeddingModel, "embedding_base", cfg.EmbeddingBaseURL,
			"dev_token", cfg.APIToken != "", "registration", cfg.Registration, "tz", cfg.DefaultTimezone,
			"observer_token", cfg.ObserverToken != "", "vm", cfg.VMBaseURL)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server", "err", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logger.Error("shutdown", "err", err)
	}
	logger.Info("stopped")
}
