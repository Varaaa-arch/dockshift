package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRunWithContextRejectsInvalidConfigurationWithoutLeakingToken(t *testing.T) {
	const secret = "agent-token-must-not-leak"

	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "missing server URL",
			env: map[string]string{
				"DOCKSHIFT_SERVER_URL":          "",
				"DOCKSHIFT_AGENT_TOKEN":         secret,
				"DOCKSHIFT_AGENT_POLL_INTERVAL": "10ms",
			},
		},
		{
			name: "missing token",
			env: map[string]string{
				"DOCKSHIFT_SERVER_URL":  "http://127.0.0.1:1",
				"DOCKSHIFT_AGENT_TOKEN": "",
			},
		},
		{
			name: "invalid server URL",
			env: map[string]string{
				"DOCKSHIFT_SERVER_URL":  "not-a-url",
				"DOCKSHIFT_AGENT_TOKEN": secret,
			},
		},
		{
			name: "invalid poll interval",
			env: map[string]string{
				"DOCKSHIFT_SERVER_URL":          "http://127.0.0.1:1",
				"DOCKSHIFT_AGENT_TOKEN":         secret,
				"DOCKSHIFT_AGENT_POLL_INTERVAL": "fast",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DOCKSHIFT_SERVER_URL", "")
			t.Setenv("DOCKSHIFT_AGENT_TOKEN", "")
			t.Setenv("DOCKSHIFT_AGENT_POLL_INTERVAL", "")
			t.Setenv("DOCKSHIFT_AGENT_HEARTBEAT_INTERVAL", "")
			t.Setenv("DOCKSHIFT_AGENT_REQUEST_TIMEOUT", "")
			for key, value := range tt.env {
				t.Setenv(key, value)
			}

			err := runWithContext(context.Background())
			if err == nil {
				t.Fatal("expected startup error")
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error leaked agent token: %v", err)
			}
		})
	}
}

func TestRunWithContextReportsUnavailableServerWithoutLeakingToken(t *testing.T) {
	const token = "agent-token-for-unavailable-server"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	serverURL := srv.URL
	srv.Close()

	t.Setenv("DOCKSHIFT_SERVER_URL", serverURL)
	t.Setenv("DOCKSHIFT_AGENT_TOKEN", token)
	t.Setenv("DOCKSHIFT_AGENT_POLL_INTERVAL", "10ms")
	t.Setenv("DOCKSHIFT_AGENT_HEARTBEAT_INTERVAL", "10ms")
	t.Setenv("DOCKSHIFT_AGENT_REQUEST_TIMEOUT", "250ms")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := runWithContext(ctx)
	if err == nil {
		t.Fatal("expected startup error for unavailable server")
	}
	if !strings.Contains(err.Error(), "validate server connectivity") {
		t.Errorf("error = %v, want connectivity validation context", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("error leaked agent token: %v", err)
	}
}

func TestRunWithContextShutsDownGracefully(t *testing.T) {
	const token = "agent-token-for-run-test"

	heartbeatSeen := make(chan struct{}, 1)
	pollSeen := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Agent-Token") != token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		switch r.URL.Path {
		case "/api/v1/agent/heartbeat":
			select {
			case heartbeatSeen <- struct{}{}:
			default:
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"ONLINE"}`)
		case "/api/v1/agent/tasks/poll":
			select {
			case pollSeen <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("DOCKSHIFT_SERVER_URL", srv.URL)
	t.Setenv("DOCKSHIFT_AGENT_TOKEN", token)
	t.Setenv("DOCKSHIFT_AGENT_POLL_INTERVAL", "10ms")
	t.Setenv("DOCKSHIFT_AGENT_HEARTBEAT_INTERVAL", "10ms")
	t.Setenv("DOCKSHIFT_AGENT_REQUEST_TIMEOUT", "1s")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runErr := make(chan error, 1)
	go func() {
		runErr <- runWithContext(ctx)
	}()

	select {
	case <-heartbeatSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("agent executable did not send heartbeat")
	}
	select {
	case <-pollSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("agent executable did not poll tasks")
	}

	cancel()

	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("runWithContext() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("agent executable did not shut down gracefully")
	}
}
