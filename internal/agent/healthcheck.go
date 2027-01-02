package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"dockshift/internal/containerconfig"
	"dockshift/internal/docker"
)

var (
	ErrHealthcheckFailed           = errors.New("health check failed")
	ErrHealthcheckTimeout          = errors.New("health check timeout")
	ErrHealthcheckCanceled         = errors.New("health check canceled")
	ErrHealthcheckTargetUnresolved = errors.New("health check target could not be resolved")
)

// HealthProbe executes a single health check attempt.
type HealthProbe interface {
	Probe(ctx context.Context) error
}

type HealthProbeFunc func(context.Context) error

func (f HealthProbeFunc) Probe(ctx context.Context) error { return f(ctx) }

type healthcheckRunner struct {
	inspect func(context.Context, string) (docker.ContainerInfo, error)
	dial    func(ctx context.Context, network, address string) (net.Conn, error)
	client  *http.Client
	now     func() time.Time
	sleep   func(context.Context, time.Duration) error
}

type healthcheckRunResult struct {
	Skipped bool
	Reason  string
}

func newHealthcheckRunner(runtime ContainerRuntime) *healthcheckRunner {
	return &healthcheckRunner{
		inspect: runtime.InspectContainer,
		dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, address)
		},
		client: &http.Client{
			// Timeout is controlled per-attempt via context.
			Timeout: 0,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now:   time.Now,
		sleep: sleepWithContext,
	}
}

func (r *healthcheckRunner) Run(ctx context.Context, containerRef string, hc containerconfig.Healthcheck) (healthcheckRunResult, error) {
	if !hc.Enabled {
		return healthcheckRunResult{Skipped: true, Reason: "healthcheck disabled"}, nil
	}
	if err := containerconfig.ValidateHealthcheck(hc); err != nil {
		return healthcheckRunResult{}, fmt.Errorf("%w: %v", ErrHealthcheckFailed, err)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	probe, err := r.buildProbe(containerRef, hc)
	if err != nil {
		return healthcheckRunResult{}, err
	}

	threshold := hc.FailureThreshold
	interval := time.Duration(hc.IntervalSeconds) * time.Second
	timeout := time.Duration(hc.TimeoutSeconds) * time.Second
	var lastErr error

	for attempt := 1; attempt <= threshold; attempt++ {
		if err := ctx.Err(); err != nil {
			return healthcheckRunResult{}, wrapHealthcheckContextError(err)
		}
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		err := probe.Probe(attemptCtx)
		cancel()
		if err == nil {
			return healthcheckRunResult{}, nil
		}
		lastErr = err
		if attempt == threshold {
			break
		}
		if err := ctx.Err(); err != nil {
			return healthcheckRunResult{}, wrapHealthcheckContextError(err)
		}
		if err := r.sleep(ctx, interval); err != nil {
			return healthcheckRunResult{}, wrapHealthcheckContextError(err)
		}
	}

	if lastErr == nil {
		lastErr = errors.New("health check did not succeed")
	}
	return healthcheckRunResult{}, fmt.Errorf("%w: %v", ErrHealthcheckFailed, redactHealthcheckError(lastErr))
}

func (r *healthcheckRunner) buildProbe(containerRef string, hc containerconfig.Healthcheck) (HealthProbe, error) {
	switch hc.Type {
	case containerconfig.HealthcheckTypeHTTP:
		return HealthProbeFunc(func(ctx context.Context) error {
			addr, err := r.resolveTarget(ctx, containerRef, hc.HTTPPort)
			if err != nil {
				return err
			}
			return r.probeHTTP(ctx, addr, hc.HTTPPath, hc.HTTPExpectedStatus)
		}), nil
	case containerconfig.HealthcheckTypeTCP:
		return HealthProbeFunc(func(ctx context.Context) error {
			addr, err := r.resolveTarget(ctx, containerRef, hc.TCPPort)
			if err != nil {
				return err
			}
			return r.probeTCP(ctx, addr)
		}), nil
	default:
		return nil, fmt.Errorf("%w: unsupported health check type %q", ErrHealthcheckFailed, hc.Type)
	}
}

func (r *healthcheckRunner) resolveTarget(ctx context.Context, containerRef string, port int) (string, error) {
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("%w: invalid health check port %d", ErrHealthcheckFailed, port)
	}
	info, err := r.inspect(ctx, containerRef)
	if err != nil {
		return "", fmt.Errorf("%w: inspect container: %v", ErrHealthcheckFailed, sanitizeErr(err))
	}

	// Prefer container network IP (actual Docker networking), deterministic by network name.
	if len(info.NetworkIPs) > 0 {
		names := make([]string, 0, len(info.NetworkIPs))
		for name, ip := range info.NetworkIPs {
			if strings.TrimSpace(ip) == "" {
				continue
			}
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			ip := strings.TrimSpace(info.NetworkIPs[name])
			if ip == "" || isLoopbackIP(ip) {
				continue
			}
			return net.JoinHostPort(ip, fmt.Sprintf("%d", port)), nil
		}
		// If only loopback was present (unlikely), use it deterministically.
		for _, name := range names {
			ip := strings.TrimSpace(info.NetworkIPs[name])
			if ip != "" {
				return net.JoinHostPort(ip, fmt.Sprintf("%d", port)), nil
			}
		}
	}

	// Fallback: published host binding for the target container port.
	// Only use an explicit non-loopback host address. Loopback/unspecified
	// bindings are not assumed reachable (the agent may run in another
	// container/network namespace).
	bindings := info.PublishedPorts[fmt.Sprintf("%d/tcp", port)]
	for _, b := range bindings {
		host := strings.TrimSpace(b.HostIP)
		hostPort := strings.TrimSpace(b.HostPort)
		if hostPort == "" {
			continue
		}
		if host == "" || host == "0.0.0.0" || host == "::" || isLoopbackIP(host) {
			continue
		}
		return net.JoinHostPort(host, hostPort), nil
	}
	if len(bindings) > 0 {
		return "", fmt.Errorf("%w: container port %d is published only on loopback/unspecified host address; container network IP unavailable", ErrHealthcheckTargetUnresolved, port)
	}

	return "", fmt.Errorf("%w: no container network IP or published host port for container port %d", ErrHealthcheckTargetUnresolved, port)
}

