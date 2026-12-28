// Command observer runs the Note AI monitoring observer agent and VK bot.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"noteai/internal/observer"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := observer.LoadConfig()
	if cfg.Token == "" {
		logger.Error("OBSERVER_TOKEN is empty; set NOTEAI_OBSERVER_TOKEN in /opt/note-ai/.env and OBSERVER_TOKEN in observer env")
		os.Exit(1)
	}
	store, err := observer.OpenStore(cfg.DBPath)
	if err != nil {
		logger.Error("open observer database", "err", err)
		os.Exit(1)
	}
	defer store.Close()

	monitorClient := observer.NewMonitorClient(cfg.APIURL, cfg.Token, cfg.MonitorTimeout)
	llmClient := observer.NewLLM(cfg)
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	agent := &observer.Agent{LLM: llmClient, Monitor: monitorClient, Store: store, Config: cfg, Loc: loc, Log: logger}
	vkClient := observer.NewVKClient(cfg.VKAPIToken, cfg.VKGroupID, cfg.VKAPIBase, 40*time.Second)
	svc := observer.NewService(cfg, store, monitorClient, agent, vkClient, logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := svc.Run(ctx); err != nil {
		logger.Error("observer stopped with error", "err", err)
		os.Exit(1)
	}
	logger.Info("observer stopped")
}
