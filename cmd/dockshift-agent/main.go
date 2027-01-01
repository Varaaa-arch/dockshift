package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"dockshift/internal/agent"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("dockshift-agent: %v", err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	return runWithContext(ctx)
}

func runWithContext(ctx context.Context) error {
	cfg, err := agent.LoadConfig()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	logger := log.New(
		os.Stderr,
		"dockshift-agent: ",
		log.LstdFlags|log.LUTC,
	)

	client, err := agent.NewHTTPClient(
		cfg.ServerURL,
		cfg.AgentToken,
		cfg.RequestTimeout,
	)
	if err != nil {
		return fmt.Errorf("initialize HTTP client: %w", err)
	}

	runtime, err := agent.NewRuntime(
		client,
		agent.PlaceholderTaskProcessor{},
		agent.WithLogger(logger),
		agent.WithPollInterval(cfg.PollInterval),
		agent.WithHeartbeatInterval(cfg.HeartbeatInterval),
	)
	if err != nil {
		return fmt.Errorf("initialize runtime: %w", err)
	}

	logger.Printf(
		"starting agent for %s (poll=%s heartbeat=%s timeout=%s)",
		cfg.ServerURL,
		cfg.PollInterval,
		cfg.HeartbeatInterval,
		cfg.RequestTimeout,
	)

	if err := runtime.Run(ctx); err != nil {
		return fmt.Errorf("run agent: %w", err)
	}

	logger.Println("agent stopped")

	return nil
}
