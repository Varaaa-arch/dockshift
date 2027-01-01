package docker

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Host != client.DefaultDockerHost {
		t.Fatalf("Host = %q, want %q", cfg.Host, client.DefaultDockerHost)
	}
	if cfg.RequestTimeout != 30*time.Second {
		t.Fatalf("RequestTimeout = %s, want 30s", cfg.RequestTimeout)
	}
	if cfg.PullTimeout != 10*time.Minute {
		t.Fatalf("PullTimeout = %s, want 10m", cfg.PullTimeout)
	}
}

func TestConfigWithDefaults(t *testing.T) {
	cfg := (Config{}).WithDefaults()
	if cfg != DefaultConfig() {
		t.Fatalf("WithDefaults() = %+v, want %+v", cfg, DefaultConfig())
	}

	negative := Config{
		Host:           "tcp://127.0.0.1:2375",
		RequestTimeout: -time.Second,
		PullTimeout:    -time.Minute,
	}
	defaulted := negative.WithDefaults()
	if defaulted.RequestTimeout != -time.Second || defaulted.PullTimeout != -time.Minute {
		t.Fatalf("WithDefaults() changed negative durations: %+v", defaulted)
	}
}

func TestLoadConfigFromEnvDefaultsAndValues(t *testing.T) {
	cfg, err := LoadConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatalf("LoadConfigFromEnv() error = %v", err)
	}
	if cfg != DefaultConfig() {
		t.Fatalf("default config = %+v, want %+v", cfg, DefaultConfig())
	}

	env := map[string]string{
		EnvHost:           "unix:///tmp/dockshift-docker.sock",
		EnvRequestTimeout: "3s",
		EnvPullTimeout:    "2m",
	}
	cfg, err = LoadConfigFromEnv(func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("LoadConfigFromEnv() error = %v", err)
	}
	if cfg.Host != env[EnvHost] {
		t.Errorf("Host = %q, want %q", cfg.Host, env[EnvHost])
	}
	if cfg.RequestTimeout != 3*time.Second {
		t.Errorf("RequestTimeout = %s, want 3s", cfg.RequestTimeout)
	}
	if cfg.PullTimeout != 2*time.Minute {
		t.Errorf("PullTimeout = %s, want 2m", cfg.PullTimeout)
	}
}

func TestLoadConfigFromEnvRejectsInvalidValuesWithoutSecrets(t *testing.T) {
	tests := []struct {
		name   string
		env    map[string]string
		field  string
		forbid string
	}{
		{
			name: "invalid host scheme",
			env: map[string]string{
				EnvHost: "ftp://127.0.0.1:2375",
			},
			field: EnvHost,
		},
		{
			name: "whitespace host",
			env: map[string]string{
				EnvHost: "   ",
			},
			field: EnvHost,
		},
		{
			name: "host with credentials",
			env: map[string]string{
				EnvHost: "tcp://user:super-secret@127.0.0.1:2375",
			},
			field:  EnvHost,
			forbid: "super-secret",
		},
		{
			name: "invalid request duration",
			env: map[string]string{
				EnvRequestTimeout: "not-a-duration",
			},
			field: EnvRequestTimeout,
		},
		{
			name: "non-positive request duration",
			env: map[string]string{
				EnvRequestTimeout: "0s",
			},
			field: EnvRequestTimeout,
		},
		{
			name: "negative pull duration",
			env: map[string]string{
				EnvPullTimeout: "-1s",
			},
			field: EnvPullTimeout,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadConfigFromEnv(func(key string) string { return tt.env[key] })
			if err == nil {
				t.Fatal("LoadConfigFromEnv() error = nil, want error")
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("errors.Is(err, ErrInvalidConfig) = false; err = %v", err)
			}
			var configErr *ConfigError
			if !errors.As(err, &configErr) {
				t.Fatalf("error is not *ConfigError: %T", err)
			}
			if configErr.Field != tt.field {
				t.Errorf("ConfigError.Field = %q, want %q", configErr.Field, tt.field)
			}
			if tt.forbid != "" && strings.Contains(err.Error(), tt.forbid) {
				t.Errorf("error leaked %q: %v", tt.forbid, err)
			}
		})
	}
}

