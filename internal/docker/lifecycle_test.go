package docker

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

func TestContainerNameDeterministicAndValidated(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "project-1", DeploymentID: "deploy-2"}
	firstName, err := ContainerName(identity)
	if err != nil {
		t.Fatalf("ContainerName() error = %v", err)
	}
	secondName, err := ContainerName(identity)
	if err != nil {
		t.Fatalf("ContainerName() second error = %v", err)
	}
	if firstName != secondName {
		t.Fatalf("ContainerName() not deterministic: %q != %q", firstName, secondName)
	}
	if firstName != deterministicContainerName(identity) {
		t.Fatalf("ContainerName() = %q, want %q", firstName, deterministicContainerName(identity))
	}
	if err := validateContainerRef(firstName); err != nil {
		t.Fatalf("generated name is not a valid container reference: %v", err)
	}

	other := ContainerIdentity{ProjectID: "project-1", DeploymentID: "deploy-3"}
	otherName, err := ContainerName(other)
	if err != nil {
		t.Fatalf("ContainerName(other) error = %v", err)
	}
	if otherName == firstName {
		t.Fatal("different identities produced the same deterministic name")
	}

	ambiguous := []ContainerIdentity{
		{ProjectID: "a-b", DeploymentID: "c"},
		{ProjectID: "a", DeploymentID: "b-c"},
	}
	nameA, _ := ContainerName(ambiguous[0])
	nameB, _ := ContainerName(ambiguous[1])
	if nameA == nameB {
		t.Fatal("ambiguous identity strings collided")
	}

	if _, err := ContainerName(ContainerIdentity{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ContainerName(empty) error = %v, want ErrInvalidRequest", err)
	}
	if _, err := ContainerName(ContainerIdentity{ProjectID: "../bad", DeploymentID: "d"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ContainerName(bad) error = %v, want ErrInvalidRequest", err)
	}
}

func TestCreateContainerSuccessAndOptions(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return client.ContainerInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such container")
		},
		createFn: func(ctx context.Context, opts client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
			return client.ContainerCreateResult{ID: "cid-new", Warnings: []string{"warning"}}, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})

	result, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{
		Identity: identity,
		Image:    "registry.example.com/team/app:1.2.3",
		Env:      []string{"APP_ENV=production", "SECRET_TOKEN=do-not-log"},
		Ports: []PortBinding{
			{ContainerPort: "80/tcp", HostPort: "8080", HostIP: "127.0.0.1"},
			{ContainerPort: "53/udp"},
		},
		Mounts: []VolumeMount{
			{Type: "bind", Source: "/srv/app", Target: "/app", ReadOnly: true},
			{Type: "volume", Source: "cache", Target: "/cache"},
			{Source: "/srv/inferred", Target: "/inferred"},
		},
		Labels:        map[string]string{"app": "web"},
		RestartPolicy: RestartPolicy{Name: "on-failure", MaximumRetryCount: 3},
	})
	if err != nil {
		t.Fatalf("CreateContainer() error = %v", err)
	}
	expectedName := deterministicContainerName(identity)
	if result.ID != "cid-new" || result.Name != expectedName || result.Identity != identity || result.Reused {
		t.Fatalf("unexpected result: %+v", result)
	}
	if len(result.Warnings) != 1 || result.Warnings[0] != "warning" {
		t.Fatalf("Warnings = %v", result.Warnings)
	}

	opts := engine.lastCreate
	if opts.Name != expectedName {
		t.Errorf("create Name = %q, want %q", opts.Name, expectedName)
	}
	if opts.Config == nil || opts.Config.Image != "registry.example.com/team/app:1.2.3" {
		t.Fatalf("create Config = %+v", opts.Config)
	}
	if got := strings.Join(opts.Config.Env, ","); got != "APP_ENV=production,SECRET_TOKEN=do-not-log" {
		t.Errorf("create Env = %q", got)
	}
	for key, value := range ownershipLabels(identity) {
		if opts.Config.Labels[key] != value {
			t.Errorf("ownership label %s = %q, want %q", key, opts.Config.Labels[key], value)
		}
	}
	if opts.Config.Labels["app"] != "web" {
		t.Errorf("user label app = %q", opts.Config.Labels["app"])
	}

	port80 := network.MustParsePort("80/tcp")
	port53 := network.MustParsePort("53/udp")
	if _, ok := opts.Config.ExposedPorts[port80]; !ok {
		t.Errorf("ExposedPorts missing 80/tcp: %v", opts.Config.ExposedPorts)
	}
	if _, ok := opts.Config.ExposedPorts[port53]; !ok {
		t.Errorf("ExposedPorts missing 53/udp: %v", opts.Config.ExposedPorts)
	}
	bindings80 := opts.HostConfig.PortBindings[port80]
	if len(bindings80) != 1 || bindings80[0].HostPort != "8080" || bindings80[0].HostIP.String() != "127.0.0.1" {
		t.Errorf("PortBindings[80/tcp] = %+v", bindings80)
	}
	bindings53 := opts.HostConfig.PortBindings[port53]
	if len(bindings53) != 1 || bindings53[0].HostPort != "" || bindings53[0].HostIP.IsValid() {
		t.Errorf("PortBindings[53/udp] = %+v", bindings53)
	}

	if len(opts.HostConfig.Mounts) != 3 {
		t.Fatalf("Mounts = %+v", opts.HostConfig.Mounts)
	}
	if opts.HostConfig.Mounts[0].Type != mount.TypeBind ||
		opts.HostConfig.Mounts[0].Source != "/srv/app" ||
		opts.HostConfig.Mounts[0].Target != "/app" ||
		!opts.HostConfig.Mounts[0].ReadOnly {
		t.Errorf("bind mount = %+v", opts.HostConfig.Mounts[0])
	}
	if opts.HostConfig.Mounts[1].Type != mount.TypeVolume ||
		opts.HostConfig.Mounts[1].Source != "cache" ||
		opts.HostConfig.Mounts[1].Target != "/cache" {
		t.Errorf("volume mount = %+v", opts.HostConfig.Mounts[1])
	}
	if opts.HostConfig.Mounts[2].Type != mount.TypeBind {
		t.Errorf("inferred bind mount = %+v", opts.HostConfig.Mounts[2])
	}
	if opts.HostConfig.RestartPolicy.Name != container.RestartPolicyOnFailure ||
		opts.HostConfig.RestartPolicy.MaximumRetryCount != 3 {
		t.Errorf("RestartPolicy = %+v", opts.HostConfig.RestartPolicy)
	}
}

