package docker

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/client"
)

const (
	EnvHost           = "DOCKSHIFT_DOCKER_HOST"
	EnvRequestTimeout = "DOCKSHIFT_DOCKER_REQUEST_TIMEOUT"
	EnvPullTimeout    = "DOCKSHIFT_DOCKER_PULL_TIMEOUT"

	DefaultHost           = client.DefaultDockerHost
	DefaultRequestTimeout = 30 * time.Second
	DefaultPullTimeout    = 10 * time.Minute
)

// Config configures the Docker Engine adapter. Zero values use defaults.
type Config struct {
	Host           string
	RequestTimeout time.Duration
	PullTimeout    time.Duration
}

// DefaultConfig returns the adapter configuration defaults.
func DefaultConfig() Config {
	return Config{
		Host:           DefaultHost,
		RequestTimeout: DefaultRequestTimeout,
		PullTimeout:    DefaultPullTimeout,
	}
}

// ConfigError describes a configuration field that failed validation.
// Its message contains only the variable/field name and reason, never a
// raw Docker host containing credentials or other sensitive values.
type ConfigError struct {
	Field  string
	Reason string
}

func (e *ConfigError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Field == "" {
		return fmt.Sprintf("%s: %s", ErrInvalidConfig, e.Reason)
	}
	return fmt.Sprintf("%s: %s: %s", ErrInvalidConfig, e.Field, e.Reason)
}

func (e *ConfigError) Unwrap() error {
	return ErrInvalidConfig
}

// LoadConfig loads and validates Docker adapter configuration from the
// process environment.
func LoadConfig() (Config, error) {
	return LoadConfigFromEnv(os.Getenv)
}

// LoadConfigFromEnv loads and validates Docker adapter configuration from
// the supplied environment lookup function. Empty host/timeouts fall back
// to defaults.
func LoadConfigFromEnv(getenv func(string) string) (Config, error) {
	if getenv == nil {
		return Config{}, &ConfigError{Reason: "environment lookup is required"}
	}

	cfg := DefaultConfig()

	host := getenv(EnvHost)
	if host != "" {
		cfg.Host = host
	}

	for _, field := range []struct {
		env  string
		dest *time.Duration
	}{
		{env: EnvRequestTimeout, dest: &cfg.RequestTimeout},
		{env: EnvPullTimeout, dest: &cfg.PullTimeout},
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
		if parsed <= 0 {
			return Config{}, &ConfigError{
				Field:  field.env,
				Reason: "must be greater than zero",
			}
		}
		*field.dest = parsed
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// WithDefaults returns a copy of Config with zero/empty fields replaced by
// defaults. Negative durations are left intact so Validate can reject them.
func (c Config) WithDefaults() Config {
	if c.Host == "" {
		c.Host = DefaultHost
	}
	if c.RequestTimeout == 0 {
		c.RequestTimeout = DefaultRequestTimeout
	}
	if c.PullTimeout == 0 {
		c.PullTimeout = DefaultPullTimeout
	}
	return c
}

// Validate checks the configuration. It never includes raw host
// credentials or other sensitive values in the returned error.
func (c Config) Validate() error {
	cfg := c.WithDefaults()

	if err := validateHost(cfg.Host); err != nil {
		return &ConfigError{
			Field:  EnvHost,
			Reason: err.Error(),
		}
	}
	if cfg.RequestTimeout <= 0 {
		return &ConfigError{
			Field:  EnvRequestTimeout,
			Reason: "must be greater than zero",
		}
	}
	if cfg.PullTimeout <= 0 {
		return &ConfigError{
			Field:  EnvPullTimeout,
			Reason: "must be greater than zero",
		}
	}
	return nil
}

func validateHost(host string) error {
	if host == "" {
		return errors.New("is required")
	}
	if strings.TrimSpace(host) != host || strings.ContainsAny(host, "\x00\r\n\t ") {
		return errors.New("must not contain whitespace or control characters")
	}

	scheme, rest, ok := strings.Cut(host, "://")
	if !ok || scheme == "" || rest == "" {
		return errors.New("must be a Docker host URL such as unix:///var/run/docker.sock")
	}

	switch scheme {
	case "unix":
		if !strings.HasPrefix(rest, "/") {
			return errors.New("unix host must use an absolute socket path")
		}
		if strings.ContainsAny(rest, "?#") {
			return errors.New("unix host must not include a query or fragment")
		}
	case "tcp", "http", "https":
		parsed, err := url.Parse(host)
		if err != nil {
			return errors.New("must be a valid URL")
		}
		if parsed.Host == "" || parsed.Hostname() == "" {
			return errors.New("must include a host")
		}
		if parsed.User != nil {
			return errors.New("must not include credentials")
		}
		if parsed.Path != "" {
			return errors.New("must not include a path")
		}
		if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
			return errors.New("must not include a query or fragment")
		}
		if port := parsed.Port(); port != "" {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 {
				return errors.New("must include a valid port")
			}
		}
	default:
		return errors.New("must use unix, tcp, http, or https")
	}
	return nil
}

// String returns a log-safe representation of the configuration. Any URL
// credentials in a manually constructed Config are redacted.
func (c Config) String() string {
	host := c.Host
	if parsed, err := url.Parse(host); err != nil {
		host = "<invalid>"
	} else if parsed.User != nil {
		parsed.User = url.User("redacted")
		host = parsed.String()
	}
	return fmt.Sprintf(
		"Config{Host:%q, RequestTimeout:%s, PullTimeout:%s}",
		host,
		c.RequestTimeout,
		c.PullTimeout,
	)
}
