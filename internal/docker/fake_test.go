package docker

import (
	"context"
	"errors"
	"io"
	"iter"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/client"
)

type fakeEngine struct {
	mu     sync.Mutex
	calls  []string
	closed int

	closeFn   func() error
	pingFn    func(context.Context, client.PingOptions) (client.PingResult, error)
	pullFn    func(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error)
	createFn  func(context.Context, client.ContainerCreateOptions) (client.ContainerCreateResult, error)
	startFn   func(context.Context, string, client.ContainerStartOptions) (client.ContainerStartResult, error)
	inspectFn func(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	stopFn    func(context.Context, string, client.ContainerStopOptions) (client.ContainerStopResult, error)
	removeFn  func(context.Context, string, client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	logsFn    func(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error)

	lastPullRef       string
	lastPullOptions   client.ImagePullOptions
	lastCreate        client.ContainerCreateOptions
	lastStartID       string
	lastInspectRef    string
	lastStopID        string
	lastStopOptions   client.ContainerStopOptions
	lastRemoveID      string
	lastRemoveOptions client.ContainerRemoveOptions
	lastLogsID        string
	lastLogsOptions   client.ContainerLogsOptions
	lastPingOptions   client.PingOptions
}

func (f *fakeEngine) record(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *fakeEngine) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakeEngine) ResetCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

func (f *fakeEngine) Count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if call == name {
			n++
		}
	}
	return n
}

func (f *fakeEngine) Close() error {
	f.record("Close")
	f.mu.Lock()
	f.closed++
	fn := f.closeFn
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return nil
}

func (f *fakeEngine) ClosedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *fakeEngine) Ping(ctx context.Context, opts client.PingOptions) (client.PingResult, error) {
	f.record("Ping")
	f.mu.Lock()
	f.lastPingOptions = opts
	fn := f.pingFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, opts)
	}
	return client.PingResult{APIVersion: "1.57"}, nil
}

func (f *fakeEngine) ImagePull(
	ctx context.Context,
	ref string,
	opts client.ImagePullOptions,
) (client.ImagePullResponse, error) {
	f.record("ImagePull")
	f.mu.Lock()
	f.lastPullRef = ref
	f.lastPullOptions = opts
	fn := f.pullFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, ref, opts)
	}
	return nil, errors.New("unexpected ImagePull call")
}

func (f *fakeEngine) ContainerCreate(
	ctx context.Context,
	opts client.ContainerCreateOptions,
) (client.ContainerCreateResult, error) {
	f.record("ContainerCreate")
	f.mu.Lock()
	f.lastCreate = opts
	fn := f.createFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, opts)
	}
	return client.ContainerCreateResult{}, errors.New("unexpected ContainerCreate call")
}

func (f *fakeEngine) ContainerStart(
	ctx context.Context,
	id string,
	opts client.ContainerStartOptions,
) (client.ContainerStartResult, error) {
	f.record("ContainerStart")
	f.mu.Lock()
	f.lastStartID = id
	fn := f.startFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, opts)
	}
	return client.ContainerStartResult{}, errors.New("unexpected ContainerStart call")
}

func (f *fakeEngine) ContainerInspect(
	ctx context.Context,
	id string,
	opts client.ContainerInspectOptions,
) (client.ContainerInspectResult, error) {
	f.record("ContainerInspect")
	f.mu.Lock()
	f.lastInspectRef = id
	fn := f.inspectFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, opts)
	}
	return client.ContainerInspectResult{}, errors.New("unexpected ContainerInspect call")
}

func (f *fakeEngine) ContainerStop(
	ctx context.Context,
	id string,
	opts client.ContainerStopOptions,
) (client.ContainerStopResult, error) {
	f.record("ContainerStop")
	f.mu.Lock()
	f.lastStopID = id
	f.lastStopOptions = opts
	fn := f.stopFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, opts)
	}
	return client.ContainerStopResult{}, errors.New("unexpected ContainerStop call")
}

func (f *fakeEngine) ContainerRemove(
	ctx context.Context,
	id string,
	opts client.ContainerRemoveOptions,
) (client.ContainerRemoveResult, error) {
	f.record("ContainerRemove")
	f.mu.Lock()
	f.lastRemoveID = id
	f.lastRemoveOptions = opts
	fn := f.removeFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, opts)
	}
	return client.ContainerRemoveResult{}, errors.New("unexpected ContainerRemove call")
}

func (f *fakeEngine) ContainerLogs(
	ctx context.Context,
	id string,
	opts client.ContainerLogsOptions,
) (client.ContainerLogsResult, error) {
	f.record("ContainerLogs")
	f.mu.Lock()
	f.lastLogsID = id
	f.lastLogsOptions = opts
	fn := f.logsFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, opts)
	}
	return nil, errors.New("unexpected ContainerLogs call")
}

type fakePullResponse struct {
	waitFn  func(context.Context) error
	closeFn func() error

	waitCalls  atomic.Int32
	closeCalls atomic.Int32
}

func (r *fakePullResponse) Read([]byte) (int, error) {
	return 0, io.EOF
}

func (r *fakePullResponse) Close() error {
	r.closeCalls.Add(1)
	if r.closeFn != nil {
		return r.closeFn()
	}
	return nil
}

func (r *fakePullResponse) JSONMessages(context.Context) iter.Seq2[jsonstream.Message, error] {
	return func(func(jsonstream.Message, error) bool) {}
}

func (r *fakePullResponse) Wait(ctx context.Context) error {
	r.waitCalls.Add(1)
	if r.waitFn != nil {
		return r.waitFn(ctx)
	}
	return nil
}

func newTestAdapter(t *testing.T, engine *fakeEngine, cfg Config) *Adapter {
	t.Helper()
	if cfg.Host == "" {
		cfg.Host = "http://127.0.0.1:2375"
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = time.Second
	}
	if cfg.PullTimeout == 0 {
		cfg.PullTimeout = time.Second
	}
	adapter, err := NewWithEngine(context.Background(), cfg, engine)
	if err != nil {
		t.Fatalf("NewWithEngine() error = %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	return adapter
}

func ownedInspectResult(identity ContainerIdentity, id string) client.ContainerInspectResult {
	return client.ContainerInspectResult{
		Container: ownedInspect(identity, id, nil, false),
	}
}

func ownedInspectForRequest(
	t *testing.T,
	identity ContainerIdentity,
	id string,
	request CreateContainerRequest,
) container.InspectResponse {
	t.Helper()

	prepared, err := prepareCreateContainer(request)
	if err != nil {
		t.Fatalf("prepareCreateContainer() error = %v", err)
	}
	inspect := ownedInspect(identity, id, nil, false)
	inspect.Image = prepared.config.Image
	inspect.Config = prepared.config
	inspect.HostConfig = prepared.hostConfig
	return inspect
}

func ownedInspect(
	identity ContainerIdentity,
	id string,
	extraLabels map[string]string,
	tty bool,
) container.InspectResponse {
	labels := ownershipLabels(identity)
	for key, value := range extraLabels {
		labels[key] = value
	}
	name := "/" + deterministicContainerName(identity)
	return container.InspectResponse{
		ID:    id,
		Name:  name,
		Image: "nginx:1.25",
		State: &container.State{
			Status:     container.StateRunning,
			Running:    true,
			Paused:     false,
			Restarting: false,
			ExitCode:   0,
			Health:     &container.Health{Status: container.Healthy},
		},
		RestartCount: 1,
		Config: &container.Config{
			Image:  "nginx:1.25",
			Labels: labels,
			Env:    []string{"SECRET_TOKEN=do-not-log"},
			Tty:    tty,
		},
	}
}