func TestCreateContainerValidationBeforeDockerAPI(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	base := CreateContainerRequest{
		Identity: identity,
		Image:    "nginx:1.25",
	}
	tests := []struct {
		name   string
		mutate func(*CreateContainerRequest)
	}{
		{"missing identity", func(r *CreateContainerRequest) { r.Identity = ContainerIdentity{} }},
		{"invalid project identity", func(r *CreateContainerRequest) { r.Identity.ProjectID = "bad/id" }},
		{"empty image", func(r *CreateContainerRequest) { r.Image = "" }},
		{"invalid image", func(r *CreateContainerRequest) { r.Image = "Not A Valid Image" }},
		{"env without equals", func(r *CreateContainerRequest) { r.Env = []string{"BROKEN"} }},
		{"env empty key", func(r *CreateContainerRequest) { r.Env = []string{"=value"} }},
		{"env newline", func(r *CreateContainerRequest) { r.Env = []string{"KEY=value\n"} }},
		{"env nul", func(r *CreateContainerRequest) { r.Env = []string{"KEY=value\x00"} }},
		{"reserved label", func(r *CreateContainerRequest) {
			r.Labels = map[string]string{LabelManaged: "false"}
		}},
		{"empty label key", func(r *CreateContainerRequest) {
			r.Labels = map[string]string{"": "value"}
		}},
		{"invalid container port", func(r *CreateContainerRequest) {
			r.Ports = []PortBinding{{ContainerPort: "99999/tcp"}}
		}},
		{"invalid port protocol", func(r *CreateContainerRequest) {
			r.Ports = []PortBinding{{ContainerPort: "80/sctp-bad"}}
		}},
		{"invalid host port", func(r *CreateContainerRequest) {
			r.Ports = []PortBinding{{ContainerPort: "80/tcp", HostPort: "70000"}}
		}},
		{"invalid host ip", func(r *CreateContainerRequest) {
			r.Ports = []PortBinding{{ContainerPort: "80/tcp", HostPort: "8080", HostIP: "not-ip"}}
		}},
		{"mount without target", func(r *CreateContainerRequest) {
			r.Mounts = []VolumeMount{{Source: "/data"}}
		}},
		{"mount relative target", func(r *CreateContainerRequest) {
			r.Mounts = []VolumeMount{{Source: "/data", Target: "data"}}
		}},
		{"mount missing source", func(r *CreateContainerRequest) {
			r.Mounts = []VolumeMount{{Target: "/data"}}
		}},
		{"bind mount relative source", func(r *CreateContainerRequest) {
			r.Mounts = []VolumeMount{{Type: "bind", Source: "data", Target: "/data"}}
		}},
		{"volume mount with slash", func(r *CreateContainerRequest) {
			r.Mounts = []VolumeMount{{Type: "volume", Source: "bad/name", Target: "/data"}}
		}},
		{"unsupported mount type", func(r *CreateContainerRequest) {
			r.Mounts = []VolumeMount{{Type: "tmpfs", Source: "tmp", Target: "/tmp"}}
		}},
		{"invalid restart policy", func(r *CreateContainerRequest) {
			r.RestartPolicy = RestartPolicy{Name: "sometimes"}
		}},
		{"negative retry count", func(r *CreateContainerRequest) {
			r.RestartPolicy = RestartPolicy{Name: "on-failure", MaximumRetryCount: -1}
		}},
		{"retry count with always", func(r *CreateContainerRequest) {
			r.RestartPolicy = RestartPolicy{Name: "always", MaximumRetryCount: 1}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := &fakeEngine{}
			adapter := newTestAdapter(t, engine, Config{})
			engine.ResetCalls()
			request := base
			tt.mutate(&request)
			_, err := adapter.CreateContainer(context.Background(), request)
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("CreateContainer() error = %v, want ErrInvalidRequest", err)
			}
			if calls := engine.Calls(); len(calls) != 0 {
				t.Fatalf("Docker API called for invalid request: %v", calls)
			}
		})
	}
}

