package containerconfig

import (
	"errors"
	"strings"
	"testing"

	"dockshift/internal/docker"
)

func TestValidationErrorUnwrapsToErrInvalidConfig(t *testing.T) {
	err := ValidateConfig(Config{})
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ValidateConfig() error = %v, want ErrInvalidConfig", err)
	}

	var validationErr *ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("ValidateConfig() error = %T, want *ValidationError", err)
	}
	if validationErr.Field != "image_repo" {
		t.Errorf("ValidationError.Field = %q, want image_repo", validationErr.Field)
	}
}

func TestConfigAndEnvStringRedactSecrets(t *testing.T) {
	const secret = "super-secret-env-value"
	env := EnvVar{Key: "API_TOKEN", Value: secret}
	config := Config{
		ImageRepo: "ghcr.io/example/app",
		Env:       []EnvVar{env},
	}

	for name, rendered := range map[string]string{
		"EnvVar.String":   env.String(),
		"EnvVar.GoString": env.GoString(),
		"Config.String":   config.String(),
		"Config.GoString": config.GoString(),
	} {
		if strings.Contains(rendered, secret) {
			t.Errorf("%s leaked env value: %q", name, rendered)
		}
		if !strings.Contains(rendered, "REDACTED") {
			t.Errorf("%s missing redaction marker: %q", name, rendered)
		}
	}
}

func TestValidateConfigValidAndInvalid(t *testing.T) {
	valid := Config{
		ImageRepo: "ghcr.io/example/app",
		Env: []EnvVar{
			{Key: "APP_ENV", Value: "production"},
			{Key: "_PRIVATE_2", Value: "value=with=equals"},
		},
		Ports: []PortMapping{
			{ContainerPort: 8080, HostPort: 0, HostIP: ""},
			{ContainerPort: 8443, HostPort: 443, HostIP: "127.0.0.1"},
		},
		Volumes: []VolumeMapping{
			{Type: "bind", Source: "/data/app", Target: "/app/data", ReadOnly: true},
			{Type: "volume", Source: "cache", Target: "/cache"},
			{Type: "", Source: "/var/log/app", Target: "/logs"},
		},
		CPULimitNano:     500_000_000,
		MemoryLimitBytes: 64 * 1024 * 1024,
	}
	if err := ValidateConfig(valid); err != nil {
		t.Fatalf("ValidateConfig(valid) error = %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*Config)
		field  string
	}{
		{
			name:   "missing image repo",
			mutate: func(c *Config) { c.ImageRepo = "" },
			field:  "image_repo",
		},
		{
			name:   "image repo with tag",
			mutate: func(c *Config) { c.ImageRepo = "ghcr.io/example/app:v1" },
			field:  "image_repo",
		},
		{
			name:   "invalid env key",
			mutate: func(c *Config) { c.Env = []EnvVar{{Key: "1BAD", Value: "x"}} },
			field:  "env[0].key",
		},
		{
			name: "duplicate env key",
			mutate: func(c *Config) {
				c.Env = []EnvVar{{Key: "A", Value: "1"}, {Key: "A", Value: "2"}}
			},
			field: "env[1].key",
		},
		{
			name: "env value control character",
			mutate: func(c *Config) {
				c.Env = []EnvVar{{Key: "A", Value: "line\nbreak"}}
			},
			field: "env[0].value",
		},
		{
			name: "port out of range",
			mutate: func(c *Config) {
				c.Ports = []PortMapping{{ContainerPort: 70000}}
			},
			field: "ports[0].container_port",
		},
		{
			name: "duplicate container port",
			mutate: func(c *Config) {
				c.Ports = []PortMapping{
					{ContainerPort: 8080},
					{ContainerPort: 8080, HostPort: 8081},
				}
			},
			field: "ports[1].container_port",
		},
		{
			name: "invalid volume target",
			mutate: func(c *Config) {
				c.Volumes = []VolumeMapping{{Source: "/data", Target: "relative"}}
			},
			field: "volumes[0].target",
		},
		{
			name: "duplicate volume target",
			mutate: func(c *Config) {
				c.Volumes = []VolumeMapping{
					{Source: "/a", Target: "/data"},
					{Source: "/b", Target: "/data"},
				}
			},
			field: "volumes[1].target",
		},
		{
			name:   "negative cpu limit",
			mutate: func(c *Config) { c.CPULimitNano = -1 },
			field:  "cpu_limit_nano",
		},
		{
			name:   "small memory limit",
			mutate: func(c *Config) { c.MemoryLimitBytes = MinMemoryLimitBytes - 1 },
			field:  "memory_limit_bytes",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := valid
			tt.mutate(&config)
			err := ValidateConfig(config)
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("ValidateConfig() error = %v, want ErrInvalidConfig", err)
			}
			var validationErr *ValidationError
			if !errors.As(err, &validationErr) {
				t.Fatalf("ValidateConfig() error = %T, want *ValidationError", err)
			}
			if validationErr.Field != tt.field {
				t.Errorf("ValidationError.Field = %q, want %q", validationErr.Field, tt.field)
			}
		})
	}
}

