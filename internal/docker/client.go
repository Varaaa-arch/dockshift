package docker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moby/moby/client"
)

// Engine is the subset of the official Docker Go SDK client used by the
// DockShift adapter. *client.Client implements Engine; tests can inject a
// fake Engine without a Docker daemon.
type Engine interface {
	Close() error
	Ping(ctx context.Context, options client.PingOptions) (client.PingResult, error)
	ImagePull(ctx context.Context, refStr string, options client.ImagePullOptions) (client.ImagePullResponse, error)
	ContainerCreate(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error)
	ContainerStart(ctx context.Context, containerID string, options client.ContainerStartOptions) (client.ContainerStartResult, error)
	ContainerInspect(ctx context.Context, containerID string, options client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	ContainerStop(ctx context.Context, containerID string, options client.ContainerStopOptions) (client.ContainerStopResult, error)
	ContainerRemove(ctx context.Context, containerID string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	ContainerLogs(ctx context.Context, containerID string, options client.ContainerLogsOptions) (client.ContainerLogsResult, error)
}

var _ Engine = (*client.Client)(nil)

// Adapter is the Docker Engine adapter used by dockshift-agent. It wraps
// the official Docker Go SDK, enforces operation timeouts, classifies
// errors, and restricts operations to DockShift-owned containers.
type Adapter struct {
	engine Engine
	cfg    Config

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// New creates a Docker adapter using the official Docker Go SDK and
// validates connectivity/API-version negotiation with a bounded Ping.
// On initialization failure the underlying client is closed before
// returning.
func New(ctx context.Context, cfg Config) (*Adapter, error) {
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	httpTimeout := cfg.RequestTimeout
	if cfg.PullTimeout > httpTimeout {
		httpTimeout = cfg.PullTimeout
	}
	options := []client.Opt{
		client.WithHost(cfg.Host),
		client.WithTimeout(httpTimeout),
	}
	switch {
	case strings.HasPrefix(cfg.Host, "https://"):
		options = append(options, client.WithScheme("https"))
	case strings.HasPrefix(cfg.Host, "http://"):
		options = append(options, client.WithScheme("http"))
	}

	engine, err := client.New(options...)
	if err != nil {
		return nil, &ConfigError{
			Field:  EnvHost,
			Reason: "failed to initialize Docker client",
		}
	}

	return newAdapter(ctx, cfg, engine)
}

// NewWithEngine creates a Docker adapter with an injected Engine
// implementation. It performs the same connectivity check as New and
// takes ownership of engine (closing it on initialization failure and on
// Adapter.Close). This constructor is intended for tests and embedding.
func NewWithEngine(ctx context.Context, cfg Config, engine Engine) (*Adapter, error) {
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		if engine != nil {
			_ = engine.Close()
		}
		return nil, err
	}
	if engine == nil {
		return nil, newError("connect", ErrInvalidConfig, errors.New("docker engine is required"))
	}
	return newAdapter(ctx, cfg, engine)
}

func newAdapter(ctx context.Context, cfg Config, engine Engine) (*Adapter, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	pingCtx, cancel := context.WithTimeout(ctx, cfg.RequestTimeout)
	defer cancel()

	_, err := engine.Ping(pingCtx, client.PingOptions{NegotiateAPIVersion: true})
	if err != nil {
		classified := classifyError(pingCtx, "connect", ErrDaemonUnavailable, err)
		if closeErr := engine.Close(); closeErr != nil {
			return nil, errors.Join(classified, fmt.Errorf("close docker client: %w", closeErr))
		}
		return nil, classified
	}

	return &Adapter{
		engine: engine,
		cfg:    cfg,
	}, nil
}

// Close releases the underlying Docker SDK client resources. Close is
// idempotent and safe to call multiple times.
func (a *Adapter) Close() error {
	if a == nil || a.engine == nil {
		return nil
	}
	a.closeOnce.Do(func() {
		a.closed.Store(true)
		if err := a.engine.Close(); err != nil {
			a.closeErr = fmt.Errorf("close docker client: %w", err)
		}
	})
	return a.closeErr
}

func (a *Adapter) ready(operation string) error {
	if a == nil || a.engine == nil || a.closed.Load() {
		return newError(operation, ErrAdapterUnavailable, ErrAdapterUnavailable)
	}
	return nil
}

func (a *Adapter) operationContext(parent context.Context, timeoutDuration time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, timeoutDuration)
}
