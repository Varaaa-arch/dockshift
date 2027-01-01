package docker

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

func TestNewWithEnginePingsAndNegotiatesVersion(t *testing.T) {
	engine := &fakeEngine{}
	cfg := Config{
		Host:           "http://127.0.0.1:2375",
		RequestTimeout: time.Second,
		PullTimeout:    2 * time.Second,
	}
	adapter, err := NewWithEngine(context.Background(), cfg, engine)
	if err != nil {
		t.Fatalf("NewWithEngine() error = %v", err)
	}
	if engine.Count("Ping") != 1 {
		t.Fatalf("Ping calls = %d, want 1", engine.Count("Ping"))
	}
	if !engine.lastPingOptions.NegotiateAPIVersion {
		t.Fatal("Ping did not request API version negotiation")
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	if engine.ClosedCount() != 1 {
		t.Fatalf("Close calls = %d, want 1", engine.ClosedCount())
	}
}

func TestNewWithEngineRejectsNilEngine(t *testing.T) {
	_, err := NewWithEngine(context.Background(), Config{}, nil)
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("errors.Is(err, ErrInvalidConfig) = false; err = %v", err)
	}
}

func TestNewWithEngineInvalidConfigClosesEngine(t *testing.T) {
	engine := &fakeEngine{}
	_, err := NewWithEngine(
		context.Background(),
		Config{Host: "tcp://user:secret@127.0.0.1:2375"},
		engine,
	)
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("errors.Is(err, ErrInvalidConfig) = false; err = %v", err)
	}
	if engine.ClosedCount() != 1 {
		t.Fatalf("Close calls = %d, want 1", engine.ClosedCount())
	}
}

func TestNewWithEngineDaemonUnavailableClosesEngine(t *testing.T) {
	engine := &fakeEngine{
		pingFn: func(context.Context, client.PingOptions) (client.PingResult, error) {
			return client.PingResult{}, &net.OpError{
				Op:  "dial",
				Net: "tcp",
				Err: errors.New("connection refused"),
			}
		},
	}
	_, err := NewWithEngine(context.Background(), Config{}, engine)
	if !errors.Is(err, ErrDaemonUnavailable) {
		t.Fatalf("errors.Is(err, ErrDaemonUnavailable) = false; err = %v", err)
	}
	if engine.ClosedCount() != 1 {
		t.Fatalf("Close calls on failed init = %d, want 1", engine.ClosedCount())
	}
}

