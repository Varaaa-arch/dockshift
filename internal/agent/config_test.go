package agent

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func mapEnv(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := LoadConfigFromEnv(mapEnv(map[string]string{
		EnvServerURL:  "http://127.0.0.1:8080",
		EnvAgentToken: "agent-token-secret",
	}))
	if err != nil {
		t.Fatalf("LoadConfigFromEnv() error = %v", err)
	}

	if cfg.ServerURL != "http://127.0.0.1:8080" {
		t.Errorf("ServerURL = %q", cfg.ServerURL)
	}
	if cfg.AgentToken != "agent-token-secret" {
		t.Errorf("AgentToken was not loaded")
	}
	if cfg.PollInterval != DefaultPollInterval {
		t.Errorf("PollInterval = %s, want %s", cfg.PollInterval, DefaultPollInterval)
	}
	if cfg.HeartbeatInterval != DefaultHeartbeatInterval {
		t.Errorf(
			"HeartbeatInterval = %s, want %s",
			cfg.HeartbeatInterval,
			DefaultHeartbeatInterval,
		)
	}
	if cfg.RequestTimeout != DefaultRequestTimeout {
		t.Errorf(
			"RequestTimeout = %s, want %s",
			cfg.RequestTimeout,
			DefaultRequestTimeout,
		)
	}
}

func TestLoadConfigCustomDurations(t *testing.T) {
	cfg, err := LoadConfigFromEnv(mapEnv(map[string]string{
		EnvServerURL:         "https://dockshift.example.test/",
		EnvAgentToken:        "agent-token-secret",
		EnvPollInterval:      "250ms",
		EnvHeartbeatInterval: "15s",
		EnvRequestTimeout:    "3s",
	}))
	if err != nil {
		t.Fatalf("LoadConfigFromEnv() error = %v", err)
	}

	if cfg.PollInterval != 250*time.Millisecond {
		t.Errorf("PollInterval = %s", cfg.PollInterval)
	}
	if cfg.HeartbeatInterval != 15*time.Second {
		t.Errorf("HeartbeatInterval = %s", cfg.HeartbeatInterval)
	}
	if cfg.RequestTimeout != 3*time.Second {
		t.Errorf("RequestTimeout = %s", cfg.RequestTimeout)
	}
}

func TestLoadConfigRejectsInvalidConfiguration(t *testing.T) {
	secret := "agent-token-should-not-leak"

	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "missing server URL",
			env: map[string]string{
				EnvAgentToken: secret,
			},
		},
		{
			name: "missing agent token",
			env: map[string]string{
				EnvServerURL: "http://127.0.0.1:8080",
			},
		},
		{
			name: "whitespace agent token",
			env: map[string]string{
				EnvServerURL:  "http://127.0.0.1:8080",
				EnvAgentToken: "   ",
			},
		},
		{
			name: "token with newline",
			env: map[string]string{
				EnvServerURL:  "http://127.0.0.1:8080",
				EnvAgentToken: "token\nvalue",
			},
		},
		{
			name: "relative server URL",
			env: map[string]string{
				EnvServerURL:  "/api",
				EnvAgentToken: secret,
			},
		},
		{
			name: "unsupported scheme",
			env: map[string]string{
				EnvServerURL:  "ftp://127.0.0.1:8080",
				EnvAgentToken: secret,
			},
		},
		{
			name: "server URL without host",
			env: map[string]string{
				EnvServerURL:  "http://",
				EnvAgentToken: secret,
			},
		},
		{
			name: "server URL with credentials",
			env: map[string]string{
				EnvServerURL:  "http://user:pass@127.0.0.1:8080",
				EnvAgentToken: secret,
			},
		},
		{
			name: "server URL with path",
			env: map[string]string{
				EnvServerURL:  "http://127.0.0.1:8080/prefix",
				EnvAgentToken: secret,
			},
		},
		{
			name: "server URL with query",
			env: map[string]string{
				EnvServerURL:  "http://127.0.0.1:8080?x=1",
				EnvAgentToken: secret,
			},
		},
		{
			name: "server URL with leading space",
			env: map[string]string{
				EnvServerURL:  " http://127.0.0.1:8080",
				EnvAgentToken: secret,
			},
		},
		{
			name: "invalid poll interval",
			env: map[string]string{
				EnvServerURL:    "http://127.0.0.1:8080",
				EnvAgentToken:   secret,
				EnvPollInterval: "soon",
			},
		},
		{
			name: "zero poll interval",
			env: map[string]string{
				EnvServerURL:    "http://127.0.0.1:8080",
				EnvAgentToken:   secret,
				EnvPollInterval: "0s",
			},
		},
		{
			name: "negative poll interval",
			env: map[string]string{
				EnvServerURL:    "http://127.0.0.1:8080",
				EnvAgentToken:   secret,
				EnvPollInterval: "-1s",
			},
		},
		{
			name: "invalid heartbeat interval",
			env: map[string]string{
				EnvServerURL:         "http://127.0.0.1:8080",
				EnvAgentToken:        secret,
				EnvHeartbeatInterval: "sometimes",
			},
		},
		{
			name: "zero heartbeat interval",
			env: map[string]string{
				EnvServerURL:         "http://127.0.0.1:8080",
				EnvAgentToken:        secret,
				EnvHeartbeatInterval: "0s",
			},
		},
		{
			name: "invalid request timeout",
			env: map[string]string{
				EnvServerURL:      "http://127.0.0.1:8080",
				EnvAgentToken:     secret,
				EnvRequestTimeout: "later",
			},
		},
		{
			name: "negative request timeout",
			env: map[string]string{
				EnvServerURL:      "http://127.0.0.1:8080",
				EnvAgentToken:     secret,
				EnvRequestTimeout: "-5s",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadConfigFromEnv(mapEnv(tt.env))
			if err == nil {
				t.Fatalf("expected error, got config %+v", cfg)
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("error = %v, want ErrInvalidConfig", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error leaked agent token: %v", err)
			}
		})
	}
}

func TestConfigStringRedactsSecrets(t *testing.T) {
	cfg := Config{
		ServerURL:         "http://user:password@127.0.0.1:8080",
		AgentToken:        "agent-token-secret",
		PollInterval:      time.Second,
		HeartbeatInterval: 2 * time.Second,
		RequestTimeout:    3 * time.Second,
	}

	rendered := cfg.String()
	if strings.Contains(rendered, cfg.AgentToken) {
		t.Errorf("config string leaked agent token: %s", rendered)
	}
	if strings.Contains(rendered, "password") {
		t.Errorf("config string leaked URL credentials: %s", rendered)
	}
	if !strings.Contains(rendered, "[REDACTED]") {
		t.Errorf("config string missing token redaction marker: %s", rendered)
	}
}

func TestConfigValidateRejectsNonPositiveDurations(t *testing.T) {
	base := Config{
		ServerURL:         "http://127.0.0.1:8080",
		AgentToken:        "agent-token-secret",
		PollInterval:      time.Second,
		HeartbeatInterval: time.Second,
		RequestTimeout:    time.Second,
	}

	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{
			name: "zero poll",
			mutate: func(c *Config) {
				c.PollInterval = 0
			},
		},
		{
			name: "zero heartbeat",
			mutate: func(c *Config) {
				c.HeartbeatInterval = 0
			},
		},
		{
			name: "zero request timeout",
			mutate: func(c *Config) {
				c.RequestTimeout = 0
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base
			tt.mutate(&cfg)
			if err := cfg.Validate(); !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("Validate() error = %v, want ErrInvalidConfig", err)
			}
		})
	}
}