func TestLoadConfigFromEnvRequiresLookup(t *testing.T) {
	_, err := LoadConfigFromEnv(nil)
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("errors.Is(err, ErrInvalidConfig) = false; err = %v", err)
	}
}

func TestConfigValidateHosts(t *testing.T) {
	valid := []string{
		"unix:///var/run/docker.sock",
		"tcp://127.0.0.1:2375",
		"tcp://localhost",
		"http://127.0.0.1:2375",
		"https://docker.example.com:2376",
	}
	for _, host := range valid {
		t.Run("valid_"+host, func(t *testing.T) {
			cfg := Config{Host: host}
			if err := cfg.Validate(); err != nil {
				t.Errorf("Validate() error = %v", err)
			}
		})
	}

	zero := Config{}
	if err := zero.Validate(); err != nil {
		t.Errorf("zero-value Config.Validate() error = %v, want defaults to apply", err)
	}

	invalid := []string{
		"   ",
		"/var/run/docker.sock",
		"unix://relative.sock",
		"unix:///tmp/docker.sock?x=1",
		"unix:///tmp/docker.sock#frag",
		"tcp://",
		"tcp://:2375",
		"tcp://127.0.0.1:0",
		"tcp://127.0.0.1:70000",
		"tcp://127.0.0.1:abc",
		"tcp://user:pass@127.0.0.1:2375",
		"tcp://127.0.0.1:2375/path",
		"tcp://127.0.0.1:2375?x=1",
		"tcp://127.0.0.1:2375#frag",
		"http://127.0.0.1:2375/",
		"http://127.0.0.1:2375/api",
		"https://user@example.com:2376",
		"ftp://127.0.0.1:21",
		"ssh://127.0.0.1:22",
		"tcp://127.0.0.1:2375 extra",
		"tcp://127.0.0.1:2375\n",
	}
	for _, host := range invalid {
		t.Run("invalid_"+strings.ReplaceAll(host, "\n", "\\n"), func(t *testing.T) {
			cfg := Config{Host: host}
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("Validate(%q) error = nil, want error", host)
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("errors.Is(err, ErrInvalidConfig) = false; err = %v", err)
			}
		})
	}
}

func TestConfigStringRedactsCredentials(t *testing.T) {
	cfg := Config{
		Host:           "tcp://operator:very-secret-password@127.0.0.1:2375",
		RequestTimeout: 5 * time.Second,
		PullTimeout:    time.Minute,
	}
	rendered := cfg.String()
	if strings.Contains(rendered, "very-secret-password") || strings.Contains(rendered, "operator") {
		t.Fatalf("Config.String() leaked credentials: %s", rendered)
	}
	if !strings.Contains(rendered, "redacted") {
		t.Fatalf("Config.String() missing redaction marker: %s", rendered)
	}

	valid := Config{Host: "unix:///var/run/docker.sock"}.String()
	if !strings.Contains(valid, "unix:///var/run/docker.sock") {
		t.Fatalf("Config.String() changed valid host: %s", valid)
	}

	invalid := Config{Host: "://broken"}.String()
	if !strings.Contains(invalid, "<invalid>") {
		t.Fatalf("Config.String() invalid host = %s, want <invalid>", invalid)
	}
}

func TestConfigErrorStringAndUnwrap(t *testing.T) {
	cfgErr := &ConfigError{Field: "field", Reason: "bad"}
	if got := cfgErr.Error(); !strings.Contains(got, "field") || !strings.Contains(got, "bad") {
		t.Fatalf("ConfigError.Error() = %q", got)
	}
	if !errors.Is(cfgErr, ErrInvalidConfig) {
		t.Fatal("ConfigError does not unwrap to ErrInvalidConfig")
	}
	if got := (*ConfigError)(nil).Error(); got != "<nil>" {
		t.Fatalf("nil ConfigError.Error() = %q", got)
	}
}
