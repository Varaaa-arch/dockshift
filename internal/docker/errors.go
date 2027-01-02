package docker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// Error categories returned by the Docker Engine adapter. Every error
// returned from an adapter operation wraps one of these sentinels (or the
// validation sentinels below) inside *Error, preserving the underlying
// Docker SDK/context error for errors.Is/errors.As inspection.
var (
	ErrInvalidConfig                = errors.New("invalid docker adapter configuration")
	ErrInvalidRequest               = errors.New("invalid docker adapter request")
	ErrDaemonUnavailable            = errors.New("docker daemon unavailable")
	ErrImageNotFound                = errors.New("docker image not found")
	ErrRegistryAuthenticationFailed = errors.New("docker registry authentication failed")
	ErrImagePullFailed              = errors.New("docker image pull failed")
	ErrContainerNotFound            = errors.New("docker container not found")
	ErrContainerAlreadyExists       = errors.New("docker container already exists")
	ErrContainerNotOwned            = errors.New("docker container is not owned by DockShift")
	ErrContainerConfigMismatch      = errors.New("docker container configuration mismatch")
	ErrContainerCreateFailed        = errors.New("docker container create failed")
	ErrContainerStartFailed         = errors.New("docker container start failed")
	ErrContainerInspectFailed       = errors.New("docker container inspect failed")
	ErrContainerStopFailed          = errors.New("docker container stop failed")
	ErrContainerRemoveFailed        = errors.New("docker container remove failed")
	ErrContainerLogsFailed          = errors.New("docker container logs failed")
	ErrOperationTimeout             = errors.New("docker operation timed out")
	ErrOperationCanceled            = errors.New("docker operation canceled")
	ErrAdapterUnavailable           = errors.New("docker adapter is not initialized")
)

// Error wraps a Docker adapter failure with its category, operation, and
// underlying error. Error deliberately does not include registry
// credentials, auth headers, or container environment values.
type Error struct {
	Operation string
	Category  error
	Err       error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}

	var b strings.Builder
	b.WriteString("docker")
	if e.Operation != "" {
		b.WriteByte(' ')
		b.WriteString(e.Operation)
	}
	if e.Category != nil {
		b.WriteString(": ")
		b.WriteString(e.Category.Error())
	}
	if e.Err != nil && !errors.Is(e.Err, e.Category) {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	return b.String()
}

// Unwrap exposes the underlying Docker SDK or context error.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Is allows errors.Is(err, ErrCategory) to match the category while the
// underlying error remains reachable through Unwrap.
func (e *Error) Is(target error) bool {
	if e == nil || target == nil || e.Category == nil {
		return false
	}
	return errors.Is(e.Category, target)
}

func newError(operation string, category error, err error) *Error {
	return &Error{
		Operation: operation,
		Category:  category,
		Err:       err,
	}
}

func invalidRequest(operation, format string, args ...any) error {
	return newError(operation, ErrInvalidRequest, fmt.Errorf(format, args...))
}

// classifyError maps SDK errors to the adapter's public categories while
// preserving the underlying error chain. Context timeout/cancellation and
// daemon connectivity take precedence over operation-specific errors.
func classifyError(ctx context.Context, operation string, fallback error, err error) error {
	if err == nil {
		return nil
	}

	if category, cause, ok := contextFailure(ctx, err); ok {
		return newError(operation, category, cause)
	}

	if daemonUnavailable(err) {
		return newError(operation, ErrDaemonUnavailable, err)
	}

	category := fallback
	switch operation {
	case "pull":
		category = classifyPullFailure(err)
	case "create":
		switch {
		case cerrdefs.IsConflict(err) || cerrdefs.IsAlreadyExists(err):
			category = ErrContainerAlreadyExists
		case cerrdefs.IsNotFound(err):
			category = ErrImageNotFound
		default:
			category = ErrContainerCreateFailed
		}
	case "inspect":
		if cerrdefs.IsNotFound(err) {
			category = ErrContainerNotFound
		} else {
			category = ErrContainerInspectFailed
		}
	case "start":
		if cerrdefs.IsNotFound(err) {
			category = ErrContainerNotFound
		} else {
			category = ErrContainerStartFailed
		}
	case "stop":
		if cerrdefs.IsNotFound(err) {
			category = ErrContainerNotFound
		} else {
			category = ErrContainerStopFailed
		}
	case "remove":
		if cerrdefs.IsNotFound(err) {
			category = ErrContainerNotFound
		} else {
			category = ErrContainerRemoveFailed
		}
	case "logs":
		if cerrdefs.IsNotFound(err) {
			category = ErrContainerNotFound
		} else {
			category = ErrContainerLogsFailed
		}
	case "connect":
		category = ErrDaemonUnavailable
	}
	if category == nil {
		category = ErrDaemonUnavailable
	}
	return newError(operation, category, err)
}

func contextFailure(ctx context.Context, err error) (category error, cause error, ok bool) {
	if ctx != nil {
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			return ErrOperationCanceled, joinContextError(err, ctx.Err()), true
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return ErrOperationTimeout, joinContextError(err, ctx.Err()), true
		}
	}
	if errors.Is(err, context.Canceled) {
		return ErrOperationCanceled, err, true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrOperationTimeout, err, true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ErrOperationTimeout, err, true
	}
	return nil, nil, false
}

func joinContextError(err, ctxErr error) error {
	if err == nil {
		return ctxErr
	}
	if errors.Is(err, ctxErr) {
		return err
	}
	return errors.Join(err, ctxErr)
}

func daemonUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if client.IsErrConnectionFailed(err) {
		return true
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && !opErr.Timeout() {
		return true
	}
	return false
}

func classifyPullFailure(err error) error {
	if cerrdefs.IsUnauthorized(err) || cerrdefs.IsPermissionDenied(err) {
		return ErrRegistryAuthenticationFailed
	}
	if cerrdefs.IsNotFound(err) {
		return ErrImageNotFound
	}

	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "unauthorized"),
		strings.Contains(message, "authentication required"),
		strings.Contains(message, "pull access denied"),
		strings.Contains(message, "access denied"),
		strings.Contains(message, "login required"),
		strings.Contains(message, "authentication"),
		strings.Contains(message, "incorrect username or password"),
		strings.Contains(message, "invalid username or password"),
		strings.Contains(message, "denied"):
		return ErrRegistryAuthenticationFailed
	case strings.Contains(message, "manifest unknown"),
		strings.Contains(message, "not found"),
		strings.Contains(message, "repository does not exist"),
		strings.Contains(message, "no such image"):
		return ErrImageNotFound
	default:
		return ErrImagePullFailed
	}
}