func TestValidateConfigEntryCountLimits(t *testing.T) {
	config := Config{
		ImageRepo: "example/app",
		Env:       make([]EnvVar, 4097),
	}
	for i := range config.Env {
		config.Env[i] = EnvVar{Key: "KEY", Value: "value"}
	}
	if err := ValidateConfig(config); err == nil {
		t.Fatal("ValidateConfig() accepted too many env entries")
	}

	config = Config{
		ImageRepo: "example/app",
		Ports:     make([]PortMapping, 1025),
	}
	if err := ValidateConfig(config); err == nil {
		t.Fatal("ValidateConfig() accepted too many ports")
	}

	config = Config{
		ImageRepo: "example/app",
		Volumes:   make([]VolumeMapping, 1025),
	}
	if err := ValidateConfig(config); err == nil {
		t.Fatal("ValidateConfig() accepted too many volumes")
	}
}

func TestValidateEnvErrorsNeverIncludeValues(t *testing.T) {
	const secret = "secret-value-should-never-leak"
	env := []EnvVar{{Key: "TOKEN", Value: secret + "\n"}}
	err := ValidateEnv(env)
	if err == nil {
		t.Fatal("ValidateEnv() accepted control characters in value")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("ValidateEnv() error leaked secret: %v", err)
	}
}

func TestValidatePorts(t *testing.T) {
	valid := [][]PortMapping{
		nil,
		{{ContainerPort: 1, HostPort: 0}},
		{{ContainerPort: 65535, HostPort: 65535, HostIP: "::1"}},
		{{ContainerPort: 80, HostPort: 8080, HostIP: "0.0.0.0"}},
	}
	for _, ports := range valid {
		if err := ValidatePorts(ports); err != nil {
			t.Errorf("ValidatePorts(%+v) error = %v", ports, err)
		}
	}

	invalid := []struct {
		name  string
		ports []PortMapping
		field string
	}{
		{
			name:  "zero container port",
			ports: []PortMapping{{ContainerPort: 0}},
			field: "ports[0].container_port",
		},
		{
			name:  "container port too large",
			ports: []PortMapping{{ContainerPort: 65536}},
			field: "ports[0].container_port",
		},
		{
			name:  "negative host port",
			ports: []PortMapping{{ContainerPort: 80, HostPort: -1}},
			field: "ports[0].host_port",
		},
		{
			name:  "host port too large",
			ports: []PortMapping{{ContainerPort: 80, HostPort: 65536}},
			field: "ports[0].host_port",
		},
		{
			name: "duplicate container port",
			ports: []PortMapping{
				{ContainerPort: 80},
				{ContainerPort: 80, HostPort: 8080},
			},
			field: "ports[1].container_port",
		},
		{
			name:  "invalid host ip",
			ports: []PortMapping{{ContainerPort: 80, HostIP: "not-an-ip"}},
			field: "ports[0].host_ip",
		},
	}

	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidatePorts(tt.ports)
			if err == nil {
				t.Fatal("ValidatePorts() accepted invalid mapping")
			}
			var validationErr *ValidationError
			if !errors.As(err, &validationErr) || validationErr.Field != tt.field {
				t.Fatalf("ValidatePorts() error = %v, want field %q", err, tt.field)
			}
		})
	}
}