func TestCreateContainerRequestStringRedactsEnv(t *testing.T) {
	request := CreateContainerRequest{
		Identity: ContainerIdentity{ProjectID: "proj", DeploymentID: "dep"},
		Image:    "nginx:1.25",
		Env:      []string{"SECRET_TOKEN=do-not-log"},
	}
	rendered := request.String()
	if strings.Contains(rendered, "do-not-log") {
		t.Fatalf("CreateContainerRequest.String() leaked env value: %s", rendered)
	}
	if !strings.Contains(rendered, "REDACTED") {
		t.Fatalf("CreateContainerRequest.String() missing redaction marker: %s", rendered)
	}
}

func TestCreateContainerReusesExistingOwnedContainer(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	request := CreateContainerRequest{
		Identity: identity,
		Image:    "nginx:1.25",
		Env:      []string{"APP_ENV=production"},
		Ports:    []PortBinding{{ContainerPort: "80/tcp", HostPort: "8080"}},
		Mounts:   []VolumeMount{{Type: "volume", Source: "cache", Target: "/cache"}},
		Labels:   map[string]string{"app": "web"},
		RestartPolicy: RestartPolicy{
			Name:              "on-failure",
			MaximumRetryCount: 2,
		},
		CPULimitNano:     500_000_000,
		MemoryLimitBytes: 64 * 1024 * 1024,
	}
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return client.ContainerInspectResult{
				Container: ownedInspectForRequest(t, identity, "cid-existing", request),
			}, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	result, err := adapter.CreateContainer(context.Background(), request)
	if err != nil {
		t.Fatalf("CreateContainer() error = %v", err)
	}
	if !result.Reused || result.ID != "cid-existing" || result.Name != deterministicContainerName(identity) {
		t.Fatalf("unexpected reuse result: %+v", result)
	}
	if engine.Count("ContainerCreate") != 0 {
		t.Fatalf("ContainerCreate called for existing container: %v", engine.Calls())
	}
	if engine.Count("ContainerRemove") != 0 || engine.Count("ContainerStop") != 0 {
		t.Fatalf("adapter performed destructive op on existing container: %v", engine.Calls())
	}
}