func (r *healthcheckRunner) probeHTTP(ctx context.Context, addr, path string, expectedStatus int) error {
	url := "http://" + addr + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("http health check request: %w", sanitizeErr(err))
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return classifyProbeErr(err, "http health check")
	}
	defer resp.Body.Close()
	// Drain small body to allow connection reuse; body is not trusted/logged.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != expectedStatus {
		return fmt.Errorf("http health check unexpected status: got %d want %d", resp.StatusCode, expectedStatus)
	}
	return nil
}

func (r *healthcheckRunner) probeTCP(ctx context.Context, addr string) error {
	conn, err := r.dial(ctx, "tcp", addr)
	if err != nil {
		return classifyProbeErr(err, "tcp health check")
	}
	_ = conn.Close()
	return nil
}

func classifyProbeErr(err error, prefix string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", prefix, ErrHealthcheckCanceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", prefix, ErrHealthcheckTimeout)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("%s: %w", prefix, ErrHealthcheckTimeout)
	}
	return fmt.Errorf("%s: %v", prefix, sanitizeErr(err))
}

func wrapHealthcheckContextError(err error) error {
	if errors.Is(err, context.Canceled) {
		return ErrHealthcheckCanceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrHealthcheckTimeout
	}
	return err
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func isLoopbackIP(ip string) bool {
	parsed := net.ParseIP(ip)
	return parsed != nil && parsed.IsLoopback()
}

func sanitizeErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	// Do not include full URLs with potential query secrets; our errors don't include them,
	// but keep this defensive.
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.ReplaceAll(msg, "\r", " ")
	return errors.New(msg)
}

func redactHealthcheckError(err error) error {
	return sanitizeErr(err)
}