func TestValidateVolumes(t *testing.T) {
	valid := [][]VolumeMapping{
		nil,
		{{Type: "bind", Source: "/host/data", Target: "/data"}},
		{{Type: "volume", Source: "named_volume", Target: "/data", ReadOnly: true}},
		{{Type: "", Source: "/host/data", Target: "/data"}},
		{{Type: "BIND", Source: "/host/data", Target: "/data"}},
	}
	for _, volumes := range valid {
		if err := ValidateVolumes(volumes); err != nil {
			t.Errorf("ValidateVolumes(%+v) error = %v", volumes, err)
		}
	}

	invalid := []struct {
		name    string
		volumes []VolumeMapping
		field   string
	}{
		{
			name:    "missing target",
			volumes: []VolumeMapping{{Source: "/data"}},
			field:   "volumes[0].target",
		},
		{
			name:    "relative target",
			volumes: []VolumeMapping{{Source: "/data", Target: "data"}},
			field:   "volumes[0].target",
		},
		{
			name:    "whitespace target",
			volumes: []VolumeMapping{{Source: "/data", Target: "/data dir"}},
			field:   "volumes[0].target",
		},
		{
			name: "duplicate target",
			volumes: []VolumeMapping{
				{Source: "/a", Target: "/data"},
				{Source: "/b", Target: "/data"},
			},
			field: "volumes[1].target",
		},
		{
			name:    "missing source",
			volumes: []VolumeMapping{{Target: "/data"}},
			field:   "volumes[0].source",
		},
		{
			name:    "whitespace source",
			volumes: []VolumeMapping{{Source: "/bad path", Target: "/data"}},
			field:   "volumes[0].source",
		},
		{
			name:    "bind relative source",
			volumes: []VolumeMapping{{Type: "bind", Source: "relative", Target: "/data"}},
			field:   "volumes[0].source",
		},
		{
			name:    "volume path source",
			volumes: []VolumeMapping{{Type: "volume", Source: "a/b", Target: "/data"}},
			field:   "volumes[0].source",
		},
		{
			name:    "unsupported type",
			volumes: []VolumeMapping{{Type: "tmpfs", Source: "/data", Target: "/data"}},
			field:   "volumes[0].type",
		},
	}

	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateVolumes(tt.volumes)
			if err == nil {
				t.Fatal("ValidateVolumes() accepted invalid mapping")
			}
			var validationErr *ValidationError
			if !errors.As(err, &validationErr) || validationErr.Field != tt.field {
				t.Fatalf("ValidateVolumes() error = %v, want field %q", err, tt.field)
			}
		})
	}
}

func TestValidateLimits(t *testing.T) {
	valid := [][2]int64{
		{0, 0},
		{MinMemoryLimitBytes, MinMemoryLimitBytes},
		{MaxNanoCPUs, MaxMemoryLimitBytes},
		{1_000_000_000, 256 * 1024 * 1024},
	}
	for _, limits := range valid {
		if err := ValidateLimits(limits[0], limits[1]); err != nil {
			t.Errorf("ValidateLimits(%d, %d) error = %v", limits[0], limits[1], err)
		}
	}

	invalid := []struct {
		name   string
		nano   int64
		memory int64
		field  string
	}{
		{name: "negative cpu", nano: -1, field: "cpu_limit_nano"},
		{name: "cpu too large", nano: MaxNanoCPUs + 1, field: "cpu_limit_nano"},
		{name: "negative memory", memory: -1, field: "memory_limit_bytes"},
		{name: "memory below minimum", memory: MinMemoryLimitBytes - 1, field: "memory_limit_bytes"},
		{name: "memory too large", memory: MaxMemoryLimitBytes + 1, field: "memory_limit_bytes"},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateLimits(tt.nano, tt.memory)
			if err == nil {
				t.Fatal("ValidateLimits() accepted invalid limits")
			}
			var validationErr *ValidationError
			if !errors.As(err, &validationErr) || validationErr.Field != tt.field {
				t.Fatalf("ValidateLimits() error = %v, want field %q", err, tt.field)
			}
		})
	}
}