func TestCreateContainerRejectsIncompatibleExistingOwnedContainer(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	baseRequest := CreateContainerRequest{
		Identity: identity,
		Image:    "ghcr.io/example/app:v1",
		Env: []string{
			"API_TOKEN=original-secret-value",
			"APP_ENV=production",
		},
		Ports: []PortBinding{
			{ContainerPort: "80/tcp", HostPort: "8080", HostIP: "127.0.0.1"},
		},
		Mounts: []VolumeMount{
			{Type: "bind", Source: "/srv/data", Target: "/data", ReadOnly: true},
			{Type: "volume", Source: "cache", Target: "/cache"},
		},
		Labels: map[string]string{"app": "web"},
		RestartPolicy: RestartPolicy{
			Name:              "on-failure",
			MaximumRetryCount: 2,
		},
		CPULimitNano:     500_000_000,
		MemoryLimitBytes: 64 * 1024 * 1024,
	}

	tests := []struct {
		name   string
		mutate func(*CreateContainerRequest)
	}{
		{
			name: "image differs",
			mutate: func(r *CreateContainerRequest) {
				r.Image = "ghcr.io/example/app:v2"
			},
		},
		{
			name: "env value differs",
			mutate: func(r *CreateContainerRequest) {
				r.Env = []string{
					"API_TOKEN=rotated-secret-value",
					"APP_ENV=production",
				}
			},
		},
		{
			name: "env key removed",
			mutate: func(r *CreateContainerRequest) {
				r.Env = []string{"APP_ENV=production"}
			},
		},
		{
			name: "env key added",
			mutate: func(r *CreateContainerRequest) {
				r.Env = append(r.Env, "DEBUG=true")
			},
		},
		{
			name: "port host port differs",
			mutate: func(r *CreateContainerRequest) {
				r.Ports = []PortBinding{
					{ContainerPort: "80/tcp", HostPort: "9090", HostIP: "127.0.0.1"},
				}
			},
		},
		{
			name: "port removed",
			mutate: func(r *CreateContainerRequest) {
				r.Ports = nil
			},
		},
		{
			name: "mount source differs",
			mutate: func(r *CreateContainerRequest) {
				r.Mounts = []VolumeMount{
					{Type: "bind", Source: "/srv/other", Target: "/data", ReadOnly: true},
					{Type: "volume", Source: "cache", Target: "/cache"},
				}
			},
		},
		{
			name: "mount read only differs",
			mutate: func(r *CreateContainerRequest) {
				r.Mounts = []VolumeMount{
					{Type: "bind", Source: "/srv/data", Target: "/data", ReadOnly: false},
					{Type: "volume", Source: "cache", Target: "/cache"},
				}
			},
		},
		{
			name: "cpu limit differs",
			mutate: func(r *CreateContainerRequest) {
				r.CPULimitNano = 1_000_000_000
			},
		},
		{
			name: "memory limit differs",
			mutate: func(r *CreateContainerRequest) {
				r.MemoryLimitBytes = 128 * 1024 * 1024
			},
		},
		{
			name: "restart policy differs",
			mutate: func(r *CreateContainerRequest) {
				r.RestartPolicy = RestartPolicy{Name: "always"}
			},
		},
		{
			name: "user label differs",
			mutate: func(r *CreateContainerRequest) {
				r.Labels = map[string]string{"app": "api"}
			},
		},
		{
			name: "user label removed",
			mutate: func(r *CreateContainerRequest) {
				r.Labels = nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			existing := ownedInspectForRequest(t, identity, "cid-existing", baseRequest)
			engine := &fakeEngine{
				inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
					return client.ContainerInspectResult{Container: existing}, nil
				},
			}
			adapter := newTestAdapter(t, engine, Config{})
			request := baseRequest
			tt.mutate(&request)

			_, err := adapter.CreateContainer(context.Background(), request)
			if err == nil {
				t.Fatal("CreateContainer() reused incompatible owned container")
			}
			if !errors.Is(err, ErrContainerConfigMismatch) {
				t.Fatalf("error = %v, want ErrContainerConfigMismatch", err)
			}
			if !errors.Is(err, ErrContainerCreateFailed) {
				t.Fatalf("error = %v, want ErrContainerCreateFailed", err)
			}
			for _, secret := range []string{
				"original-secret-value",
				"rotated-secret-value",
			} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked environment value: %v", err)
				}
			}
			if engine.Count("ContainerCreate") != 0 ||
				engine.Count("ContainerStop") != 0 ||
				engine.Count("ContainerRemove") != 0 {
				t.Fatalf("adapter performed mutating operation: %v", engine.Calls())
			}
		})
	}

	t.Run("tampered configuration fingerprint", func(t *testing.T) {
		existing := ownedInspectForRequest(t, identity, "cid-existing", baseRequest)
		existing.Config.Labels[LabelConfigDigest] = strings.Repeat("0", 64)
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{Container: existing}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.CreateContainer(context.Background(), baseRequest)
		if !errors.Is(err, ErrContainerConfigMismatch) {
			t.Fatalf("error = %v, want ErrContainerConfigMismatch", err)
		}
		if engine.Count("ContainerCreate") != 0 {
			t.Fatalf("ContainerCreate called for mismatched fingerprint: %v", engine.Calls())
		}
	})
}

