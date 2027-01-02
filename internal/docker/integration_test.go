//go:build integration

package docker

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// TestRealDockerDaemonIntegration is strictly opt-in and is excluded from
// normal builds by the integration build tag. Run with:
//
//	DOCKSHIFT_DOCKER_INTEGRATION=1 go test -tags=integration ./internal/docker -run TestRealDockerDaemonIntegration
//
// Set DOCKSHIFT_DOCKER_INTEGRATION_IMAGE to additionally exercise pull,
// create, start, inspect, logs, stop, and remove. Without that variable the
// test only validates initialization/API-version negotiation and Close.
func TestRealDockerDaemonIntegration(t *testing.T) {
	if os.Getenv("DOCKSHIFT_DOCKER_INTEGRATION") != "1" {
		t.Skip("set DOCKSHIFT_DOCKER_INTEGRATION=1 to run real Docker daemon tests")
	}

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	adapter, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() against real Docker daemon error = %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	image := os.Getenv("DOCKSHIFT_DOCKER_INTEGRATION_IMAGE")
	if image == "" {
		t.Skip("set DOCKSHIFT_DOCKER_INTEGRATION_IMAGE to exercise pull and container lifecycle")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if err := adapter.PullImage(ctx, PullImageRequest{Image: image}); err != nil {
		t.Fatalf("PullImage(%q) error = %v", image, err)
	}

	identity := ContainerIdentity{
		ProjectID:    "integration",
		DeploymentID: fmt.Sprintf("run-%d", time.Now().UnixNano()),
	}
	created, err := adapter.CreateContainer(ctx, CreateContainerRequest{
		Identity: identity,
		Image:    image,
		Labels:   map[string]string{"dockshift.integration": "true"},
	})
	if err != nil {
		t.Fatalf("CreateContainer() error = %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		timeout := 5
		_ = adapter.StopContainer(cleanupCtx, created.ID, &timeout)
		_ = adapter.RemoveContainer(cleanupCtx, created.ID)
	})

	if err := adapter.StartContainer(ctx, created.ID); err != nil {
		t.Fatalf("StartContainer() error = %v", err)
	}
	info, err := adapter.InspectContainer(ctx, created.ID)
	if err != nil {
		t.Fatalf("InspectContainer() error = %v", err)
	}
	if !info.Owned || info.Identity != identity {
		t.Fatalf("inspect info = %+v, want owned identity %+v", info, identity)
	}
	if _, err := adapter.ContainerLogs(ctx, ContainerLogsRequest{
		ContainerID: created.ID,
		Tail:        "10",
		Timestamps:  true,
	}); err != nil {
		t.Fatalf("ContainerLogs() error = %v", err)
	}
	timeout := 5
	if err := adapter.StopContainer(ctx, created.ID, &timeout); err != nil {
		t.Fatalf("StopContainer() error = %v", err)
	}
	if err := adapter.RemoveContainer(ctx, created.ID); err != nil {
		t.Fatalf("RemoveContainer() error = %v", err)
	}
}