func TestImageValidationAndComposition(t *testing.T) {
	validRepos := []string{
		"app",
		"ghcr.io/example/app",
		"ghcr.io/example/team/app",
		"localhost:5000/app",
	}
	for _, repo := range validRepos {
		if err := ValidateImageRepo(repo); err != nil {
			t.Errorf("ValidateImageRepo(%q) error = %v", repo, err)
		}
	}

	invalidRepos := []string{
		"",
		"ghcr.io/example/app:v1",
		"ghcr.io/example/app@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"https://ghcr.io/example/app",
		"ghcr.io/example/app ",
		" ghcr.io/example/app",
		"ghcr.io/example/app\n",
		strings.Repeat("a", 513),
	}
	for _, repo := range invalidRepos {
		if err := ValidateImageRepo(repo); err == nil {
			t.Errorf("ValidateImageRepo(%q) accepted invalid repo", repo)
		}
	}

	validTags := []string{
		"v1",
		"1.2.3",
		"release-2026_01",
		"latest",
		strings.Repeat("a", 128),
	}
	for _, tag := range validTags {
		if err := ValidateImageTag(tag); err != nil {
			t.Errorf("ValidateImageTag(%q) error = %v", tag, err)
		}
	}

	invalidTags := []string{
		"",
		".hidden",
		"-leading",
		"has space",
		"has:colon",
		"has/slash",
		"has@at",
		"bad!tag",
		strings.Repeat("a", 129),
	}
	for _, tag := range invalidTags {
		if err := ValidateImageTag(tag); err == nil {
			t.Errorf("ValidateImageTag(%q) accepted invalid tag", tag)
		}
	}

	if err := ValidateImage("ghcr.io/example/app:v1"); err != nil {
		t.Errorf("ValidateImage(valid) error = %v", err)
	}
	for _, image := range []string{
		"",
		"ghcr.io/example/app",
		"ghcr.io/example/app@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"https://ghcr.io/example/app:v1",
		"ghcr.io/example/app:v1 ",
	} {
		if err := ValidateImage(image); err == nil {
			t.Errorf("ValidateImage(%q) accepted invalid image", image)
		}
	}

	composed, err := ComposeImage("ghcr.io/example/app", "v1.2.3")
	if err != nil {
		t.Fatalf("ComposeImage() error = %v", err)
	}
	if composed != "ghcr.io/example/app:v1.2.3" {
		t.Errorf("ComposeImage() = %q, want repo:tag", composed)
	}
	if _, err := ComposeImage("ghcr.io/example/app:v1", "v2"); err == nil {
		t.Error("ComposeImage() accepted a tag in the repository")
	}
	if _, err := ComposeImage("ghcr.io/example/app", "bad tag"); err == nil {
		t.Error("ComposeImage() accepted an invalid tag")
	}
}