func TestCreateContainerCompatibleReuseVariants(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	baseRequest := CreateContainerRequest{
		Identity: identity,
		Image:    "ghcr.io/example/app:v1",
		Env: []string{
			"API_TOKEN=original-secret-value",
			"APP_ENV=production",
		},
		Ports: []PortBinding{
			{ContainerPort: "80/tcp", HostPort: "8080", HostIP: "127.0.0.1"},
		},
		Mounts: []VolumeMount{
			{Type: "volume", Source: "cache", Target: "/cache"},
		},
		Labels:           map[string]string{"app": "web"},
		CPULimitNano:     500_000_000,
		MemoryLimitBytes: 64 * 1024 * 1024,
	}

	t.Run("env order tolerated", func(t *testing.T) {
		existing := ownedInspectForRequest(t, identity, "cid-existing", baseRequest)
		request := baseRequest
		request.Env = []string{
			"APP_ENV=production",
			"API_TOKEN=original-secret-value",
		}
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{Container: existing}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		result, err := adapter.CreateContainer(context.Background(), request)
		if err != nil {
			t.Fatalf("CreateContainer() error = %v", err)
		}
		if !result.Reused || result.ID != "cid-existing" {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("unspecified host ip normalized", func(t *testing.T) {
		request := baseRequest
		request.Ports = []PortBinding{
			{ContainerPort: "80/tcp", HostPort: "8080"},
		}
		existing := ownedInspectForRequest(t, identity, "cid-existing", request)
		existing.HostConfig.PortBindings = map[network.Port][]network.PortBinding{
			network.MustParsePort("80/tcp"): {{
				HostIP:   netip.MustParseAddr("0.0.0.0"),
				HostPort: "8080",
			}},
		}
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{Container: existing}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		result, err := adapter.CreateContainer(context.Background(), request)
		if err != nil {
			t.Fatalf("CreateContainer() error = %v", err)
		}
		if !result.Reused || result.ID != "cid-existing" {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("image inherited env and labels tolerated with digest", func(t *testing.T) {
		existing := ownedInspectForRequest(t, identity, "cid-existing", baseRequest)
		existing.Config.Env = append(existing.Config.Env, "PATH=/usr/bin")
		existing.Config.Labels["org.opencontainers.image.title"] = "example"
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{Container: existing}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		result, err := adapter.CreateContainer(context.Background(), baseRequest)
		if err != nil {
			t.Fatalf("CreateContainer() error = %v", err)
		}
		if !result.Reused || result.ID != "cid-existing" {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("legacy container without digest exact config reused", func(t *testing.T) {
		existing := ownedInspectForRequest(t, identity, "cid-existing", baseRequest)
		delete(existing.Config.Labels, LabelConfigDigest)
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{Container: existing}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		result, err := adapter.CreateContainer(context.Background(), baseRequest)
		if err != nil {
			t.Fatalf("CreateContainer() error = %v", err)
		}
		if !result.Reused || result.ID != "cid-existing" {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("legacy container with extra env rejected", func(t *testing.T) {
		existing := ownedInspectForRequest(t, identity, "cid-existing", baseRequest)
		delete(existing.Config.Labels, LabelConfigDigest)
		existing.Config.Env = append(existing.Config.Env, "PATH=/usr/bin")
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{Container: existing}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.CreateContainer(context.Background(), baseRequest)
		if !errors.Is(err, ErrContainerConfigMismatch) {
			t.Fatalf("error = %v, want ErrContainerConfigMismatch", err)
		}
	})
}

func TestCreateContainerConfigDigestLabelRedactsEnv(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return client.ContainerInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such container")
		},
		createFn: func(context.Context, client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
			return client.ContainerCreateResult{ID: "cid-new"}, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	_, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{
		Identity: identity,
		Image:    "nginx:1.25",
		Env:      []string{"SECRET_TOKEN=super-secret-value"},
	})
	if err != nil {
		t.Fatalf("CreateContainer() error = %v", err)
	}
	digest := engine.lastCreate.Config.Labels[LabelConfigDigest]
	if len(digest) != 64 {
		t.Fatalf("config digest length = %d, want 64", len(digest))
	}
	if strings.Contains(digest, "super-secret-value") {
		t.Fatalf("config digest leaked env value: %s", digest)
	}
}

func TestCreateContainerRejectsNonOwnedOrDifferentIdentity(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	otherIdentity := ContainerIdentity{ProjectID: "proj-2", DeploymentID: "dep-2"}
	tests := []struct {
		name    string
		inspect container.InspectResponse
	}{
		{
			name: "no ownership labels",
			inspect: container.InspectResponse{
				ID:     "cid-foreign",
				Name:   "/" + deterministicContainerName(identity),
				Config: &container.Config{Labels: map[string]string{"app": "other"}},
			},
		},
		{
			name:    "different identity",
			inspect: ownedInspect(otherIdentity, "cid-other", nil, false),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := &fakeEngine{
				inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
					return client.ContainerInspectResult{Container: tt.inspect}, nil
				},
			}
			adapter := newTestAdapter(t, engine, Config{})
			_, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{
				Identity: identity,
				Image:    "nginx:1.25",
			})
			if !errors.Is(err, ErrContainerNotOwned) {
				t.Fatalf("CreateContainer() error = %v, want ErrContainerNotOwned", err)
			}
			if engine.Count("ContainerCreate") != 0 || engine.Count("ContainerRemove") != 0 || engine.Count("ContainerStop") != 0 {
				t.Fatalf("adapter touched non-owned container: %v", engine.Calls())
			}
		})
	}
}

func TestCreateContainerConflictResolution(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}

	t.Run("reuses winner of create race", func(t *testing.T) {
		inspectCalls := 0
		request := CreateContainerRequest{
			Identity: identity,
			Image:    "nginx:1.25",
		}
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				inspectCalls++
				if inspectCalls == 1 {
					return client.ContainerInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such container")
				}
				return client.ContainerInspectResult{
					Container: ownedInspectForRequest(t, identity, "cid-winner", request),
				}, nil
			},
			createFn: func(context.Context, client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
				return client.ContainerCreateResult{}, cerrdefs.ErrConflict.WithMessage("name already in use")
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		result, err := adapter.CreateContainer(context.Background(), request)
		if err != nil {
			t.Fatalf("CreateContainer() error = %v", err)
		}
		if !result.Reused || result.ID != "cid-winner" {
			t.Fatalf("unexpected result: %+v", result)
		}
		if inspectCalls != 2 || engine.Count("ContainerCreate") != 1 {
			t.Fatalf("unexpected calls: inspect=%d create=%d", inspectCalls, engine.Count("ContainerCreate"))
		}
	})

	t.Run("returns already exists when no container materialized", func(t *testing.T) {
		conflict := cerrdefs.ErrConflict.WithMessage("name already in use")
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such container")
			},
			createFn: func(context.Context, client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
				return client.ContainerCreateResult{}, conflict
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{
			Identity: identity,
			Image:    "nginx:1.25",
		})
		if !errors.Is(err, ErrContainerAlreadyExists) {
			t.Fatalf("CreateContainer() error = %v, want ErrContainerAlreadyExists", err)
		}
		if !errors.Is(err, cerrdefs.ErrConflict) {
			t.Fatalf("underlying conflict not preserved: %v", err)
		}
	})
}

func TestCreateContainerFailures(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	notFound := func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
		return client.ContainerInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such container")
	}

	t.Run("image not found", func(t *testing.T) {
		cause := cerrdefs.ErrNotFound.WithMessage("No such image")
		engine := &fakeEngine{
			inspectFn: notFound,
			createFn: func(context.Context, client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
				return client.ContainerCreateResult{}, cause
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{Identity: identity, Image: "missing:1"})
		if !errors.Is(err, ErrImageNotFound) {
			t.Fatalf("error = %v, want ErrImageNotFound", err)
		}
		if !errors.Is(err, cause) {
			t.Fatalf("underlying error not preserved: %v", err)
		}
	})

	t.Run("generic create failure", func(t *testing.T) {
		cause := errors.New("daemon create failure")
		engine := &fakeEngine{
			inspectFn: notFound,
			createFn: func(context.Context, client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
				return client.ContainerCreateResult{}, cause
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{Identity: identity, Image: "nginx:1.25"})
		if !errors.Is(err, ErrContainerCreateFailed) {
			t.Fatalf("error = %v, want ErrContainerCreateFailed", err)
		}
		if !errors.Is(err, cause) {
			t.Fatalf("underlying error not preserved: %v", err)
		}
	})

	t.Run("empty container id", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: notFound,
			createFn: func(context.Context, client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
				return client.ContainerCreateResult{}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{Identity: identity, Image: "nginx:1.25"})
		if !errors.Is(err, ErrContainerCreateFailed) {
			t.Fatalf("error = %v, want ErrContainerCreateFailed", err)
		}
	})

	t.Run("inspect daemon unavailable", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{}, errors.New("unexpected inspection error")
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		_, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{Identity: identity, Image: "nginx:1.25"})
		if !errors.Is(err, ErrContainerCreateFailed) {
			t.Fatalf("error = %v, want ErrContainerCreateFailed", err)
		}
	})
}

func TestInspectContainerSuccessSanitized(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	inspect := ownedInspect(identity, "cid-1", map[string]string{"app": "web"}, false)
	inspect.State.ExitCode = 7
	inspect.State.Paused = true
	inspect.RestartCount = 4
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return client.ContainerInspectResult{Container: inspect}, nil
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	info, err := adapter.InspectContainer(context.Background(), "cid-1")
	if err != nil {
		t.Fatalf("InspectContainer() error = %v", err)
	}
	if info.ID != "cid-1" || info.Image != "nginx:1.25" || info.State != "running" ||
		!info.Running || !info.Paused || info.ExitCode != 7 || info.RestartCount != 4 ||
		info.Health != "healthy" || !info.Owned || info.Identity != identity {
		t.Fatalf("unexpected ContainerInfo: %+v", info)
	}
	if info.Name != deterministicContainerName(identity) {
		t.Errorf("Name = %q, want deterministic name", info.Name)
	}
	if info.Labels["app"] != "web" || info.Labels[LabelManaged] != "true" {
		t.Errorf("Labels = %+v", info.Labels)
	}
	if rendered := fmt.Sprintf("%+v", info); strings.Contains(rendered, "do-not-log") {
		t.Fatalf("ContainerInfo leaked container env: %s", rendered)
	}
}

func TestInspectContainerFailures(t *testing.T) {
	engine := &fakeEngine{
		inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return client.ContainerInspectResult{}, cerrdefs.ErrNotFound.WithMessage("No such container")
		},
	}
	adapter := newTestAdapter(t, engine, Config{})
	if _, err := adapter.InspectContainer(context.Background(), "cid"); !errors.Is(err, ErrContainerNotFound) {
		t.Fatalf("not found error = %v, want ErrContainerNotFound", err)
	}

	engine.inspectFn = func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
		return client.ContainerInspectResult{Container: container.InspectResponse{
			ID:     "cid-foreign",
			Config: &container.Config{Labels: map[string]string{"app": "foreign"}},
		}}, nil
	}
	if _, err := adapter.InspectContainer(context.Background(), "cid-foreign"); !errors.Is(err, ErrContainerNotOwned) {
		t.Fatalf("non-owned error = %v, want ErrContainerNotOwned", err)
	}

	cause := errors.New("inspect failed")
	engine.inspectFn = func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
		return client.ContainerInspectResult{}, cause
	}
	_, err := adapter.InspectContainer(context.Background(), "cid")
	if !errors.Is(err, ErrContainerInspectFailed) || !errors.Is(err, cause) {
		t.Fatalf("generic error = %v, want ErrContainerInspectFailed wrapping cause", err)
	}

	engine.ResetCalls()
	if _, err := adapter.InspectContainer(context.Background(), "bad/ref"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid ref error = %v, want ErrInvalidRequest", err)
	}
	if engine.Count("ContainerInspect") != 0 {
		t.Fatal("ContainerInspect called for invalid reference")
	}
}

func TestStartContainer(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}

	t.Run("success uses inspected id", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid-start"), nil
			},
			startFn: func(context.Context, string, client.ContainerStartOptions) (client.ContainerStartResult, error) {
				return client.ContainerStartResult{}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.StartContainer(context.Background(), "container-name"); err != nil {
			t.Fatalf("StartContainer() error = %v", err)
		}
		if engine.lastStartID != "cid-start" {
			t.Fatalf("start id = %q, want cid-start", engine.lastStartID)
		}
	})

	t.Run("not found", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such container")
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		err := adapter.StartContainer(context.Background(), "cid")
		if !errors.Is(err, ErrContainerNotFound) {
			t.Fatalf("error = %v, want ErrContainerNotFound", err)
		}
		if engine.Count("ContainerStart") != 0 {
			t.Fatal("ContainerStart called for missing container")
		}
	})

	t.Run("non-owned untouched", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{Container: container.InspectResponse{
					ID:     "cid-foreign",
					Config: &container.Config{},
				}}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		err := adapter.StartContainer(context.Background(), "cid-foreign")
		if !errors.Is(err, ErrContainerNotOwned) {
			t.Fatalf("error = %v, want ErrContainerNotOwned", err)
		}
		if engine.Count("ContainerStart") != 0 {
			t.Fatal("ContainerStart called for non-owned container")
		}
	})

	t.Run("failure classification", func(t *testing.T) {
		cause := errors.New("start failed")
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			startFn: func(context.Context, string, client.ContainerStartOptions) (client.ContainerStartResult, error) {
				return client.ContainerStartResult{}, cause
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		err := adapter.StartContainer(context.Background(), "cid")
		if !errors.Is(err, ErrContainerStartFailed) || !errors.Is(err, cause) {
			t.Fatalf("error = %v, want ErrContainerStartFailed wrapping cause", err)
		}
	})

	t.Run("start not found race", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			startFn: func(context.Context, string, client.ContainerStartOptions) (client.ContainerStartResult, error) {
				return client.ContainerStartResult{}, cerrdefs.ErrNotFound
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.StartContainer(context.Background(), "cid"); !errors.Is(err, ErrContainerNotFound) {
			t.Fatalf("error = %v, want ErrContainerNotFound", err)
		}
	})
}

