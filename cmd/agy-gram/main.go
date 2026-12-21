package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/agent"
	"github.com/Khuirul-Huda/agy-gram/internal/bot"
	"github.com/Khuirul-Huda/agy-gram/internal/config"
	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	"github.com/Khuirul-Huda/agy-gram/internal/storage"
	"github.com/Khuirul-Huda/agy-gram/internal/system"
)

const (
	botRetryInterval = 5 * time.Second
	minValidYear     = 2025
	gracefulDrainMax = 8 * time.Second
)

type botDependencies struct {
	cfg     *config.Config
	handler *bot.Handler
	session domain.SessionManager
	store   *storage.BoltStore
}

func main() {
	setupLogger()

	slog.Info("Initializing AGY-Gram bridge service...")

	cfg, err := config.Load()
	if err != nil {
		slog.Error("Failed to load configuration", "error", err)
		os.Exit(1)
	}

	// Open lightning-fast embedded bbolt DB for persistent sessions and configs
	dbPath := filepath.Join("data", "agy_gram.db")
	store, err := storage.Open(dbPath)
	if err != nil {
		slog.Error("Failed to open bbolt database", "error", err)
		os.Exit(1)
	}
	defer store.Close()

	// Initialize core components following Clean Architecture
	guard := agent.NewCommandGuard(cfg.ProtectedPaths)
	if cfg.AgySkipPermissions {
		slog.Warn("AGY_SKIP_PERMISSIONS is on: agy will run every tool without asking. Only the command guard stands in the way.")
	}
	newAgyRunner := func() *agent.Runner {
		return agent.NewRunner(cfg.AgyBinPath, cfg.AgyWorkingDir, cfg.AgyTimeout,
			agent.WithSkipPermissions(cfg.AgySkipPermissions),
			agent.WithCommandGuard(guard, cfg.BlockRiskyCommands),
		)
	}
	// With AGY_RUNNER=acp all topics share one "agy acp" process, each with its own session.
	var agyACP *agent.ACPProcess
	if cfg.AgyRunner == "acp" {
		agyACP = agent.NewACPProcess(agent.ACPAgent{
			Name: "agy", Title: "Antigravity", Command: cfg.AgyBinPath, Args: []string{"acp"}, StripProxy: true,
		}, cfg.AgyWorkingDir)
		defer agyACP.Close()
		slog.Info("Driving agy over ACP (agy acp); permission prompts appear as Telegram buttons")
	}
	newAgyTopicRunner := func() domain.AgentRunner {
		if agyACP == nil {
			return newAgyRunner()
		}
		return agent.NewACPRunner(agyACP, cfg.AgyWorkingDir, cfg.AgyTimeout,
			agent.WithACPGuard(guard, cfg.BlockRiskyCommands),
			agent.WithPermissionTimeout(cfg.PermissionTimeout),
			agent.WithFallback(newAgyRunner()), // agy usage and model list still come from the CLI
		)
	}

	// One runner per forum topic, so topics no longer wait on each other.
	runner := agent.NewRunnerPool(func() domain.AgentRunner {
		copilot := agent.NewCopilotRunner(cfg.CopilotBinPath, cfg.CopilotWorkingDir, cfg.AgyTimeout)
		return agent.NewMultiRunner(newAgyTopicRunner(), copilot)
	}, cfg.MaxConcurrentTurns)
	session := agent.NewSession(cfg.AgyDefaultMode, cfg.AgyDefaultModel, cfg.VerboseThinking, store)
	monitor := system.NewMonitor(runner)
	handler := bot.NewHandler(runner, session, monitor, store)
	handler.Configure(bot.Settings{
		DefaultWorkspace: cfg.AgyWorkingDir,
		Workspaces:       cfg.Workspaces,
		RestartCommand:   cfg.RestartCommand,
		EdgeTTSBin:       cfg.EdgeTTSBin,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	deps := botDependencies{
		cfg:     cfg,
		handler: handler,
		session: session,
		store:   store,
	}

	telegramBot, err := initBotWithRetry(ctx, deps)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			slog.Info("Startup canceled by user signal.")
			return
		}
		slog.Error("Failed to initialize Telegram bot after retries", "error", err)
		os.Exit(1)
	}

	// Handle graceful shutdown in background
	go handleGracefulShutdown(ctx, runner, telegramBot)

	slog.Info("AGY-Gram is ready and listening for Telegram updates",
		"working_dir", cfg.AgyWorkingDir,
		"allowed_users_count", len(cfg.AllowedUserIDs),
		"timeout", cfg.AgyTimeout.String(),
	)

	// Start bot polling loop (blocks until stopped)
	telegramBot.Start()

	slog.Info("AGY-Gram service exited cleanly.")
}

func initBotWithRetry(ctx context.Context, deps botDependencies) (*bot.Bot, error) {
	attempt := 0
	for {
		attempt++
		telegramBot, err := bot.NewBot(deps.cfg, deps.handler, deps.session, deps.store)
		if err == nil {
			if attempt > 1 {
				slog.Info("Successfully connected to Telegram Bot API after retries", "attempts", attempt)
			}
			return telegramBot, nil
		}

		logBotInitFailure(attempt, err)

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(botRetryInterval):
		}
	}
}

func logBotInitFailure(attempt int, err error) {
	currentYear := time.Now().Year()
	if currentYear < minValidYear {
		slog.Warn("Failed to initialize Telegram bot: system clock not synchronized (TLS cert invalid before NTP sync), retrying...",
			"attempt", attempt,
			"system_year", currentYear,
			"retry_in", botRetryInterval.String(),
			"error", err,
		)
		return
	}

	slog.Warn("Failed to initialize Telegram bot, retrying in "+botRetryInterval.String()+"...",
		"attempt", attempt,
		"error", err,
	)
}

func handleGracefulShutdown(ctx context.Context, runner domain.AgentRunner, telegramBot *bot.Bot) {
	<-ctx.Done()
	slog.Info("Shutdown signal received")

	// If agent is actively processing a turn, allow up to gracefulDrainMax for it to finish
	if runner.IsRunning() {
		slog.Info("Agent is actively executing. Waiting up to 8s for turn to complete gracefully...")
		deadline := time.Now().Add(gracefulDrainMax)
		for runner.IsRunning() && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
		if runner.IsRunning() {
			slog.Warn("Turn did not finish within graceful drain timeout. Terminating process group...")
			runner.CancelCurrent()
		} else {
			slog.Info("Active turn completed cleanly before shutdown.")
		}
	}

	telegramBot.Stop()
}

func setupLogger() {
	handler := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})
	slog.SetDefault(slog.New(handler))
}