func TestIdentityValidationAndDeterministicContainerName(t *testing.T) {
	if err := ValidateIdentityFields("project-1", "deploy-1"); err != nil {
		t.Fatalf("ValidateIdentityFields() error = %v", err)
	}

	invalidIdentities := [][2]string{
		{"", "deploy-1"},
		{"project-1", ""},
		{"-project", "deploy-1"},
		{"project-1", "deploy/slash"},
		{"project-1", "deploy space"},
		{strings.Repeat("p", 65), "deploy-1"},
		{"project-1", "deploy-1\n"},
	}
	for _, identity := range invalidIdentities {
		if err := ValidateIdentityFields(identity[0], identity[1]); err == nil {
			t.Errorf("ValidateIdentityFields(%q, %q) accepted invalid identity", identity[0], identity[1])
		}
	}

	name, err := ContainerName("project-1", "deploy-1")
	if err != nil {
		t.Fatalf("ContainerName() error = %v", err)
	}
	again, err := ContainerName("project-1", "deploy-1")
	if err != nil {
		t.Fatalf("ContainerName() second call error = %v", err)
	}
	if name != again {
		t.Errorf("ContainerName() not deterministic: %q != %q", name, again)
	}
	if !strings.HasPrefix(name, "dockshift-project-1-deploy-1-") {
		t.Errorf("ContainerName() = %q, want dockshift prefix", name)
	}

	dockerName, err := docker.ContainerName(docker.ContainerIdentity{
		ProjectID:    "project-1",
		DeploymentID: "deploy-1",
	})
	if err != nil {
		t.Fatalf("docker.ContainerName() error = %v", err)
	}
	if name != dockerName {
		t.Errorf("ContainerName() = %q, docker package = %q; derivations must match", name, dockerName)
	}

	ambiguousA, err := ContainerName("ab", "c")
	if err != nil {
		t.Fatal(err)
	}
	ambiguousB, err := ContainerName("a", "bc")
	if err != nil {
		t.Fatal(err)
	}
	if ambiguousA == ambiguousB {
		t.Errorf("ContainerName() collision for ambiguous identities: %q", ambiguousA)
	}

	if err := ValidateContainerID("abc123DEF"); err != nil {
		t.Errorf("ValidateContainerID(valid) error = %v", err)
	}
	for _, id := range []string{"", "-abc", "abc/def", "abc def", "abc\n", strings.Repeat("a", 257)} {
		if err := ValidateContainerID(id); err == nil {
			t.Errorf("ValidateContainerID(%q) accepted invalid id", id)
		}
	}

	if err := ValidateReportedContainerIdentity("project-1", "deploy-1", "container-id-1", name); err != nil {
		t.Errorf("ValidateReportedContainerIdentity(valid) error = %v", err)
	}

	invalidReported := []struct {
		name       string
		container  string
		identifier string
		field      string
	}{
		{name: "missing id", container: "", identifier: name, field: "container_id"},
		{name: "missing name", container: "container-1", identifier: "", field: "container_name"},
		{name: "invalid id", container: "bad/id", identifier: name, field: "container_id"},
		{name: "wrong name", container: "container-1", identifier: "dockshift-other", field: "container_name"},
	}
	for _, tt := range invalidReported {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateReportedContainerIdentity(
				"project-1",
				"deploy-1",
				tt.container,
				tt.identifier,
			)
			if err == nil {
				t.Fatal("ValidateReportedContainerIdentity() accepted invalid identity")
			}
			var validationErr *ValidationError
			if !errors.As(err, &validationErr) || validationErr.Field != tt.field {
				t.Fatalf("ValidateReportedContainerIdentity() error = %v, want field %q", err, tt.field)
			}
		})
	}
}

func TestEffectivePorts(t *testing.T) {
	configured := []PortMapping{
		{ContainerPort: 8080, HostPort: 18080, HostIP: "127.0.0.1"},
	}
	effective, err := EffectivePorts(configured, 3000)
	if err != nil {
		t.Fatalf("EffectivePorts(configured) error = %v", err)
	}
	if len(effective) != 1 || effective[0] != configured[0] {
		t.Fatalf("EffectivePorts(configured) = %+v, want %+v", effective, configured)
	}
	effective[0].HostPort = 9999
	if configured[0].HostPort != 18080 {
		t.Error("EffectivePorts() did not return a copy of configured ports")
	}

	legacy, err := EffectivePorts(nil, 8080)
	if err != nil {
		t.Fatalf("EffectivePorts(legacy) error = %v", err)
	}
	wantLegacy := []PortMapping{{ContainerPort: 8080, HostPort: 0, HostIP: ""}}
	if len(legacy) != 1 || legacy[0] != wantLegacy[0] {
		t.Errorf("EffectivePorts(legacy) = %+v, want %+v", legacy, wantLegacy)
	}

	for _, legacyPort := range []int{-1, 0, 65536} {
		if _, err := EffectivePorts(nil, legacyPort); err == nil {
			t.Errorf("EffectivePorts(nil, %d) accepted invalid legacy port", legacyPort)
		}
	}

	if _, err := EffectivePorts([]PortMapping{{ContainerPort: 0}}, 8080); err == nil {
		t.Error("EffectivePorts() accepted invalid explicit port")
	}
}