func TestStopContainer(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}

	t.Run("success with timeout", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid-stop"), nil
			},
			stopFn: func(context.Context, string, client.ContainerStopOptions) (client.ContainerStopResult, error) {
				return client.ContainerStopResult{}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		timeout := 12
		if err := adapter.StopContainer(context.Background(), "cid", &timeout); err != nil {
			t.Fatalf("StopContainer() error = %v", err)
		}
		if engine.lastStopID != "cid-stop" {
			t.Errorf("stop id = %q", engine.lastStopID)
		}
		if engine.lastStopOptions.Timeout == nil || *engine.lastStopOptions.Timeout != 12 {
			t.Errorf("stop timeout = %v, want 12", engine.lastStopOptions.Timeout)
		}
	})

	t.Run("nil timeout forwarded as nil", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid-stop"), nil
			},
			stopFn: func(context.Context, string, client.ContainerStopOptions) (client.ContainerStopResult, error) {
				return client.ContainerStopResult{}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.StopContainer(context.Background(), "cid", nil); err != nil {
			t.Fatalf("StopContainer() error = %v", err)
		}
		if engine.lastStopOptions.Timeout != nil {
			t.Errorf("stop timeout = %v, want nil", engine.lastStopOptions.Timeout)
		}
	})

	t.Run("missing container is safe no-op", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{}, cerrdefs.ErrNotFound
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.StopContainer(context.Background(), "missing", nil); err != nil {
			t.Fatalf("StopContainer() missing error = %v, want nil", err)
		}
		if engine.Count("ContainerStop") != 0 {
			t.Fatal("ContainerStop called for missing container")
		}
	})

	t.Run("stopped container safe", func(t *testing.T) {
		stopped := ownedInspectResult(identity, "cid-stopped")
		stopped.Container.State.Running = false
		stopped.Container.State.Status = container.StateExited
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return stopped, nil
			},
			stopFn: func(context.Context, string, client.ContainerStopOptions) (client.ContainerStopResult, error) {
				return client.ContainerStopResult{}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.StopContainer(context.Background(), "cid", nil); err != nil {
			t.Fatalf("StopContainer() stopped error = %v", err)
		}
	})

	t.Run("non-owned untouched", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{Container: container.InspectResponse{
					ID:     "cid-foreign",
					Config: &container.Config{},
				}}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.StopContainer(context.Background(), "cid-foreign", nil); !errors.Is(err, ErrContainerNotOwned) {
			t.Fatalf("error = %v, want ErrContainerNotOwned", err)
		}
		if engine.Count("ContainerStop") != 0 {
			t.Fatal("ContainerStop called for non-owned container")
		}
	})

	t.Run("negative timeout rejected before API", func(t *testing.T) {
		engine := &fakeEngine{}
		adapter := newTestAdapter(t, engine, Config{})
		engine.ResetCalls()
		timeout := -1
		if err := adapter.StopContainer(context.Background(), "cid", &timeout); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("error = %v, want ErrInvalidRequest", err)
		}
		if len(engine.Calls()) != 0 {
			t.Fatalf("API called for invalid timeout: %v", engine.Calls())
		}
	})

	t.Run("failure classification", func(t *testing.T) {
		cause := errors.New("stop failed")
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			stopFn: func(context.Context, string, client.ContainerStopOptions) (client.ContainerStopResult, error) {
				return client.ContainerStopResult{}, cause
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		err := adapter.StopContainer(context.Background(), "cid", nil)
		if !errors.Is(err, ErrContainerStopFailed) || !errors.Is(err, cause) {
			t.Fatalf("error = %v, want ErrContainerStopFailed wrapping cause", err)
		}
	})
}

