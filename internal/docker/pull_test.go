package docker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/client"
)

func TestPullImageSuccessWithAuth(t *testing.T) {
	response := &fakePullResponse{}
	engine := &fakeEngine{
		pullFn: func(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error) {
			return response, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})

	auth := &RegistryAuth{
		Username:      "robot",
		Password:      "super-secret-password",
		ServerAddress: "registry.example.com",
		IdentityToken: "secret-identity-token",
		RegistryToken: "secret-registry-token",
	}
	err := adapter.PullImage(context.Background(), PullImageRequest{
		Image: "registry.example.com/team/app:1.2.3",
		Auth:  auth,
	})
	if err != nil {
		t.Fatalf("PullImage() error = %v", err)
	}

	if engine.lastPullRef != "registry.example.com/team/app:1.2.3" {
		t.Errorf("pulled ref = %q", engine.lastPullRef)
	}
	if engine.lastPullOptions.RegistryAuth == "" {
		t.Fatal("RegistryAuth was not sent")
	}
	decoded, err := authconfig.Decode(engine.lastPullOptions.RegistryAuth)
	if err != nil {
		t.Fatalf("decode registry auth: %v", err)
	}
	if decoded.Username != auth.Username ||
		decoded.Password != auth.Password ||
		decoded.ServerAddress != auth.ServerAddress ||
		decoded.IdentityToken != auth.IdentityToken ||
		decoded.RegistryToken != auth.RegistryToken {
		t.Fatalf("decoded auth = %+v, want fields from request", decoded)
	}
	if response.waitCalls.Load() != 1 {
		t.Errorf("Wait calls = %d, want 1", response.waitCalls.Load())
	}
	if response.closeCalls.Load() != 1 {
		t.Errorf("Close calls = %d, want 1", response.closeCalls.Load())
	}
}