func TestPortsJSONParsingAndMarshaling(t *testing.T) {
	for _, raw := range []string{"", "   ", "[]", "null"} {
		ports, err := ParsePortsJSON(raw)
		if err != nil {
			t.Errorf("ParsePortsJSON(%q) error = %v", raw, err)
		}
		if ports == nil || len(ports) != 0 {
			t.Errorf("ParsePortsJSON(%q) = %#v, want empty non-nil slice", raw, ports)
		}
	}

	parsed, err := ParsePortsJSON(`[{"container_port":8080,"host_port":18080,"host_ip":"127.0.0.1"}]`)
	if err != nil {
		t.Fatalf("ParsePortsJSON(valid) error = %v", err)
	}
	if len(parsed) != 1 ||
		parsed[0].ContainerPort != 8080 ||
		parsed[0].HostPort != 18080 ||
		parsed[0].HostIP != "127.0.0.1" {
		t.Errorf("ParsePortsJSON(valid) = %+v", parsed)
	}

	canonical, err := MarshalPortsJSON(nil)
	if err != nil {
		t.Fatalf("MarshalPortsJSON(nil) error = %v", err)
	}
	if canonical != "[]" {
		t.Errorf("MarshalPortsJSON(nil) = %q, want []", canonical)
	}
	canonical, err = MarshalPortsJSON(parsed)
	if err != nil {
		t.Fatalf("MarshalPortsJSON(parsed) error = %v", err)
	}
	roundTripped, err := ParsePortsJSON(canonical)
	if err != nil {
		t.Fatalf("ParsePortsJSON(round-trip) error = %v", err)
	}
	if len(roundTripped) != 1 || roundTripped[0] != parsed[0] {
		t.Errorf("ports round trip = %+v, want %+v", roundTripped, parsed)
	}

	invalidJSON := []string{
		`{`,
		`{"container_port":8080}`,
		`[{"container_port":8080,"unknown":true}]`,
		`[{"container_port":0}]`,
		`[{"container_port":8080}] trailing`,
	}
	for _, raw := range invalidJSON {
		if _, err := ParsePortsJSON(raw); err == nil {
			t.Errorf("ParsePortsJSON(%q) accepted invalid JSON", raw)
		}
	}

	if _, err := MarshalPortsJSON([]PortMapping{{ContainerPort: 0}}); err == nil {
		t.Error("MarshalPortsJSON() accepted invalid port")
	}
}

func TestVolumesJSONParsingAndMarshaling(t *testing.T) {
	for _, raw := range []string{"", "   ", "[]", "null"} {
		volumes, err := ParseVolumesJSON(raw)
		if err != nil {
			t.Errorf("ParseVolumesJSON(%q) error = %v", raw, err)
		}
		if volumes == nil || len(volumes) != 0 {
			t.Errorf("ParseVolumesJSON(%q) = %#v, want empty non-nil slice", raw, volumes)
		}
	}

	parsed, err := ParseVolumesJSON(`[{"type":"bind","source":"/data","target":"/app/data","read_only":true}]`)
	if err != nil {
		t.Fatalf("ParseVolumesJSON(valid) error = %v", err)
	}
	if len(parsed) != 1 ||
		parsed[0].Type != "bind" ||
		parsed[0].Source != "/data" ||
		parsed[0].Target != "/app/data" ||
		!parsed[0].ReadOnly {
		t.Errorf("ParseVolumesJSON(valid) = %+v", parsed)
	}

	canonical, err := MarshalVolumesJSON(nil)
	if err != nil {
		t.Fatalf("MarshalVolumesJSON(nil) error = %v", err)
	}
	if canonical != "[]" {
		t.Errorf("MarshalVolumesJSON(nil) = %q, want []", canonical)
	}
	canonical, err = MarshalVolumesJSON(parsed)
	if err != nil {
		t.Fatalf("MarshalVolumesJSON(parsed) error = %v", err)
	}
	roundTripped, err := ParseVolumesJSON(canonical)
	if err != nil {
		t.Fatalf("ParseVolumesJSON(round-trip) error = %v", err)
	}
	if len(roundTripped) != 1 || roundTripped[0] != parsed[0] {
		t.Errorf("volumes round trip = %+v, want %+v", roundTripped, parsed)
	}

	invalidJSON := []string{
		`{`,
		`{"source":"/data"}`,
		`[{"source":"/data","target":"/data","unknown":true}]`,
		`[{"source":"/data","target":"relative"}]`,
		`[{"source":"/data","target":"/data"}] trailing`,
	}
	for _, raw := range invalidJSON {
		if _, err := ParseVolumesJSON(raw); err == nil {
			t.Errorf("ParseVolumesJSON(%q) accepted invalid JSON", raw)
		}
	}

	if _, err := MarshalVolumesJSON([]VolumeMapping{{Source: "/data", Target: "relative"}}); err == nil {
		t.Error("MarshalVolumesJSON() accepted invalid volume")
	}
}

