package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"dockshift/internal/agent"
	"dockshift/internal/docker"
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

	dockerCfg, err := docker.LoadConfig()
	if err != nil {
		return fmt.Errorf("load docker configuration: %w", err)
	}

	// Docker connectivity is initialized lazily on the first task so the
	// agent can start, heartbeat, and poll even when no task has yet been
	// assigned (and without requiring a Docker daemon in startup tests).
	containerRuntime := newLazyDockerRuntime(
		func(ctx context.Context) (agent.ContainerRuntime, error) {
			return docker.New(ctx, dockerCfg)
		},
	)
	defer func() {
		if err := containerRuntime.Close(); err != nil {
			logger.Printf("close docker adapter: %v", err)
		}
	}()

	processor, err := agent.NewDockerTaskProcessor(
		containerRuntime,
		agent.WithDockerTaskProcessorLogger(logger),
	)
	if err != nil {
		return fmt.Errorf("initialize task processor: %w", err)
	}

	runtime, err := agent.NewRuntime(
		client,
		processor,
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

type lazyDockerRuntime struct {
	mu      sync.Mutex
	factory func(context.Context) (agent.ContainerRuntime, error)
	runtime agent.ContainerRuntime
	closer  interface{ Close() error }
}

func newLazyDockerRuntime(
	factory func(context.Context) (agent.ContainerRuntime, error),
) *lazyDockerRuntime {
	return &lazyDockerRuntime{factory: factory}
}

func (l *lazyDockerRuntime) get(
	ctx context.Context,
) (agent.ContainerRuntime, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.runtime != nil {
		return l.runtime, nil
	}
	if l.factory == nil {
		return nil, agent.ErrTaskProcessorNotConfigured
	}
	runtime, err := l.factory(ctx)
	if err != nil {
		return nil, err
	}
	l.runtime = runtime
	if closer, ok := runtime.(interface{ Close() error }); ok {
		l.closer = closer
	}
	return runtime, nil
}

func (l *lazyDockerRuntime) PullImage(
	ctx context.Context,
	request docker.PullImageRequest,
) error {
	runtime, err := l.get(ctx)
	if err != nil {
		return err
	}
	return runtime.PullImage(ctx, request)
}

func (l *lazyDockerRuntime) CreateContainer(
	ctx context.Context,
	request docker.CreateContainerRequest,
) (docker.CreateContainerResult, error) {
	runtime, err := l.get(ctx)
	if err != nil {
		return docker.CreateContainerResult{}, err
	}
	return runtime.CreateContainer(ctx, request)
}

func (l *lazyDockerRuntime) StartContainer(
	ctx context.Context,
	containerRef string,
) error {
	runtime, err := l.get(ctx)
	if err != nil {
		return err
	}
	return runtime.StartContainer(ctx, containerRef)
}

func (l *lazyDockerRuntime) InspectContainer(
	ctx context.Context,
	containerRef string,
) (docker.ContainerInfo, error) {
	runtime, err := l.get(ctx)
	if err != nil {
		return docker.ContainerInfo{}, err
	}
	return runtime.InspectContainer(ctx, containerRef)
}

func (l *lazyDockerRuntime) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closer == nil {
		return nil
	}
	err := l.closer.Close()
	l.closer = nil
	return err
}