func TestRemoveContainer(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}

	t.Run("success without force or volumes", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid-remove"), nil
			},
			removeFn: func(context.Context, string, client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
				return client.ContainerRemoveResult{}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.RemoveContainer(context.Background(), "cid"); err != nil {
			t.Fatalf("RemoveContainer() error = %v", err)
		}
		if engine.lastRemoveID != "cid-remove" {
			t.Errorf("remove id = %q", engine.lastRemoveID)
		}
		if engine.lastRemoveOptions.Force || engine.lastRemoveOptions.RemoveVolumes {
			t.Errorf("remove options = %+v, want zero values", engine.lastRemoveOptions)
		}
	})

	t.Run("missing container is safe no-op", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{}, cerrdefs.ErrNotFound
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.RemoveContainer(context.Background(), "missing"); err != nil {
			t.Fatalf("RemoveContainer() missing error = %v, want nil", err)
		}
		if engine.Count("ContainerRemove") != 0 {
			t.Fatal("ContainerRemove called for missing container")
		}
	})

	t.Run("non-owned untouched", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return client.ContainerInspectResult{Container: container.InspectResponse{
					ID:     "cid-foreign",
					Config: &container.Config{},
				}}, nil
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.RemoveContainer(context.Background(), "cid-foreign"); !errors.Is(err, ErrContainerNotOwned) {
			t.Fatalf("error = %v, want ErrContainerNotOwned", err)
		}
		if engine.Count("ContainerRemove") != 0 {
			t.Fatal("ContainerRemove called for non-owned container")
		}
	})

	t.Run("failure classification", func(t *testing.T) {
		cause := errors.New("remove failed")
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			removeFn: func(context.Context, string, client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
				return client.ContainerRemoveResult{}, cause
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		err := adapter.RemoveContainer(context.Background(), "cid")
		if !errors.Is(err, ErrContainerRemoveFailed) || !errors.Is(err, cause) {
			t.Fatalf("error = %v, want ErrContainerRemoveFailed wrapping cause", err)
		}
	})

	t.Run("conflict while running", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			removeFn: func(context.Context, string, client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
				return client.ContainerRemoveResult{}, cerrdefs.ErrConflict.WithMessage("container is running")
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		err := adapter.RemoveContainer(context.Background(), "cid")
		if !errors.Is(err, ErrContainerRemoveFailed) {
			t.Fatalf("error = %v, want ErrContainerRemoveFailed", err)
		}
	})

	t.Run("not found race", func(t *testing.T) {
		engine := &fakeEngine{
			inspectFn: func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
				return ownedInspectResult(identity, "cid"), nil
			},
			removeFn: func(context.Context, string, client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
				return client.ContainerRemoveResult{}, cerrdefs.ErrNotFound
			},
		}
		adapter := newTestAdapter(t, engine, Config{})
		if err := adapter.RemoveContainer(context.Background(), "cid"); !errors.Is(err, ErrContainerNotFound) {
			t.Fatalf("error = %v, want ErrContainerNotFound", err)
		}
	})
}

func TestLifecycleCancellationClassification(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	started := make(chan struct{})
	engine := &fakeEngine{
		inspectFn: func(ctx context.Context, _ string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
			return ownedInspectResult(identity, "cid"), nil
		},
		startFn: func(ctx context.Context, _ string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
			close(started)
			<-ctx.Done()
			return client.ContainerStartResult{}, ctx.Err()
		},
	}
	adapter := newTestAdapter(t, engine, Config{RequestTimeout: time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	err := adapter.StartContainer(ctx, "cid")
	if !errors.Is(err, ErrOperationCanceled) {
		t.Fatalf("StartContainer() error = %v, want ErrOperationCanceled", err)
	}
}
