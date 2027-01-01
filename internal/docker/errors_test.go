package docker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
)

func TestErrorInterfaceAndUnwrap(t *testing.T) {
	cause := errors.New("underlying")
	err := newError("pull", ErrImagePullFailed, cause)
	if !errors.Is(err, ErrImagePullFailed) {
		t.Fatal("errors.Is did not match category")
	}
	if !errors.Is(err, cause) {
		t.Fatal("errors.Is did not reach underlying error")
	}
	var target *Error
	if !errors.As(err, &target) {
		t.Fatal("errors.As did not match *Error")
	}
	if target.Operation != "pull" || target.Err != cause {
		t.Fatalf("unexpected *Error fields: %+v", target)
	}
	if got := err.Error(); got != "docker pull: docker image pull failed: underlying" {
		t.Fatalf("Error() = %q", got)
	}

	same := newError("pull", ErrImagePullFailed, ErrImagePullFailed)
	if got := same.Error(); got != "docker pull: docker image pull failed" {
		t.Fatalf("duplicate category Error() = %q", got)
	}

	var nilErr *Error
	if nilErr.Error() != "<nil>" || nilErr.Unwrap() != nil || nilErr.Is(ErrImagePullFailed) {
		t.Fatal("nil *Error behavior is inconsistent")
	}
	nilCause := newError("", nil, nil)
	if nilCause.Is(ErrImagePullFailed) {
		t.Fatal("nil category matched sentinel")
	}
}

func TestClassifyErrorContext(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name     string
		ctx      context.Context
		err      error
		category error
	}{
		{
			name:     "ctx canceled",
			ctx:      canceledCtx,
			err:      errors.New("transport failed"),
			category: ErrOperationCanceled,
		},
		{
			name:     "err canceled",
			ctx:      context.Background(),
			err:      context.Canceled,
			category: ErrOperationCanceled,
		},
		{
			name:     "ctx deadline",
			ctx:      expiredContext(t),
			err:      errors.New("transport failed"),
			category: ErrOperationTimeout,
		},
		{
			name:     "err deadline",
			ctx:      context.Background(),
			err:      context.DeadlineExceeded,
			category: ErrOperationTimeout,
		},
		{
			name: "net timeout",
			ctx:  context.Background(),
			err: &net.OpError{
				Op:  "dial",
				Net: "tcp",
				Err: timeoutError{},
			},
			category: ErrOperationTimeout,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := classifyError(tt.ctx, "inspect", ErrContainerInspectFailed, tt.err)
			if !errors.Is(err, tt.category) {
				t.Fatalf("classifyError() = %v, want category %v", err, tt.category)
			}
			if !errors.Is(err, tt.err) {
				t.Fatalf("underlying error not preserved: %v", err)
			}
		})
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func expiredContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	t.Cleanup(cancel)
	<-ctx.Done()
	return ctx
}

func TestClassifyErrorDaemonUnavailable(t *testing.T) {
	causes := []error{
		&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		&net.DNSError{Err: "no such host", Name: "docker.invalid"},
		os.ErrNotExist,
		os.ErrPermission,
	}
	for i, cause := range causes {
		t.Run(fmt.Sprintf("cause_%d", i), func(t *testing.T) {
			err := classifyError(context.Background(), "create", ErrContainerCreateFailed, cause)
			if !errors.Is(err, ErrDaemonUnavailable) {
				t.Fatalf("classifyError() = %v, want ErrDaemonUnavailable", err)
			}
			if !errors.Is(err, cause) {
				t.Fatalf("underlying error not preserved: %v", err)
			}
		})
	}
}

func TestClassifyErrorOperationCategories(t *testing.T) {
	tests := []struct {
		name      string
		operation string
		fallback  error
		err       error
		category  error
	}{
		{"create conflict", "create", ErrContainerCreateFailed, cerrdefs.ErrConflict, ErrContainerAlreadyExists},
		{"create no image", "create", ErrContainerCreateFailed, cerrdefs.ErrNotFound, ErrImageNotFound},
		{"create generic", "create", ErrContainerCreateFailed, errors.New("bad"), ErrContainerCreateFailed},
		{"inspect not found", "inspect", ErrContainerInspectFailed, cerrdefs.ErrNotFound, ErrContainerNotFound},
		{"inspect generic", "inspect", ErrContainerInspectFailed, errors.New("bad"), ErrContainerInspectFailed},
		{"start not found", "start", ErrContainerStartFailed, cerrdefs.ErrNotFound, ErrContainerNotFound},
		{"start generic", "start", ErrContainerStartFailed, errors.New("bad"), ErrContainerStartFailed},
		{"stop not found", "stop", ErrContainerStopFailed, cerrdefs.ErrNotFound, ErrContainerNotFound},
		{"stop generic", "stop", ErrContainerStopFailed, errors.New("bad"), ErrContainerStopFailed},
		{"remove not found", "remove", ErrContainerRemoveFailed, cerrdefs.ErrNotFound, ErrContainerNotFound},
		{"remove generic", "remove", ErrContainerRemoveFailed, errors.New("bad"), ErrContainerRemoveFailed},
		{"logs not found", "logs", ErrContainerLogsFailed, cerrdefs.ErrNotFound, ErrContainerNotFound},
		{"logs generic", "logs", ErrContainerLogsFailed, errors.New("bad"), ErrContainerLogsFailed},
		{"pull auth", "pull", ErrImagePullFailed, cerrdefs.ErrUnauthenticated, ErrRegistryAuthenticationFailed},
		{"pull not found", "pull", ErrImagePullFailed, cerrdefs.ErrNotFound, ErrImageNotFound},
		{"pull generic", "pull", ErrImagePullFailed, errors.New("bad"), ErrImagePullFailed},
		{"connect fallback", "connect", ErrDaemonUnavailable, errors.New("bad"), ErrDaemonUnavailable},
		{"nil fallback", "unknown", nil, errors.New("bad"), ErrDaemonUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := classifyError(context.Background(), tt.operation, tt.fallback, tt.err)
			if !errors.Is(err, tt.category) {
				t.Fatalf("classifyError() = %v, want category %v", err, tt.category)
			}
			if !errors.Is(err, tt.err) {
				t.Fatalf("underlying error not preserved: %v", err)
			}
		})
	}
	if got := classifyError(context.Background(), "inspect", ErrContainerInspectFailed, nil); got != nil {
		t.Fatalf("classifyError(nil) = %v, want nil", got)
	}
}