func TestValidateHealthcheck(t *testing.T) {
	validHTTP := Healthcheck{
		Enabled:            true,
		Type:               HealthcheckTypeHTTP,
		TimeoutSeconds:     30,
		IntervalSeconds:    10,
		FailureThreshold:   3,
		HTTPPath:           "/health",
		HTTPPort:           8080,
		HTTPExpectedStatus: 200,
	}
	if err := ValidateHealthcheck(validHTTP); err != nil {
		t.Fatalf("valid HTTP healthcheck: %v", err)
	}

	validTCP := Healthcheck{
		Enabled:          true,
		Type:             HealthcheckTypeTCP,
		TimeoutSeconds:   5,
		IntervalSeconds:  2,
		FailureThreshold: 1,
		TCPPort:          5432,
	}
	if err := ValidateHealthcheck(validTCP); err != nil {
		t.Fatalf("valid TCP healthcheck: %v", err)
	}

	if err := ValidateHealthcheck(Healthcheck{}); err != nil {
		t.Fatalf("disabled healthcheck: %v", err)
	}
	if err := ValidateHealthcheck(Healthcheck{Enabled: false, Type: "bogus"}); err != nil {
		t.Fatalf("disabled healthcheck with invalid fields should be ignored: %v", err)
	}

	cases := []struct {
		name  string
		hc    Healthcheck
		field string
	}{
		{name: "unknown type", hc: Healthcheck{Enabled: true, Type: "udp", TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1}, field: "healthcheck.type"},
		{name: "missing type", hc: Healthcheck{Enabled: true, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1}, field: "healthcheck.type"},
		{name: "timeout non-positive", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeTCP, TimeoutSeconds: 0, IntervalSeconds: 1, FailureThreshold: 1, TCPPort: 80}, field: "healthcheck.timeout_seconds"},
		{name: "interval non-positive", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeTCP, TimeoutSeconds: 1, IntervalSeconds: 0, FailureThreshold: 1, TCPPort: 80}, field: "healthcheck.interval_seconds"},
		{name: "failure threshold non-positive", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeTCP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 0, TCPPort: 80}, field: "healthcheck.failure_threshold"},
		{name: "http missing path", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeHTTP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, HTTPPort: 80, HTTPExpectedStatus: 200}, field: "healthcheck.http_path"},
		{name: "http relative path", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeHTTP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, HTTPPath: "health", HTTPPort: 80, HTTPExpectedStatus: 200}, field: "healthcheck.http_path"},
		{name: "http bad port", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeHTTP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, HTTPPath: "/health", HTTPPort: 0, HTTPExpectedStatus: 200}, field: "healthcheck.http_port"},
		{name: "http bad expected status low", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeHTTP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, HTTPPath: "/health", HTTPPort: 80, HTTPExpectedStatus: 99}, field: "healthcheck.http_expected_status"},
		{name: "http bad expected status high", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeHTTP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, HTTPPath: "/health", HTTPPort: 80, HTTPExpectedStatus: 600}, field: "healthcheck.http_expected_status"},
		{name: "tcp bad port", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeTCP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, TCPPort: 70000}, field: "healthcheck.tcp_port"},
		{name: "tcp missing port", hc: Healthcheck{Enabled: true, Type: HealthcheckTypeTCP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1}, field: "healthcheck.tcp_port"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateHealthcheck(tc.hc)
			if err == nil {
				t.Fatal("expected error")
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("error type = %T, want *ValidationError", err)
			}
			if ve.Field != tc.field {
				t.Fatalf("field = %q, want %q (err=%v)", ve.Field, tc.field, err)
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("expected ErrInvalidConfig: %v", err)
			}
		})
	}
}

