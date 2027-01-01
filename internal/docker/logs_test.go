package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

func logFrame(streamType byte, payload string) []byte {
	frame := make([]byte, 8+len(payload))
	frame[0] = streamType
	binary.BigEndian.PutUint32(frame[4:8], uint32(len(payload)))
	copy(frame[8:], payload)
	return frame
}

type fakeLogStream struct {
	reader io.Reader

	onRead   func()
	once     sync.Once
	blocking bool

	closed     chan struct{}
	closeOnce  sync.Once
	closeErr   error
	closeCalls atomic.Int32
}

func newFakeLogStream(data []byte) *fakeLogStream {
	return &fakeLogStream{
		reader: bytes.NewReader(data),
		closed: make(chan struct{}),
	}
}

func newBlockingLogStream(onRead func()) *fakeLogStream {
	return &fakeLogStream{
		blocking: true,
		onRead:   onRead,
		closed:   make(chan struct{}),
	}
}

func (s *fakeLogStream) Read(p []byte) (int, error) {
	if s.onRead != nil {
		s.once.Do(s.onRead)
	}
	if s.blocking {
		<-s.closed
		return 0, io.ErrClosedPipe
	}
	return s.reader.Read(p)
}

func (s *fakeLogStream) Close() error {
	s.closeCalls.Add(1)
	s.closeOnce.Do(func() { close(s.closed) })
	return s.closeErr
}

func TestContainerLogsStdoutStderr(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	data := append(logFrame(1, "hello stdout\n"), logFrame(2, "hello stderr\n")...)
	stream := newFakeLogStream(data)
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return ownedInspectResult(identity, "cid-logs"), nil
		},
		logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
			return stream, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})

	result, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{
		ContainerID: "cid",
		Tail:        "10",
		Timestamps:  true,
		Follow:      true,
	})
	if err != nil {
		t.Fatalf("ContainerLogs() error = %v", err)
	}
	if result.Stdout != "hello stdout\n" {
		t.Errorf("Stdout = %q", result.Stdout)
	}
	if result.Stderr != "hello stderr\n" {
		t.Errorf("Stderr = %q", result.Stderr)
	}
	if result.StdoutTruncated || result.StderrTruncated {
		t.Errorf("unexpected truncation: %+v", result)
	}
	if engine.lastLogsID != "cid-logs" {
		t.Errorf("logs id = %q, want cid-logs", engine.lastLogsID)
	}
	opts := engine.lastLogsOptions
	if !opts.ShowStdout || !opts.ShowStderr || opts.Tail != "10" || !opts.Timestamps || !opts.Follow {
		t.Errorf("logs options = %+v", opts)
	}
	if stream.closeCalls.Load() != 1 {
		t.Errorf("Close calls = %d, want 1", stream.closeCalls.Load())
	}
}

func TestContainerLogsStreamSelection(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	data := append(logFrame(1, "out"), logFrame(2, "err")...)

	t.Run("stdout only", func(t *testing.T) {
		stream := newFakeLogStream(data)
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		result, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{
			ContainerID: "cid",
			ShowStdout:  true,
		})
		if err != nil {
			t.Fatalf("ContainerLogs() error = %v", err)
		}
		if result.Stdout != "out" || result.Stderr != "" {
			t.Errorf("result = %+v", result)
		}
		if !engine.lastLogsOptions.ShowStdout || engine.lastLogsOptions.ShowStderr {
			t.Errorf("options = %+v", engine.lastLogsOptions)
		}
	})

	t.Run("stderr only", func(t *testing.T) {
		stream := newFakeLogStream(data)
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		result, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{
			ContainerID: "cid",
			ShowStderr:  true,
		})
		if err != nil {
			t.Fatalf("ContainerLogs() error = %v", err)
		}
		if result.Stdout != "" || result.Stderr != "err" {
			t.Errorf("result = %+v", result)
		}
		if engine.lastLogsOptions.ShowStdout || !engine.lastLogsOptions.ShowStderr {
			t.Errorf("options = %+v", engine.lastLogsOptions)
		}
	})
}

func TestContainerLogsTTYRawStream(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	stream := newFakeLogStream([]byte("raw tty output\n"))
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return client.ContainerInspectResult{
				Container: ownedInspect(identity, "cid-tty", nil, true),
			}, nil
		},
		logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
			return stream, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	result, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid-tty"})
	if err != nil {
		t.Fatalf("ContainerLogs() error = %v", err)
	}
	if result.Stdout != "raw tty output\n" || result.Stderr != "" {
		t.Errorf("result = %+v", result)
	}
}

