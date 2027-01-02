package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dockshift/internal/containerconfig"
	"dockshift/internal/docker"
)

type fakeInspectRuntime struct {
	fakeContainerRuntime
	info docker.ContainerInfo
	err  error
}

func (f *fakeInspectRuntime) InspectContainer(ctx context.Context, ref string) (docker.ContainerInfo, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "inspect")
	f.mu.Unlock()
	if f.inspectFn != nil {
		return f.inspectFn(ctx, ref)
	}
	if f.err != nil {
		return docker.ContainerInfo{}, f.err
	}
	if f.info.ID != "" || len(f.info.NetworkIPs) > 0 || len(f.info.PublishedPorts) > 0 {
		return f.info, nil
	}
	return docker.ContainerInfo{ID: ref, Name: ref, NetworkIPs: map[string]string{"bridge": "172.18.0.2"}}, nil
}

func TestHealthcheckHTTP_SuccessExpectedStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	host, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port := 0
	_, _ = fmt.Sscanf(portStr, "%d", &port)

	rt := &fakeInspectRuntime{info: docker.ContainerInfo{ID: "c1", Name: "n1", NetworkIPs: map[string]string{"bridge": host}}}
	runner := newHealthcheckRunner(rt)
	runner.sleep = func(ctx context.Context, d time.Duration) error { return nil }

	_, err := runner.Run(context.Background(), "c1", containerconfig.Healthcheck{
		Enabled: true, Type: containerconfig.HealthcheckTypeHTTP,
		TimeoutSeconds: 2, IntervalSeconds: 1, FailureThreshold: 1,
		HTTPPath: "/health", HTTPPort: port, HTTPExpectedStatus: 200,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestHealthcheckHTTP_UnexpectedStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port := 0
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	rt := &fakeInspectRuntime{info: docker.ContainerInfo{ID: "c1", NetworkIPs: map[string]string{"bridge": "127.0.0.1"}}}
	runner := newHealthcheckRunner(rt)
	runner.sleep = func(ctx context.Context, d time.Duration) error { return nil }
	_, err := runner.Run(context.Background(), "c1", containerconfig.Healthcheck{Enabled: true, Type: containerconfig.HealthcheckTypeHTTP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, HTTPPath: "/", HTTPPort: port, HTTPExpectedStatus: 200})
	if err == nil {
		t.Fatal("expected error")
	}
	if !errors.Is(err, ErrHealthcheckFailed) {
		t.Fatalf("err=%v", err)
	}
}

func TestHealthcheckHTTP_Timeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port := 0
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	rt := &fakeInspectRuntime{info: docker.ContainerInfo{ID: "c1", NetworkIPs: map[string]string{"bridge": "127.0.0.1"}}}
	runner := newHealthcheckRunner(rt)
	runner.sleep = func(ctx context.Context, d time.Duration) error { return nil }
	_, err := runner.Run(context.Background(), "c1", containerconfig.Healthcheck{Enabled: true, Type: containerconfig.HealthcheckTypeHTTP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, HTTPPath: "/", HTTPPort: port, HTTPExpectedStatus: 200})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !errors.Is(err, ErrHealthcheckFailed) {
		t.Fatalf("err=%v", err)
	}
}

func TestHealthcheckTCP_SuccessAndRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, e := ln.Accept()
			if e != nil {
				return
			}
			c.Close()
		}
	}()

	rt := &fakeInspectRuntime{info: docker.ContainerInfo{ID: "c1", NetworkIPs: map[string]string{"bridge": "127.0.0.1"}}}
	runner := newHealthcheckRunner(rt)
	runner.sleep = func(ctx context.Context, d time.Duration) error { return nil }
	_, err = runner.Run(context.Background(), "c1", containerconfig.Healthcheck{Enabled: true, Type: containerconfig.HealthcheckTypeTCP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, TCPPort: port})
	if err != nil {
		t.Fatalf("tcp success: %v", err)
	}

	// refused (closed port)
	ln.Close()
	_, err = runner.Run(context.Background(), "c1", containerconfig.Healthcheck{Enabled: true, Type: containerconfig.HealthcheckTypeTCP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, TCPPort: port})
	if err == nil {
		t.Fatal("expected refused error")
	}
}

func TestHealthcheckRetryThenSuccess(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port := 0
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	rt := &fakeInspectRuntime{info: docker.ContainerInfo{ID: "c1", NetworkIPs: map[string]string{"bridge": "127.0.0.1"}}}
	runner := newHealthcheckRunner(rt)
	runner.sleep = func(ctx context.Context, d time.Duration) error { return nil }
	_, err := runner.Run(context.Background(), "c1", containerconfig.Healthcheck{Enabled: true, Type: containerconfig.HealthcheckTypeHTTP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 5, HTTPPath: "/", HTTPPort: port, HTTPExpectedStatus: 200})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls=%d want 3", calls.Load())
	}
}

func TestHealthcheckDisabledSkips(t *testing.T) {
	rt := &fakeInspectRuntime{}
	runner := newHealthcheckRunner(rt)
	res, err := runner.Run(context.Background(), "c1", containerconfig.Healthcheck{Enabled: false})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Skipped {
		t.Fatalf("expected skipped")
	}
}

func TestHealthcheckCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(2 * time.Second); w.WriteHeader(200) }))
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port := 0
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	rt := &fakeInspectRuntime{info: docker.ContainerInfo{ID: "c1", NetworkIPs: map[string]string{"bridge": "127.0.0.1"}}}
	runner := newHealthcheckRunner(rt)
	runner.sleep = func(ctx context.Context, d time.Duration) error { return sleepWithContext(ctx, d) }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := runner.Run(ctx, "c1", containerconfig.Healthcheck{Enabled: true, Type: containerconfig.HealthcheckTypeHTTP, TimeoutSeconds: 5, IntervalSeconds: 1, FailureThreshold: 3, HTTPPath: "/", HTTPPort: port, HTTPExpectedStatus: 200})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestHealthcheckTargetResolution_LoopbackPublishedBindingRejected(t *testing.T) {
	rt := &fakeInspectRuntime{info: docker.ContainerInfo{ID: "c1", PublishedPorts: map[string][]docker.HostPortBinding{
		"8080/tcp": {{HostIP: "127.0.0.1", HostPort: "18080"}},
	}}}
	runner := newHealthcheckRunner(rt)
	_, err := runner.Run(context.Background(), "c1", containerconfig.Healthcheck{Enabled: true, Type: containerconfig.HealthcheckTypeTCP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, TCPPort: 8080})
	if err == nil {
		t.Fatal("expected unresolved target error")
	}
	if !errors.Is(err, ErrHealthcheckFailed) {
		t.Fatalf("err=%v", err)
	}
	if !strings.Contains(err.Error(), "loopback/unspecified") {
		t.Fatalf("err=%v", err)
	}
}

func TestHealthcheckTargetResolution_NoTarget(t *testing.T) {
	rt := &fakeInspectRuntime{info: docker.ContainerInfo{ID: "c1"}}
	runner := newHealthcheckRunner(rt)
	_, err := runner.Run(context.Background(), "c1", containerconfig.Healthcheck{Enabled: true, Type: containerconfig.HealthcheckTypeHTTP, TimeoutSeconds: 1, IntervalSeconds: 1, FailureThreshold: 1, HTTPPath: "/health", HTTPPort: 8080, HTTPExpectedStatus: 200})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "could not be resolved") && !errors.Is(err, ErrHealthcheckFailed) {
		t.Fatalf("err=%v", err)
	}
}
