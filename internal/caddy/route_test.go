package caddy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type fakeCaddy struct {
	srv        *httptest.Server
	routes     []map[string]any
	getCount   atomic.Int32
	patchCount atomic.Int32
	postCount  atomic.Int32
	failPatch  bool
	failPost   bool
}

func newFakeCaddy(t *testing.T) *fakeCaddy {
	t.Helper()
	f := &fakeCaddy{}
	mux := http.NewServeMux()
	mux.HandleFunc("/id/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/id/")
		switch r.Method {
		case http.MethodGet:
			f.getCount.Add(1)
			for _, route := range f.routes {
				if route["@id"] == id {
					_ = json.NewEncoder(w).Encode(route)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		case http.MethodPatch:
			f.patchCount.Add(1)
			if f.failPatch {
				w.WriteHeader(500)
				_, _ = w.Write([]byte("boom"))
				return
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(400)
				return
			}
			for i, route := range f.routes {
				if route["@id"] == id {
					f.routes[i] = body
					w.WriteHeader(200)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(405)
		}
	})
	mux.HandleFunc("/config/apps/http/servers/", func(w http.ResponseWriter, r *http.Request) {
		// expect .../servers/<name>/routes
		if !strings.HasSuffix(r.URL.Path, "/routes") {
			w.WriteHeader(404)
			return
		}
		switch r.Method {
		case http.MethodGet:
			f.getCount.Add(1)
			_ = json.NewEncoder(w).Encode(f.routes)
		case http.MethodPost:
			f.postCount.Add(1)
			if f.failPost {
				w.WriteHeader(500)
				_, _ = w.Write([]byte("boom"))
				return
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(400)
				return
			}
			f.routes = append(f.routes, body)
			w.WriteHeader(200)
		default:
			w.WriteHeader(405)
		}
	})
	mux.HandleFunc("/config/", func(w http.ResponseWriter, r *http.Request) {
		// generic config read
		_ = json.NewEncoder(w).Encode(map[string]any{"apps": map[string]any{}})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func TestEnsureRouteCreatesAndPreservesOtherRoutes(t *testing.T) {
	f := newFakeCaddy(t)
	f.routes = []map[string]any{{"@id": "other", "match": []any{map[string]any{"host": []any{"other.example.com"}}}, "handle": []any{map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": "127.0.0.1:9000"}}}}}}
	client, err := NewClient(Config{AdminURL: f.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	rm, err := NewRouteManager(client)
	if err != nil {
		t.Fatal(err)
	}

	err = rm.EnsureRoute(context.Background(), DesiredRoute{ID: "dockshift-app", ServerName: "srv0", Host: "app.example.com", UpstreamDial: "10.0.0.2:8080"})
	if err != nil {
		t.Fatalf("EnsureRoute: %v", err)
	}
	if len(f.routes) != 2 {
		t.Fatalf("routes=%d want 2", len(f.routes))
	}
	if f.routes[0]["@id"] != "other" {
		t.Fatalf("other route mutated: %+v", f.routes[0])
	}
}

func TestEnsureRouteUpdatesExistingRouteIdempotent(t *testing.T) {
	f := newFakeCaddy(t)
	f.routes = []map[string]any{{"@id": "dockshift-app", "match": []any{map[string]any{"host": []any{"app.example.com"}}}, "handle": []any{map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": "10.0.0.2:8080"}}}}}}
	client, _ := NewClient(Config{AdminURL: f.srv.URL})
	rm, _ := NewRouteManager(client)
	desired := DesiredRoute{ID: "dockshift-app", ServerName: "srv0", Host: "app.example.com", UpstreamDial: "10.0.0.3:8080"}
	if err := rm.EnsureRoute(context.Background(), desired); err != nil {
		t.Fatal(err)
	}
	if f.patchCount.Load() == 0 {
		t.Fatal("expected patch")
	}
	// idempotent
	before := f.patchCount.Load()
	if err := rm.EnsureRoute(context.Background(), desired); err != nil {
		t.Fatal(err)
	}
	if f.patchCount.Load() != before {
		t.Fatalf("expected no extra patch, got %d", f.patchCount.Load())
	}
}

func TestEnsureRouteValidationFailure(t *testing.T) {
	f := newFakeCaddy(t)
	client, _ := NewClient(Config{AdminURL: f.srv.URL})
	rm, _ := NewRouteManager(client)
	err := rm.EnsureRoute(context.Background(), DesiredRoute{ID: "x", ServerName: "srv0", Host: "app.example.com", UpstreamDial: "bad"})
	if err == nil {
		t.Fatal("expected error")
	}
	if f.postCount.Load() != 0 || f.patchCount.Load() != 0 {
		t.Fatal("should not call API on invalid input")
	}
}

func TestEnsureRouteApplyFailureDoesNotMutateExisting(t *testing.T) {
	f := newFakeCaddy(t)
	f.routes = []map[string]any{{"@id": "dockshift-app", "match": []any{map[string]any{"host": []any{"app.example.com"}}}, "handle": []any{map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": "10.0.0.2:8080"}}}}}}
	f.failPatch = true
	client, _ := NewClient(Config{AdminURL: f.srv.URL})
	rm, _ := NewRouteManager(client)
	err := rm.EnsureRoute(context.Background(), DesiredRoute{ID: "dockshift-app", ServerName: "srv0", Host: "app.example.com", UpstreamDial: "10.0.0.3:8080"})
	if err == nil {
		t.Fatal("expected error")
	}
	// old route remains (fake didn't mutate on failure)
	dials := extractDials(f.routes[0])
	if len(dials) != 1 || dials[0] != "10.0.0.2:8080" {
		t.Fatalf("route mutated: %+v", f.routes[0])
	}
}

func TestClientErrors(t *testing.T) {
	_, err := NewClient(Config{})
	if err == nil {
		t.Fatal("expected error")
	}

	// connection refused
	client, _ := NewClient(Config{AdminURL: "http://127.0.0.1:1"})
	_, err = client.GetConfig(context.Background(), "/config/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestClientReadConfigAndTimeout(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/config/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apps":{}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client, err := NewClient(Config{AdminURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.GetConfig(context.Background(), "/config/")
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == "" {
		t.Fatal("empty")
	}

	// timeout/cancel
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	slowClient, _ := NewClient(Config{AdminURL: slow.URL})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = slowClient.GetConfig(ctx, "/config/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCheckRouteConsistency(t *testing.T) {
	f := newFakeCaddy(t)
	client, _ := NewClient(Config{AdminURL: f.srv.URL})
	rm, _ := NewRouteManager(client)
	desired := DesiredRoute{ID: "dockshift-app", ServerName: "srv0", Host: "app.example.com", UpstreamDial: "10.0.0.2:8080"}
	st, err := rm.CheckRoute(context.Background(), desired)
	if err != nil {
		t.Fatal(err)
	}
	if st.Exists {
		t.Fatalf("expected missing route")
	}

	f.routes = []map[string]any{{"@id": "dockshift-app", "match": []any{map[string]any{"host": []any{"app.example.com"}}}, "handle": []any{map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": "10.0.0.9:8080"}}}}}}
	st, err = rm.CheckRoute(context.Background(), desired)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Exists || st.Matches {
		t.Fatalf("status=%+v", st)
	}
	if len(st.ActualUpstreams) != 1 || st.ActualUpstreams[0] != "10.0.0.9:8080" {
		t.Fatalf("status=%+v", st)
	}
}
