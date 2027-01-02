package caddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	ErrInvalidConfig      = errors.New("invalid caddy configuration")
	ErrRequestFailed      = errors.New("caddy admin request failed")
	ErrUnexpectedResponse = errors.New("unexpected caddy admin response")
)

type ConfigError struct {
	Field  string
	Reason string
}

func (e *ConfigError) Error() string {
	if e == nil {
		return ErrInvalidConfig.Error()
	}
	if e.Field == "" {
		return fmt.Sprintf("%s: %s", ErrInvalidConfig, e.Reason)
	}
	return fmt.Sprintf("%s: %s: %s", ErrInvalidConfig, e.Field, e.Reason)
}
func (e *ConfigError) Unwrap() error { return ErrInvalidConfig }

type Config struct {
	AdminURL       string
	AdminToken     string
	RequestTimeout time.Duration
}

func (c Config) String() string {
	return fmt.Sprintf("Config{AdminURL:%q, AdminToken:%q, RequestTimeout:%s}", c.AdminURL, "[REDACTED]", c.RequestTimeout)
}

type Client struct {
	adminURL string
	token    string
	http     *http.Client
}

func NewClient(cfg Config) (*Client, error) {
	cfg.AdminURL = strings.TrimSpace(cfg.AdminURL)
	if cfg.AdminURL == "" {
		return nil, &ConfigError{Field: "admin_url", Reason: "is required"}
	}
	parsed, err := url.Parse(cfg.AdminURL)
	if err != nil {
		return nil, &ConfigError{Field: "admin_url", Reason: "must be a valid URL"}
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, &ConfigError{Field: "admin_url", Reason: "scheme must be http or https"}
	}
	if strings.TrimSpace(parsed.Hostname()) == "" {
		return nil, &ConfigError{Field: "admin_url", Reason: "host is required"}
	}
	if parsed.User != nil {
		return nil, &ConfigError{Field: "admin_url", Reason: "must not include URL credentials"}
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 10 * time.Second
	}
	return &Client{
		adminURL: strings.TrimRight(parsed.String(), "/"),
		token:    cfg.AdminToken,
		http:     &http.Client{Timeout: cfg.RequestTimeout},
	}, nil
}

func (c *Client) GetConfig(ctx context.Context, path string) (json.RawMessage, error) {
	return c.do(ctx, http.MethodGet, path, nil)
}

func (c *Client) PostConfig(ctx context.Context, path string, body any) (json.RawMessage, error) {
	return c.do(ctx, http.MethodPost, path, body)
}

func (c *Client) PutConfig(ctx context.Context, path string, body any) (json.RawMessage, error) {
	return c.do(ctx, http.MethodPut, path, body)
}

func (c *Client) PatchConfig(ctx context.Context, path string, body any) (json.RawMessage, error) {
	return c.do(ctx, http.MethodPatch, path, body)
}

func (c *Client) DeleteConfig(ctx context.Context, path string) (json.RawMessage, error) {
	return c.do(ctx, http.MethodDelete, path, nil)
}

func (c *Client) do(ctx context.Context, method, configPath string, body any) (json.RawMessage, error) {
	if c == nil || c.http == nil || c.adminURL == "" {
		return nil, ErrInvalidConfig
	}
	if ctx == nil {
		ctx = context.Background()
	}
	endpoint, err := c.endpoint(configPath)
	if err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("%w: encode request: %v", ErrRequestFailed, err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %v", ErrRequestFailed, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(c.token) != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRequestFailed, sanitizeError(err))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("%w: status %d: %s", ErrRequestFailed, resp.StatusCode, sanitizeMessage(msg))
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	return json.RawMessage(data), nil
}

func (c *Client) endpoint(configPath string) (string, error) {
	p := strings.TrimSpace(configPath)
	if p == "" {
		p = "/config/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	// Allow config and id API paths (Caddy admin API).
	if p != "/config" && !strings.HasPrefix(p, "/config/") && !strings.HasPrefix(p, "/id/") {
		return "", &ConfigError{Field: "path", Reason: "must be under /config/ or /id/"}
	}
	return c.adminURL + p, nil
}

func sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(sanitizeMessage(err.Error()))
}
func sanitizeMessage(msg string) string {
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.ReplaceAll(msg, "\r", " ")
	if len(msg) > 512 {
		msg = msg[:512]
	}
	return msg
}