func TestPullImageWithoutAuth(t *testing.T) {
	response := &fakePullResponse{}
	engine := &fakeEngine{
		pullFn: func(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error) {
			return response, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	if err := adapter.PullImage(context.Background(), PullImageRequest{Image: "nginx:1.25"}); err != nil {
		t.Fatalf("PullImage() error = %v", err)
	}
	if engine.lastPullOptions.RegistryAuth != "" {
		t.Errorf("RegistryAuth = %q, want empty", engine.lastPullOptions.RegistryAuth)
	}
}

func TestPullImageValidationBeforeDockerAPI(t *testing.T) {
	tests := []struct {
		name    string
		request PullImageRequest
	}{
		{name: "empty image", request: PullImageRequest{Image: ""}},
		{name: "invalid image whitespace", request: PullImageRequest{Image: "bad image"}},
		{name: "image URL", request: PullImageRequest{Image: "http://registry/app:1"}},
		{name: "invalid image uppercase repository", request: PullImageRequest{Image: "UPPER/Repo:1"}},
		{
			name: "empty auth",
			request: PullImageRequest{
				Image: "nginx:1.25",
				Auth:  &RegistryAuth{},
			},
		},
		{
			name: "auth control character",
			request: PullImageRequest{
				Image: "nginx:1.25",
				Auth:  &RegistryAuth{Username: "user", Password: "line\nbreak"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := &fakeEngine{}
			adapter := newTestAdapter(t, engine, Config{})
			err := adapter.PullImage(context.Background(), tt.request)
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("PullImage() error = %v, want ErrInvalidRequest", err)
			}
			if engine.Count("ImagePull") != 0 {
				t.Fatalf("ImagePull was called for invalid request: %v", engine.Calls())
			}
		})
	}
}

func TestPullImageRequestRedaction(t *testing.T) {
	auth := RegistryAuth{
		Username:      "robot",
		Password:      "super-secret-password",
		ServerAddress: "registry.example.com",
		IdentityToken: "secret-identity-token",
		RegistryToken: "secret-registry-token",
	}
	renderedValues := []string{
		auth.String(),
		fmt.Sprintf("%#v", auth),
		fmt.Sprintf("%v", auth),
		(PullImageRequest{Image: "nginx:1.25", Auth: &auth}).String(),
		fmt.Sprintf("%#v", PullImageRequest{Image: "nginx:1.25", Auth: &auth}),
	}
	for _, rendered := range renderedValues {
		for _, secret := range []string{
			auth.Password,
			auth.IdentityToken,
			auth.RegistryToken,
		} {
			if strings.Contains(rendered, secret) {
				t.Fatalf("rendered request leaked secret %q: %s", secret, rendered)
			}
		}
		if !strings.Contains(rendered, "REDACTED") {
			t.Fatalf("rendered request missing redaction marker: %s", rendered)
		}
	}
}

func TestPullImageFailuresAndClassification(t *testing.T) {
	tests := []struct {
		name     string
		callErr  error
		waitErr  error
		category error
		cause    error
	}{
		{
			name:     "call unauthorized",
			callErr:  cerrdefs.ErrUnauthenticated.WithMessage("unauthorized"),
			category: ErrRegistryAuthenticationFailed,
			cause:    cerrdefs.ErrUnauthenticated,
		},
		{
			name:     "call permission denied",
			callErr:  cerrdefs.ErrPermissionDenied.WithMessage("denied"),
			category: ErrRegistryAuthenticationFailed,
			cause:    cerrdefs.ErrPermissionDenied,
		},
		{
			name:     "wait unauthorized message",
			waitErr:  errors.New("unauthorized: authentication required"),
			category: ErrRegistryAuthenticationFailed,
			cause:    nil,
		},
		{
			name:     "wait pull access denied",
			waitErr:  errors.New("pull access denied for private/app"),
			category: ErrRegistryAuthenticationFailed,
		},
		{
			name:     "wait incorrect credentials",
			waitErr:  errors.New("incorrect username or password"),
			category: ErrRegistryAuthenticationFailed,
		},
		{
			name:     "not found errdefs",
			waitErr:  cerrdefs.ErrNotFound.WithMessage("No such image"),
			category: ErrImageNotFound,
			cause:    cerrdefs.ErrNotFound,
		},
		{
			name:     "manifest unknown",
			waitErr:  errors.New("manifest unknown"),
			category: ErrImageNotFound,
		},
		{
			name:     "generic failure",
			waitErr:  errors.New("unexpected EOF while reading layer"),
			category: ErrImagePullFailed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := &fakePullResponse{waitFn: func(context.Context) error { return tt.waitErr }}
			engine := &fakeEngine{
				pullFn: func(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error) {
					if tt.callErr != nil {
						return nil, tt.callErr
					}
					return response, nil
				},
			}
			adapter := newTestAdapter(t, engine, Config{})
			err := adapter.PullImage(context.Background(), PullImageRequest{Image: "private/app:1"})
			if !errors.Is(err, tt.category) {
				t.Fatalf("errors.Is(err, %v) = false; err = %v", tt.category, err)
			}
			if tt.cause != nil && !errors.Is(err, tt.cause) {
				t.Errorf("underlying cause %v not preserved: %v", tt.cause, err)
			}
			if tt.waitErr != nil {
				if !errors.Is(err, tt.waitErr) {
					t.Errorf("wait error not preserved: %v", err)
				}
				if response.closeCalls.Load() != 1 {
					t.Errorf("Close calls = %d, want 1", response.closeCalls.Load())
				}
			}
		})
	}
}

func TestPullImageClosesResponseOnCallError(t *testing.T) {
	response := &fakePullResponse{}
	callErr := errors.New("daemon failed")
	engine := &fakeEngine{
		pullFn: func(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error) {
			return response, callErr
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	err := adapter.PullImage(context.Background(), PullImageRequest{Image: "nginx:1.25"})
	if !errors.Is(err, ErrImagePullFailed) {
		t.Fatalf("PullImage() error = %v, want ErrImagePullFailed", err)
	}
	if !errors.Is(err, callErr) {
		t.Fatalf("call error not preserved: %v", err)
	}
	if response.closeCalls.Load() != 1 {
		t.Fatalf("Close calls = %d, want 1", response.closeCalls.Load())
	}
}

func TestPullImageNilResponse(t *testing.T) {
	engine := &fakeEngine{
		pullFn: func(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error) {
			return nil, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	err := adapter.PullImage(context.Background(), PullImageRequest{Image: "nginx:1.25"})
	if !errors.Is(err, ErrImagePullFailed) {
		t.Fatalf("PullImage() error = %v, want ErrImagePullFailed", err)
	}
}

func TestPullImageCancellationDuringWait(t *testing.T) {
	started := make(chan struct{})
	response := &fakePullResponse{
		waitFn: func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
	}
	engine := &fakeEngine{
		pullFn: func(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error) {
			return response, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{PullTimeout: time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	result := make(chan error, 1)
	go func() {
		result <- adapter.PullImage(ctx, PullImageRequest{Image: "nginx:1.25"})
	}()
	<-started
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, ErrOperationCanceled) {
			t.Fatalf("PullImage() error = %v, want ErrOperationCanceled", err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("context cancellation not preserved: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PullImage did not return after cancellation")
	}
	if response.closeCalls.Load() != 1 {
		t.Fatalf("Close calls = %d, want 1", response.closeCalls.Load())
	}
}

func TestPullImageTimeout(t *testing.T) {
	response := &fakePullResponse{
		waitFn: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}
	engine := &fakeEngine{
		pullFn: func(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error) {
			return response, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{
		RequestTimeout: 200 * time.Millisecond,
		PullTimeout:    25 * time.Millisecond,
	})
	err := adapter.PullImage(context.Background(), PullImageRequest{Image: "nginx:1.25"})
	if !errors.Is(err, ErrOperationTimeout) {
		t.Fatalf("PullImage() error = %v, want ErrOperationTimeout", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline error not preserved: %v", err)
	}
	if response.closeCalls.Load() != 1 {
		t.Fatalf("Close calls = %d, want 1", response.closeCalls.Load())
	}
}

func TestPullImageErrorsDoNotLeakRegistrySecrets(t *testing.T) {
	response := &fakePullResponse{
		waitFn: func(context.Context) error {
			return errors.New("registry rejected authentication")
		},
	}
	engine := &fakeEngine{
		pullFn: func(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error) {
			return response, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	err := adapter.PullImage(context.Background(), PullImageRequest{
		Image: "nginx:1.25",
		Auth: &RegistryAuth{
			Username:      "robot",
			Password:      "do-not-leak-password",
			IdentityToken: "do-not-leak-token",
		},
	})
	if !errors.Is(err, ErrRegistryAuthenticationFailed) {
		t.Fatalf("errors.Is(err, ErrRegistryAuthenticationFailed) = false; err = %v", err)
	}
	rendered := fmt.Sprintf("%v %+v", err, err)
	for _, secret := range []string{"do-not-leak-password", "do-not-leak-token"} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("error leaked %q: %s", secret, rendered)
		}
	}
}