func TestNewWithEnginePingCanceled(t *testing.T) {
	engine := &fakeEngine{
		pingFn: func(ctx context.Context, _ client.PingOptions) (client.PingResult, error) {
			return client.PingResult{}, ctx.Err()
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := NewWithEngine(ctx, Config{}, engine)
	if !errors.Is(err, ErrOperationCanceled) {
		t.Fatalf("errors.Is(err, ErrOperationCanceled) = false; err = %v", err)
	}
	if engine.ClosedCount() != 1 {
		t.Fatalf("Close calls on canceled init = %d, want 1", engine.ClosedCount())
	}
}

func TestNewWithEnginePingTimeout(t *testing.T) {
	engine := &fakeEngine{
		pingFn: func(ctx context.Context, _ client.PingOptions) (client.PingResult, error) {
			<-ctx.Done()
			return client.PingResult{}, ctx.Err()
		},
	}
	_, err := NewWithEngine(
		context.Background(),
		Config{RequestTimeout: 20 * time.Millisecond},
		engine,
	)
	if !errors.Is(err, ErrOperationTimeout) {
		t.Fatalf("errors.Is(err, ErrOperationTimeout) = false; err = %v", err)
	}
	if engine.ClosedCount() != 1 {
		t.Fatalf("Close calls on timed out init = %d, want 1", engine.ClosedCount())
	}
}

func TestNewWithEnginePingErrorPreservesUnderlying(t *testing.T) {
	cause := cerrdefs.ErrUnavailable.WithMessage("daemon starting")
	engine := &fakeEngine{
		pingFn: func(context.Context, client.PingOptions) (client.PingResult, error) {
			return client.PingResult{}, cause
		},
	}
	_, err := NewWithEngine(context.Background(), Config{}, engine)
	if !errors.Is(err, ErrDaemonUnavailable) {
		t.Fatalf("errors.Is(err, ErrDaemonUnavailable) = false; err = %v", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("underlying error not preserved: %v", err)
	}
}

func TestAdapterCloseError(t *testing.T) {
	closeErr := errors.New("close failed")
	engine := &fakeEngine{closeFn: func() error { return closeErr }}
	adapter, err := NewWithEngine(context.Background(), Config{}, engine)
	if err != nil {
		t.Fatalf("NewWithEngine() error = %v", err)
	}
	first := adapter.Close()
	if !errors.Is(first, closeErr) {
		t.Fatalf("Close() error = %v, want wrapping %v", first, closeErr)
	}
	second := adapter.Close()
	if !errors.Is(second, closeErr) {
		t.Fatalf("second Close() error = %v, want wrapping %v", second, closeErr)
	}
	if engine.ClosedCount() != 1 {
		t.Fatalf("Close calls = %d, want 1", engine.ClosedCount())
	}
}

func TestAdapterClosedAndNilRejectOperations(t *testing.T) {
	engine := &fakeEngine{}
	adapter, err := NewWithEngine(context.Background(), Config{}, engine)
	if err != nil {
		t.Fatalf("NewWithEngine() error = %v", err)
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	identity := ContainerIdentity{ProjectID: "proj", DeploymentID: "dep"}
	if err := adapter.PullImage(context.Background(), PullImageRequest{Image: "nginx:1.25"}); !errors.Is(err, ErrAdapterUnavailable) {
		t.Errorf("PullImage after close error = %v", err)
	}
	if _, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{
		Identity: identity,
		Image:    "nginx:1.25",
	}); !errors.Is(err, ErrAdapterUnavailable) {
		t.Errorf("CreateContainer after close error = %v", err)
	}
	if _, err := adapter.InspectContainer(context.Background(), "cid"); !errors.Is(err, ErrAdapterUnavailable) {
		t.Errorf("InspectContainer after close error = %v", err)
	}
	if err := adapter.StartContainer(context.Background(), "cid"); !errors.Is(err, ErrAdapterUnavailable) {
		t.Errorf("StartContainer after close error = %v", err)
	}
	if err := adapter.StopContainer(context.Background(), "cid", nil); !errors.Is(err, ErrAdapterUnavailable) {
		t.Errorf("StopContainer after close error = %v", err)
	}
	if err := adapter.RemoveContainer(context.Background(), "cid"); !errors.Is(err, ErrAdapterUnavailable) {
		t.Errorf("RemoveContainer after close error = %v", err)
	}
	if _, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"}); !errors.Is(err, ErrAdapterUnavailable) {
		t.Errorf("ContainerLogs after close error = %v", err)
	}

	var nilAdapter *Adapter
	if err := nilAdapter.Close(); err != nil {
		t.Errorf("nil Adapter.Close() error = %v", err)
	}
	if _, err := nilAdapter.InspectContainer(context.Background(), "cid"); !errors.Is(err, ErrAdapterUnavailable) {
		t.Errorf("nil Adapter.InspectContainer error = %v", err)
	}
}

func TestOperationContextTimeoutAndCancellation(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(ctx context.Context, _ string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				<-ctx.Done()
				return client.ContainerInspectResult{}, ctx.Err()
			},
		}
		adapter := newTestAdapter(t, engine, Config{RequestTimeout: 25 * time.Millisecond})
		_, err := adapter.InspectContainer(context.Background(), "cid")
		if !errors.Is(err, ErrOperationTimeout) {
			t.Fatalf("errors.Is(err, ErrOperationTimeout) = false; err = %v", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("underlying deadline error not preserved: %v", err)
		}
	})

	t.Run("cancellation", func(t *testing.T) {
		started := make(chan struct{})
		engine := &fakeEngine{
			inspectFn: func(ctx context.Context, _ string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				close(started)
				<-ctx.Done()
				return client.ContainerInspectResult{}, ctx.Err()
			},
		}
		adapter := newTestAdapter(t, engine, Config{RequestTimeout: time.Second})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-started
			cancel()
		}()
		_, err := adapter.InspectContainer(ctx, "cid")
		if !errors.Is(err, ErrOperationCanceled) {
			t.Fatalf("errors.Is(err, ErrOperationCanceled) = false; err = %v", err)
		}
	})
}