func TestHealthcheckJSONParsingAndMarshaling(t *testing.T) {
	disabled, err := ParseHealthcheckJSON("")
	if err != nil {
		t.Fatalf("empty: %v", err)
	}
	if disabled.Enabled {
		t.Fatalf("expected disabled, got %+v", disabled)
	}
	disabled, err = ParseHealthcheckJSON("null")
	if err != nil {
		t.Fatalf("null: %v", err)
	}
	if disabled.Enabled {
		t.Fatalf("expected disabled for null")
	}

	raw := `{"enabled":true,"type":"http","timeout_seconds":30,"interval_seconds":10,"failure_threshold":3,"http_path":"/health","http_port":8080,"http_expected_status":200,"tcp_port":0}`
	hc, err := ParseHealthcheckJSON(raw)
	if err != nil {
		t.Fatalf("parse valid: %v", err)
	}
	if !hc.Enabled || hc.Type != "http" || hc.HTTPPath != "/health" || hc.HTTPPort != 8080 || hc.HTTPExpectedStatus != 200 {
		t.Fatalf("unexpected hc: %+v", hc)
	}
	encoded, err := MarshalHealthcheckJSON(hc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	hc2, err := ParseHealthcheckJSON(encoded)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if hc2 != hc {
		t.Fatalf("round trip mismatch: %+v vs %+v", hc2, hc)
	}

	// unknown field rejected
	if _, err := ParseHealthcheckJSON(`{"enabled":false,"unknown":1}`); err == nil {
		t.Fatal("expected unknown field error")
	}
	// malformed JSON
	if _, err := ParseHealthcheckJSON("{"); err == nil {
		t.Fatal("expected malformed json error")
	}
	// invalid config
	if _, err := ParseHealthcheckJSON(`{"enabled":true,"type":"http","timeout_seconds":1,"interval_seconds":1,"failure_threshold":1,"http_path":"nope","http_port":80,"http_expected_status":200,"tcp_port":0}`); err == nil {
		t.Fatal("expected invalid config error")
	}
}

func TestResolveProjectHealthcheckLegacyCompatibility(t *testing.T) {
	// no explicit config, no legacy => disabled
	hc, err := ResolveProjectHealthcheck("", "", 0, 8080)
	if err != nil {
		t.Fatalf("disabled: %v", err)
	}
	if hc.Enabled {
		t.Fatalf("expected disabled, got %+v", hc)
	}

	// legacy columns => enabled HTTP derived
	hc, err = ResolveProjectHealthcheck("", "/health", 30, 8080)
	if err != nil {
		t.Fatalf("legacy: %v", err)
	}
	if !hc.Enabled || hc.Type != HealthcheckTypeHTTP || hc.TimeoutSeconds != 30 || hc.IntervalSeconds != DefaultHealthcheckIntervalSeconds || hc.FailureThreshold != DefaultHealthcheckFailureThreshold || hc.HTTPPath != "/health" || hc.HTTPPort != 8080 || hc.HTTPExpectedStatus != DefaultHealthcheckHTTPExpectedStatus {
		t.Fatalf("unexpected legacy hc: %+v", hc)
	}

	// explicit JSON takes precedence
	raw := `{"enabled":true,"type":"tcp","timeout_seconds":5,"interval_seconds":2,"failure_threshold":7,"http_path":"","http_port":0,"http_expected_status":0,"tcp_port":5432}`
	hc, err = ResolveProjectHealthcheck(raw, "/health", 30, 8080)
	if err != nil {
		t.Fatalf("explicit: %v", err)
	}
	if hc.Type != HealthcheckTypeTCP || hc.TCPPort != 5432 || hc.FailureThreshold != 7 {
		t.Fatalf("unexpected explicit hc: %+v", hc)
	}
}

func TestHealthcheckValidationErrorsDoNotLeakSecrets(t *testing.T) {
	secret := "super-secret-env-value"
	cfg := Config{
		ImageRepo: "ghcr.io/example/app",
		Env:       []EnvVar{{Key: "TOKEN", Value: secret}},
		Healthcheck: Healthcheck{
			Enabled:            true,
			Type:               HealthcheckTypeHTTP,
			TimeoutSeconds:     1,
			IntervalSeconds:    1,
			FailureThreshold:   1,
			HTTPPath:           "bad",
			HTTPPort:           80,
			HTTPExpectedStatus: 200,
		},
	}
	err := ValidateConfig(cfg)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked secret: %v", err)
	}
}