func TestContainerLogsValidationBeforeDockerAPI(t *testing.T) {
	tests := []struct {
		name    string
		request ContainerLogsRequest
	}{
		{"empty container", ContainerLogsRequest{}},
		{"invalid container", ContainerLogsRequest{ContainerID: "bad/container"}},
		{"invalid tail", ContainerLogsRequest{ContainerID: "cid", Tail: "ten"}},
		{"negative tail", ContainerLogsRequest{ContainerID: "cid", Tail: "-1"}},
		{"negative max bytes", ContainerLogsRequest{ContainerID: "cid", MaxBytes: -1}},
		{"oversized max bytes", ContainerLogsRequest{ContainerID: "cid", MaxBytes: MaxLogBytes + 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := &fakeEngine{}
			adapter := newTestAdapter(t, engine, Config{})
			engine.ResetCalls()
			_, err := adapter.ContainerLogs(context.Background(), tt.request)
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("ContainerLogs() error = %v, want ErrInvalidRequest", err)
			}
			if calls := engine.Calls(); len(calls) != 0 {
				t.Fatalf("Docker API called for invalid request: %v", calls)
			}
		})
	}
}

func TestContainerLogsBoundedMemoryAndTruncation(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	largeOut := strings.Repeat("o", 256)
	largeErr := strings.Repeat("e", 128)
	data := append(logFrame(1, largeOut), logFrame(2, largeErr)...)
	stream := newFakeLogStream(data)
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return ownedInspectResult(identity, "cid"), nil
		},
		logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
			return stream, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	result, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{
		ContainerID: "cid",
		MaxBytes:    32,
	})
	if err != nil {
		t.Fatalf("ContainerLogs() error = %v", err)
	}
	if len(result.Stdout) != 32 || !result.StdoutTruncated || result.Stdout != strings.Repeat("o", 32) {
		t.Errorf("bounded stdout = len %d truncated=%v", len(result.Stdout), result.StdoutTruncated)
	}
	if len(result.Stderr) != 32 || !result.StderrTruncated || result.Stderr != strings.Repeat("e", 32) {
		t.Errorf("bounded stderr = len %d truncated=%v", len(result.Stderr), result.StderrTruncated)
	}
	if stream.closeCalls.Load() != 1 {
		t.Errorf("Close calls = %d, want 1", stream.closeCalls.Load())
	}
}

type eofOnLastReadReader struct {
	data []byte
}

func (r *eofOnLastReadReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, io.EOF
	}
	return n, nil
}

func TestContainerLogsHandlesDataAndEOFInSameRead(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	payload := append(logFrame(1, "out"), logFrame(2, "err")...)
	started := make(chan struct{})
	stream := &fakeLogStream{
		reader: &eofOnLastReadReader{data: payload},
		closed: make(chan struct{}),
		onRead: func() { close(started) },
	}
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return ownedInspectResult(identity, "cid"), nil
		},
		logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
			return stream, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	result, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"})
	if err != nil {
		t.Fatalf("ContainerLogs() error = %v", err)
	}
	if result.Stdout != "out" || result.Stderr != "err" {
		t.Fatalf("result = %+v, want stdout=out stderr=err", result)
	}
}

func TestContainerLogsDefaultBoundAllowsZeroWrite(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	stream := newFakeLogStream(logFrame(1, "data"))
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return ownedInspectResult(identity, "cid"), nil
		},
		logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
			return stream, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	result, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{
		ContainerID: "cid",
		MaxBytes:    4,
	})
	if err != nil {
		t.Fatalf("ContainerLogs() error = %v", err)
	}
	if result.Stdout != "data" || result.StdoutTruncated {
		t.Fatalf("result = %+v", result)
	}
}

func TestContainerLogsFailures(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}

	t.Run("missing container", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{}, cerrdefs.ErrNotFound
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"})
		if !errors.Is(err, ErrContainerNotFound) {
			t.Fatalf("error = %v, want ErrContainerNotFound", err)
		}
		if engine.Count("ContainerLogs") != 0 {
			t.Fatal("ContainerLogs called for missing container")
		}
	})

	t.Run("non-owned container", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"})
		if !errors.Is(err, ErrContainerNotOwned) {
			t.Fatalf("error = %v, want ErrContainerNotOwned", err)
		}
		if engine.Count("ContainerLogs") != 0 {
			t.Fatal("ContainerLogs called for non-owned container")
		}
	})

	t.Run("logs API error", func(t *testing.T) {
		cause := errors.New("archive access failed")
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return nil, cause
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"})
		if !errors.Is(err, ErrContainerLogsFailed) || !errors.Is(err, cause) {
			t.Fatalf("error = %v, want ErrContainerLogsFailed wrapping cause", err)
		}
	})

	t.Run("nil stream", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return nil, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"})
		if !errors.Is(err, ErrContainerLogsFailed) {
			t.Fatalf("error = %v, want ErrContainerLogsFailed", err)
		}
	})

	t.Run("truncated frame", func(t *testing.T) {
		frame := logFrame(1, "hello")
		stream := newFakeLogStream(frame[:len(frame)-2])
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"})
		if !errors.Is(err, ErrContainerLogsFailed) {
			t.Fatalf("error = %v, want ErrContainerLogsFailed", err)
		}
		if stream.closeCalls.Load() != 1 {
			t.Errorf("Close calls = %d, want 1", stream.closeCalls.Load())
		}
	})

	t.Run("truncated header", func(t *testing.T) {
		stream := newFakeLogStream([]byte{1, 0, 0})
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if _, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"}); !errors.Is(err, ErrContainerLogsFailed) {
			t.Fatalf("error = %v, want ErrContainerLogsFailed", err)
		}
	})

	t.Run("unknown stream type", func(t *testing.T) {
		stream := newFakeLogStream(logFrame(7, "mystery"))
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if _, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"}); !errors.Is(err, ErrContainerLogsFailed) {
			t.Fatalf("error = %v, want ErrContainerLogsFailed", err)
		}
	})

	t.Run("system error frame", func(t *testing.T) {
		stream := newFakeLogStream(logFrame(3, "daemon failed to read log"))
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"})
		if !errors.Is(err, ErrContainerLogsFailed) {
			t.Fatalf("error = %v, want ErrContainerLogsFailed", err)
		}
		if !strings.Contains(err.Error(), "daemon failed to read log") {
			t.Errorf("error = %v, want daemon message", err)
		}
	})

	t.Run("close error", func(t *testing.T) {
		cause := errors.New("close failed")
		stream := newFakeLogStream(logFrame(1, "ok"))
		stream.closeErr = cause
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"})
		if !errors.Is(err, ErrContainerLogsFailed) || !errors.Is(err, cause) {
			t.Fatalf("error = %v, want ErrContainerLogsFailed wrapping close error", err)
		}
	})
}

