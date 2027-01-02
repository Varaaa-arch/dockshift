package agent

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"
)

const (
	EnvServerURL         = "DOCKSHIFT_SERVER_URL"
	EnvAgentToken        = "DOCKSHIFT_AGENT_TOKEN"
	EnvPollInterval      = "DOCKSHIFT_AGENT_POLL_INTERVAL"
	EnvHeartbeatInterval = "DOCKSHIFT_AGENT_HEARTBEAT_INTERVAL"
	EnvRequestTimeout    = "DOCKSHIFT_AGENT_REQUEST_TIMEOUT"
	EnvCaddyAdminURL     = "DOCKSHIFT_CADDY_ADMIN_URL"
	EnvCaddyAdminToken   = "DOCKSHIFT_CADDY_ADMIN_TOKEN"

	DefaultPollInterval      = 5 * time.Second
	DefaultHeartbeatInterval = 30 * time.Second
	DefaultRequestTimeout    = 10 * time.Second
)

var ErrInvalidConfig = errors.New("invalid agent configuration")

// ConfigError describes a configuration field that failed validation.
// Its message never includes the agent token or raw URL credentials.
type ConfigError struct {
	Field  string
	Reason string
}

func (e *ConfigError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("%s: %s", ErrInvalidConfig, e.Reason)
	}

	return fmt.Sprintf("%s: %s: %s", ErrInvalidConfig, e.Field, e.Reason)
}

func (e *ConfigError) Unwrap() error {
	return ErrInvalidConfig
}

// Config contains the runtime configuration for dockshift-agent.
// AgentToken is intentionally redacted from String output.
type Config struct {
	ServerURL         string
	AgentToken        string
	PollInterval      time.Duration
	HeartbeatInterval time.Duration
	RequestTimeout    time.Duration
	CaddyAdminURL     string
	CaddyAdminToken   string
}

// String returns a log-safe representation of the configuration. The
// agent token is always redacted, and URL credentials are removed if a
// manually constructed Config contains them.
func (c Config) String() string {
	serverURL := c.ServerURL
	if parsed, err := url.Parse(serverURL); err != nil {
		serverURL = "<invalid>"
	} else if parsed.User != nil {
		parsed.User = url.User("redacted")
		serverURL = parsed.String()
	}

	return fmt.Sprintf(
		"Config{ServerURL:%q, AgentToken:%q, PollInterval:%s, HeartbeatInterval:%s, RequestTimeout:%s, CaddyAdminURL:%q, CaddyAdminToken:%q}",
		serverURL,
		"[REDACTED]",
		c.PollInterval,
		c.HeartbeatInterval,
		c.RequestTimeout,
		c.CaddyAdminURL,
		"[REDACTED]",
	)
}

// LoadConfig loads and validates agent configuration from the process
// environment.
func LoadConfig() (Config, error) {
	return LoadConfigFromEnv(os.Getenv)
}

// LoadConfigFromEnv loads and validates agent configuration from the
// supplied environment lookup function. Defaults are applied for
// optional intervals and request timeout when the corresponding
// environment variables are empty.
func LoadConfigFromEnv(getenv func(string) string) (Config, error) {
	if getenv == nil {
		return Config{}, &ConfigError{
			Reason: "environment lookup is required",
		}
	}

	cfg := Config{
		ServerURL:         getenv(EnvServerURL),
		AgentToken:        getenv(EnvAgentToken),
		PollInterval:      DefaultPollInterval,
		HeartbeatInterval: DefaultHeartbeatInterval,
		RequestTimeout:    DefaultRequestTimeout,
		CaddyAdminURL:     strings.TrimSpace(getenv(EnvCaddyAdminURL)),
		CaddyAdminToken:   getenv(EnvCaddyAdminToken),
	}

	for _, field := range []struct {
		env  string
		dest *time.Duration
	}{
		{env: EnvPollInterval, dest: &cfg.PollInterval},
		{env: EnvHeartbeatInterval, dest: &cfg.HeartbeatInterval},
		{env: EnvRequestTimeout, dest: &cfg.RequestTimeout},
	} {
		raw := strings.TrimSpace(getenv(field.env))
		if raw == "" {
			continue
		}

		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return Config{}, &ConfigError{
				Field:  field.env,
				Reason: "must be a valid Go duration",
			}
		}

		*field.dest = parsed
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// Validate checks all configuration fields and enforces positive
// durations. It never includes secret values in errors.
func (c Config) Validate() error {
	if _, err := parseServerURL(c.ServerURL); err != nil {
		return &ConfigError{
			Field:  EnvServerURL,
			Reason: err.Error(),
		}
	}

	token := c.AgentToken
	if token == "" || strings.TrimSpace(token) == "" {
		return &ConfigError{
			Field:  EnvAgentToken,
			Reason: "is required",
		}
	}

	if strings.TrimSpace(token) != token {
		return &ConfigError{
			Field:  EnvAgentToken,
			Reason: "must not contain leading or trailing whitespace",
		}
	}

	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return &ConfigError{
				Field:  EnvAgentToken,
				Reason: "must not contain whitespace or control characters",
			}
		}
	}

	if strings.TrimSpace(c.CaddyAdminURL) != "" {
		parsed, err := url.Parse(strings.TrimSpace(c.CaddyAdminURL))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || strings.TrimSpace(parsed.Hostname()) == "" || parsed.User != nil {
			return &ConfigError{Field: EnvCaddyAdminURL, Reason: "must be an absolute http or https URL without credentials"}
		}
	}

	if c.PollInterval <= 0 {
		return &ConfigError{
			Field:  EnvPollInterval,
			Reason: "must be greater than zero",
		}
	}

	if c.HeartbeatInterval <= 0 {
		return &ConfigError{
			Field:  EnvHeartbeatInterval,
			Reason: "must be greater than zero",
		}
	}

	if c.RequestTimeout <= 0 {
		return &ConfigError{
			Field:  EnvRequestTimeout,
			Reason: "must be greater than zero",
		}
	}

	return nil
}

// parseServerURL validates the server base URL. The agent communicates
// with the server root, so paths other than "/" and credentials in URLs
// are rejected.
func parseServerURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("is required")
	}

	if strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, " \t\r\n") {
		return nil, errors.New("must be an absolute http or https URL")
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("must be an absolute http or https URL")
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("must use http or https")
	}

	if parsed.Host == "" || parsed.Hostname() == "" {
		return nil, errors.New("must include a host")
	}

	if parsed.User != nil {
		return nil, errors.New("must not include credentials")
	}

	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("must not include a query string or fragment")
	}

	if parsed.Path != "" && parsed.Path != "/" {
		return nil, errors.New("must not include a path")
	}

	return parsed, nil
}