type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestStreamContainerLogsWritesSeparatelyAndHandlesWriterError(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	data := append(logFrame(1, "out-data"), logFrame(2, "err-data")...)

	t.Run("writes", func(t *testing.T) {
		stream := newFakeLogStream(data)
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		var stdout, stderr bytes.Buffer
		err := adapter.StreamContainerLogs(
			context.Background(),
			ContainerLogsRequest{ContainerID: "cid"},
			&stdout,
			&stderr,
		)
		if err != nil {
			t.Fatalf("StreamContainerLogs() error = %v", err)
		}
		if stdout.String() != "out-data" || stderr.String() != "err-data" {
			t.Errorf("stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
	})

	t.Run("writer error", func(t *testing.T) {
		writeErr := errors.New("writer broken")
		stream := newFakeLogStream(data)
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		err := adapter.StreamContainerLogs(
			context.Background(),
			ContainerLogsRequest{ContainerID: "cid"},
			failingWriter{err: writeErr},
			nil,
		)
		if !errors.Is(err, ErrContainerLogsFailed) || !errors.Is(err, writeErr) {
			t.Fatalf("error = %v, want ErrContainerLogsFailed wrapping writer error", err)
		}
		if stream.closeCalls.Load() != 1 {
			t.Errorf("Close calls = %d, want 1", stream.closeCalls.Load())
		}
	})

	t.Run("nil writers discard", func(t *testing.T) {
		stream := newFakeLogStream(data)
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
				return stream, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.StreamContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"}, nil, nil); err != nil {
			t.Fatalf("StreamContainerLogs() error = %v", err)
		}
	})
}

func TestStreamContainerLogsCancellation(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	started := make(chan struct{})
	stream := newBlockingLogStream(func() { close(started) })
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return ownedInspectResult(identity, "cid"), nil
		},
		logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
			return stream, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{RequestTimeout: time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	result := make(chan error, 1)
	go func() {
		result <- adapter.StreamContainerLogs(ctx, ContainerLogsRequest{ContainerID: "cid"}, io.Discard, io.Discard)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("log read did not start")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, ErrOperationCanceled) {
			t.Fatalf("StreamContainerLogs() error = %v, want ErrOperationCanceled", err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("context cancellation not preserved: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StreamContainerLogs did not return after cancellation")
	}
	if stream.closeCalls.Load() != 1 {
		t.Fatalf("Close calls = %d, want 1", stream.closeCalls.Load())
	}
}

func TestStreamContainerLogsTimeout(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	started := make(chan struct{})
	stream := newBlockingLogStream(func() { close(started) })
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return ownedInspectResult(identity, "cid"), nil
		},
		logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
			return stream, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{RequestTimeout: 25 * time.Millisecond})
	err := adapter.StreamContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"}, io.Discard, io.Discard)
	if !errors.Is(err, ErrOperationTimeout) {
		t.Fatalf("StreamContainerLogs() error = %v, want ErrOperationTimeout", err)
	}
	if stream.closeCalls.Load() != 1 {
		t.Fatalf("Close calls = %d, want 1", stream.closeCalls.Load())
	}
}

func TestContainerLogsDoesNotExposeContainerEnv(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	stream := newFakeLogStream(logFrame(1, "safe log"))
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return ownedInspectResult(identity, "cid"), nil
		},
		logsFn: func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
			return stream, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	result, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "cid"})
	if err != nil {
		t.Fatalf("ContainerLogs() error = %v", err)
	}
	if strings.Contains(result.Stdout, "do-not-log") || strings.Contains(result.Stderr, "do-not-log") {
		t.Fatal("logs result leaked container environment")
	}
}
