package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dockshift/internal/deployment"
)

type fakeClient struct {
	mu sync.Mutex

	heartbeatCalls int
	pollCalls      int
	renewCalls     int
	stateCalls     int
	logCalls       int

	heartbeatFn func(context.Context) error
	pollFn      func(context.Context) (*TaskClaim, error)
	renewFn     func(context.Context, string, string) (time.Time, error)
	stateFn     func(context.Context, string, StateReportRequest) (*StateReportResult, error)
	logsFn      func(context.Context, string, LogBatchRequest) (*LogIngestResult, error)
}

func (f *fakeClient) Heartbeat(ctx context.Context) error {
	f.mu.Lock()
	f.heartbeatCalls++
	fn := f.heartbeatFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx)
	}
	return nil
}

func (f *fakeClient) PollTask(ctx context.Context) (*TaskClaim, error) {
	f.mu.Lock()
	f.pollCalls++
	fn := f.pollFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx)
	}
	return nil, nil
}

func (f *fakeClient) RenewTask(
	ctx context.Context,
	taskID string,
	leaseToken string,
) (time.Time, error) {
	f.mu.Lock()
	f.renewCalls++
	fn := f.renewFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, taskID, leaseToken)
	}
	return time.Now().UTC().Add(time.Minute), nil
}

func (f *fakeClient) ReportDeploymentState(
	ctx context.Context,
	deploymentID string,
	request StateReportRequest,
) (*StateReportResult, error) {
	f.mu.Lock()
	f.stateCalls++
	fn := f.stateFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, deploymentID, request)
	}
	return &StateReportResult{
		DeploymentID: deploymentID,
		TaskID:       request.TaskID,
		State:        request.State,
		StateVersion: request.ExpectedVersion + 1,
	}, nil
}

func (f *fakeClient) IngestDeploymentLogs(
	ctx context.Context,
	deploymentID string,
	request LogBatchRequest,
) (*LogIngestResult, error) {
	f.mu.Lock()
	f.logCalls++
	fn := f.logsFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, deploymentID, request)
	}
	return &LogIngestResult{
		DeploymentID: deploymentID,
		Accepted:     len(request.Entries),
	}, nil
}

func (f *fakeClient) counts() (heartbeat, poll, renew, state, logs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heartbeatCalls, f.pollCalls, f.renewCalls, f.stateCalls, f.logCalls
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func testLogger(buf *syncBuffer) *log.Logger {
	return log.New(buf, "", 0)
}

func testClaim(taskID string) *TaskClaim {
	return &TaskClaim{
		Task: Task{
			TaskID:         taskID,
			DeploymentID:   "dep-" + taskID,
			ProjectID:      "project-1",
			Kind:           string(deployment.KindDeploy),
			ImageTag:       "v1",
			Attempt:        1,
			LeaseExpiresAt: time.Now().UTC().Add(2 * time.Minute),
		},
		LeaseToken: "lease-token-" + taskID,
	}
}

func waitFor(t *testing.T, timeout time.Duration, description string, condition func() bool) {
	t.Helper()

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for %s", description)
}

func waitForChannel[T any](
	t *testing.T,
	timeout time.Duration,
	description string,
	ch <-chan T,
) T {
	t.Helper()

	select {
	case value := <-ch:
		return value
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", description)
		var zero T
		return zero
	}
}

func TestNewRuntimeValidation(t *testing.T) {
	client := &fakeClient{}

	if _, err := NewRuntime(nil, PlaceholderTaskProcessor{}); !errors.Is(err, ErrRuntimeNotConfigured) {
		t.Errorf("nil client error = %v", err)
	}
	if _, err := NewRuntime(client, nil); !errors.Is(err, ErrRuntimeNotConfigured) {
		t.Errorf("nil processor error = %v", err)
	}

	tests := []struct {
		name    string
		options []RuntimeOption
	}{
		{
			name:    "zero poll interval",
			options: []RuntimeOption{WithPollInterval(0)},
		},
		{
			name:    "negative heartbeat interval",
			options: []RuntimeOption{WithHeartbeatInterval(-time.Second)},
		},
		{
			name:    "zero renewal interval",
			options: []RuntimeOption{WithRenewalInterval(0)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewRuntime(client, PlaceholderTaskProcessor{}, tt.options...); !errors.Is(err, ErrInvalidRuntimeConfig) {
				t.Errorf("NewRuntime() error = %v, want ErrInvalidRuntimeConfig", err)
			}
		})
	}
}

func TestRuntimeHeartbeatPollingAndGracefulShutdown(t *testing.T) {
	var buf syncBuffer
	client := &fakeClient{}
	runtime, err := NewRuntime(
		client,
		TaskProcessorFunc(func(
			ctx context.Context,
			task Task,
			session TaskSession,
		) error {
			return nil
		}),
		WithLogger(testLogger(&buf)),
		WithPollInterval(10*time.Millisecond),
		WithHeartbeatInterval(15*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitFor(t, time.Second, "heartbeats and polls", func() bool {
		hb, poll, _, _, _ := client.counts()
		return hb >= 2 && poll >= 2
	})

	cancel()

	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run() did not stop after context cancellation")
	}
}

func TestRuntimeHeartbeatFailureContinuesAndRecovers(t *testing.T) {
	var buf syncBuffer
	recovered := make(chan struct{})
	var once sync.Once
	var calls int32

	client := &fakeClient{}
	client.heartbeatFn = func(ctx context.Context) error {
		switch atomic.AddInt32(&calls, 1) {
		case 1:
			// Initial connectivity validation succeeds.
			return nil
		case 2:
			return errors.New("temporary heartbeat failure")
		default:
			once.Do(func() { close(recovered) })
			return nil
		}
	}

	runtime, err := NewRuntime(
		client,
		PlaceholderTaskProcessor{},
		WithLogger(testLogger(&buf)),
		WithPollInterval(time.Hour),
		WithHeartbeatInterval(10*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitForChannel(t, time.Second, "heartbeat recovery", recovered)

	cancel()
	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if !bytes.Contains([]byte(buf.String()), []byte("heartbeat failed")) {
		t.Errorf("logger missing heartbeat failure: %q", buf.String())
	}
}

func TestRuntimeInitialConnectivityFailureReturnsErrorAndSkipsPolling(t *testing.T) {
	var buf syncBuffer
	client := &fakeClient{}
	client.heartbeatFn = func(ctx context.Context) error {
		return errors.New("control plane unavailable")
	}

	runtime, err := NewRuntime(
		client,
		PlaceholderTaskProcessor{},
		WithLogger(testLogger(&buf)),
		WithPollInterval(10*time.Millisecond),
		WithHeartbeatInterval(10*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	err = runtime.Run(context.Background())
	if err == nil {
		t.Fatal("Run() error = nil, want connectivity error")
	}
	if !strings.Contains(err.Error(), "validate server connectivity") ||
		!strings.Contains(err.Error(), "control plane unavailable") {
		t.Errorf("Run() error = %v", err)
	}

	_, pollCalls, _, _, _ := client.counts()
	if pollCalls != 0 {
		t.Errorf("poll calls after failed connectivity validation = %d, want 0", pollCalls)
	}
}

func TestRuntimeTaskProcessingIsSequentialAndDoesNotAutoComplete(t *testing.T) {
	var buf syncBuffer
	var pollIndex int32
	var active int32
	var maxActive int32
	var orderMu sync.Mutex
	var order []string

	client := &fakeClient{}
	client.pollFn = func(ctx context.Context) (*TaskClaim, error) {
		switch atomic.AddInt32(&pollIndex, 1) {
		case 1:
			return testClaim("task-1"), nil
		case 2:
			return testClaim("task-2"), nil
		default:
			return nil, nil
		}
	}

	startedFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	processedSecond := make(chan struct{})

	processor := TaskProcessorFunc(func(
		ctx context.Context,
		task Task,
		session TaskSession,
	) error {
		current := atomic.AddInt32(&active, 1)
		for {
			previous := atomic.LoadInt32(&maxActive)
			if current <= previous || atomic.CompareAndSwapInt32(&maxActive, previous, current) {
				break
			}
		}
		orderMu.Lock()
		order = append(order, task.TaskID)
		orderMu.Unlock()

		defer atomic.AddInt32(&active, -1)

		if task.TaskID == "task-1" {
			close(startedFirst)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		}

		close(processedSecond)
		return nil
	})

	runtime, err := NewRuntime(
		client,
		processor,
		WithLogger(testLogger(&buf)),
		WithPollInterval(5*time.Millisecond),
		WithHeartbeatInterval(time.Hour),
		WithRenewalInterval(time.Hour),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitForChannel(t, time.Second, "first task start", startedFirst)

	time.Sleep(50 * time.Millisecond)
	_, pollCalls, _, stateCalls, logCalls := client.counts()
	if pollCalls != 1 {
		t.Errorf("poll calls while first task active = %d, want 1", pollCalls)
	}
	if stateCalls != 0 || logCalls != 0 {
		t.Errorf(
			"runtime unexpectedly called state/log APIs: state=%d logs=%d",
			stateCalls,
			logCalls,
		)
	}
	if got := atomic.LoadInt32(&maxActive); got != 1 {
		t.Errorf("max concurrent processors = %d, want 1", got)
	}

	close(releaseFirst)
	waitForChannel(t, time.Second, "second task processing", processedSecond)

	cancel()
	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if got := atomic.LoadInt32(&maxActive); got != 1 {
		t.Errorf("max concurrent processors = %d, want 1", got)
	}
	orderMu.Lock()
	gotOrder := append([]string(nil), order...)
	orderMu.Unlock()
	if len(gotOrder) != 2 || gotOrder[0] != "task-1" || gotOrder[1] != "task-2" {
		t.Errorf("processing order = %v, want [task-1 task-2]", gotOrder)
	}
}

func TestRuntimeLeaseRenewalSuccessStopsAfterTerminalReport(t *testing.T) {
	var buf syncBuffer
	renewed := make(chan struct{})
	var renewOnce sync.Once
	processorDone := make(chan struct{})

	client := &fakeClient{}
	client.renewFn = func(
		ctx context.Context,
		taskID string,
		leaseToken string,
	) (time.Time, error) {
		if taskID != "task-1" || leaseToken != "lease-token-task-1" {
			return time.Time{}, fmt.Errorf("unexpected renew credentials")
		}
		renewOnce.Do(func() { close(renewed) })
		return time.Now().UTC().Add(2 * time.Minute), nil
	}

	client.pollFn = func(ctx context.Context) (*TaskClaim, error) {
		_, pollCalls, _, _, _ := client.counts()
		if pollCalls == 1 {
			return testClaim("task-1"), nil
		}
		return nil, nil
	}

	processor := TaskProcessorFunc(func(
		ctx context.Context,
		task Task,
		session TaskSession,
	) error {
		select {
		case <-renewed:
		case <-ctx.Done():
			return ctx.Err()
		}

		result, err := session.ReportState(ctx, SessionStateReport{
			State:           string(deployment.StateActive),
			ExpectedVersion: 3,
		})
		if err != nil {
			return err
		}
		if result.State != string(deployment.StateActive) || result.StateVersion != 4 {
			return fmt.Errorf("unexpected state report result: %+v", result)
		}

		// Keep processing after terminal report to ensure renewal stops.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(80 * time.Millisecond):
		}

		close(processorDone)
		return nil
	})

	runtime, err := NewRuntime(
		client,
		processor,
		WithLogger(testLogger(&buf)),
		WithPollInterval(20*time.Millisecond),
		WithHeartbeatInterval(time.Hour),
		WithRenewalInterval(15*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitForChannel(t, time.Second, "processor completion", processorDone)

	_, _, renewCalls, stateCalls, _ := client.counts()
	if renewCalls != 1 {
		t.Errorf("renew calls = %d, want 1", renewCalls)
	}
	if stateCalls != 1 {
		t.Errorf("state calls = %d, want 1", stateCalls)
	}

	time.Sleep(80 * time.Millisecond)
	_, _, renewAfter, _, _ := client.counts()
	if renewAfter != renewCalls {
		t.Errorf(
			"renew calls after terminal report = %d, want %d",
			renewAfter,
			renewCalls,
		)
	}

	cancel()
	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestRuntimeLeaseRenewalRejectedCancelsProcessingAndBlocksStaleReports(t *testing.T) {
	var buf syncBuffer
	sessionResults := make(chan [2]error, 1)

	client := &fakeClient{}
	client.pollFn = func(ctx context.Context) (*TaskClaim, error) {
		_, pollCalls, _, _, _ := client.counts()
		if pollCalls == 1 {
			return testClaim("task-1"), nil
		}
		return nil, nil
	}
	client.renewFn = func(
		ctx context.Context,
		taskID string,
		leaseToken string,
	) (time.Time, error) {
		return time.Time{}, fmt.Errorf("renewal rejected for token %s", leaseToken)
	}

	processor := TaskProcessorFunc(func(
		ctx context.Context,
		task Task,
		session TaskSession,
	) error {
		<-ctx.Done()

		_, stateErr := session.ReportState(context.Background(), SessionStateReport{
			State:           string(deployment.StateActive),
			ExpectedVersion: 3,
		})
		_, logErr := session.IngestLogs(context.Background(), []LogEntry{{
			Sequence: 1,
			Level:    "info",
			Message:  "stale",
		}})
		sessionResults <- [2]error{stateErr, logErr}

		return ctx.Err()
	})

	runtime, err := NewRuntime(
		client,
		processor,
		WithLogger(testLogger(&buf)),
		WithPollInterval(20*time.Millisecond),
		WithHeartbeatInterval(time.Hour),
		WithRenewalInterval(10*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	results := waitForChannel(t, time.Second, "stale session checks", sessionResults)
	if !errors.Is(results[0], ErrLeaseLost) {
		t.Errorf("state report error = %v, want ErrLeaseLost", results[0])
	}
	if !errors.Is(results[1], ErrLeaseLost) {
		t.Errorf("log ingest error = %v, want ErrLeaseLost", results[1])
	}

	waitFor(t, time.Second, "runtime to log lease loss", func() bool {
		return bytes.Contains([]byte(buf.String()), []byte("lease is no longer valid"))
	})

	_, _, renewCalls, stateCalls, logCalls := client.counts()
	if renewCalls != 1 {
		t.Errorf("renew calls after rejection = %d, want 1", renewCalls)
	}
	if stateCalls != 0 || logCalls != 0 {
		t.Errorf(
			"stale session called server: state=%d logs=%d",
			stateCalls,
			logCalls,
		)
	}

	logs := buf.String()
	if !bytes.Contains([]byte(logs), []byte("lease renewal failed")) {
		t.Errorf("logger missing lease renewal failure: %q", logs)
	}
	if bytes.Contains([]byte(logs), []byte("lease-token-task-1")) {
		t.Errorf("logger leaked lease token: %q", logs)
	}

	cancel()
	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestRuntimePollErrorRecovery(t *testing.T) {
	var buf syncBuffer
	var pollIndex int32
	processed := make(chan struct{})

	client := &fakeClient{}
	client.pollFn = func(ctx context.Context) (*TaskClaim, error) {
		switch atomic.AddInt32(&pollIndex, 1) {
		case 1:
			return nil, errors.New("temporary poll failure")
		case 2:
			return testClaim("task-1"), nil
		default:
			return nil, nil
		}
	}

	processor := TaskProcessorFunc(func(
		ctx context.Context,
		task Task,
		session TaskSession,
	) error {
		close(processed)
		return nil
	})

	runtime, err := NewRuntime(
		client,
		processor,
		WithLogger(testLogger(&buf)),
		WithPollInterval(10*time.Millisecond),
		WithHeartbeatInterval(time.Hour),
		WithRenewalInterval(time.Hour),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitForChannel(t, time.Second, "task processed after poll error", processed)

	if !bytes.Contains([]byte(buf.String()), []byte("temporary poll failure")) {
		t.Errorf("logger missing poll failure: %q", buf.String())
	}

	cancel()
	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestRuntimeStopsRenewalAfterProcessorCompletes(t *testing.T) {
	var buf syncBuffer
	renewed := make(chan struct{})
	var renewOnce sync.Once
	processorDone := make(chan struct{})

	client := &fakeClient{}
	client.pollFn = func(ctx context.Context) (*TaskClaim, error) {
		_, pollCalls, _, _, _ := client.counts()
		if pollCalls == 1 {
			return testClaim("task-1"), nil
		}
		return nil, nil
	}
	client.renewFn = func(
		ctx context.Context,
		taskID string,
		leaseToken string,
	) (time.Time, error) {
		renewOnce.Do(func() { close(renewed) })
		return time.Now().UTC().Add(2 * time.Minute), nil
	}

	processor := TaskProcessorFunc(func(
		ctx context.Context,
		task Task,
		session TaskSession,
	) error {
		select {
		case <-renewed:
		case <-ctx.Done():
			return ctx.Err()
		}
		close(processorDone)
		return nil
	})

	runtime, err := NewRuntime(
		client,
		processor,
		WithLogger(testLogger(&buf)),
		WithPollInterval(20*time.Millisecond),
		WithHeartbeatInterval(time.Hour),
		WithRenewalInterval(10*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitForChannel(t, time.Second, "processor completion", processorDone)
	waitFor(t, time.Second, "finished log", func() bool {
		return bytes.Contains([]byte(buf.String()), []byte("processing finished"))
	})

	_, _, renewCalls, _, _ := client.counts()
	if renewCalls != 1 {
		t.Fatalf("renew calls before completion check = %d, want 1", renewCalls)
	}

	time.Sleep(60 * time.Millisecond)

	_, _, renewCallsAfter, _, _ := client.counts()
	if renewCallsAfter != renewCalls {
		t.Errorf(
			"renew calls after processing completed = %d, want %d",
			renewCallsAfter,
			renewCalls,
		)
	}

	cancel()
	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestRuntimeGracefulShutdownDuringInitialValidation(t *testing.T) {
	started := make(chan struct{})
	client := &fakeClient{}
	client.heartbeatFn = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}

	var buf syncBuffer
	runtime, err := NewRuntime(
		client,
		PlaceholderTaskProcessor{},
		WithLogger(testLogger(&buf)),
		WithPollInterval(10*time.Millisecond),
		WithHeartbeatInterval(time.Hour),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitForChannel(t, time.Second, "initial heartbeat start", started)
	cancel()

	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	_, pollCalls, _, _, _ := client.counts()
	if pollCalls != 0 {
		t.Errorf("poll calls = %d, want 0", pollCalls)
	}
}

func TestRuntimeGracefulShutdownCancelsActiveProcessor(t *testing.T) {
	started := make(chan struct{})
	processorResult := make(chan error, 1)

	client := &fakeClient{}
	client.pollFn = func(ctx context.Context) (*TaskClaim, error) {
		_, pollCalls, _, _, _ := client.counts()
		if pollCalls == 1 {
			return testClaim("task-1"), nil
		}
		return nil, nil
	}

	processor := TaskProcessorFunc(func(
		ctx context.Context,
		task Task,
		session TaskSession,
	) error {
		close(started)
		<-ctx.Done()
		processorResult <- ctx.Err()
		return ctx.Err()
	})

	var buf syncBuffer
	runtime, err := NewRuntime(
		client,
		processor,
		WithLogger(testLogger(&buf)),
		WithPollInterval(10*time.Millisecond),
		WithHeartbeatInterval(time.Hour),
		WithRenewalInterval(time.Hour),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitForChannel(t, time.Second, "processor start", started)
	cancel()

	procErr := waitForChannel(t, time.Second, "processor cancellation", processorResult)
	if !errors.Is(procErr, context.Canceled) {
		t.Errorf("processor context error = %v, want context.Canceled", procErr)
	}

	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestRuntimeRejectsConcurrentRuns(t *testing.T) {
	var buf syncBuffer
	client := &fakeClient{}
	polled := make(chan struct{})
	var once sync.Once
	client.pollFn = func(ctx context.Context) (*TaskClaim, error) {
		once.Do(func() { close(polled) })
		return nil, nil
	}

	runtime, err := NewRuntime(
		client,
		PlaceholderTaskProcessor{},
		WithLogger(testLogger(&buf)),
		WithPollInterval(10*time.Millisecond),
		WithHeartbeatInterval(time.Hour),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitForChannel(t, time.Second, "runtime first poll", polled)

	if err := runtime.Run(ctx); !errors.Is(err, ErrRuntimeAlreadyRunning) {
		t.Errorf("second Run() error = %v, want ErrRuntimeAlreadyRunning", err)
	}

	cancel()
	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestRuntimePlaceholderProcessorDoesNotMarkTaskComplete(t *testing.T) {
	var buf syncBuffer
	client := &fakeClient{}
	client.pollFn = func(ctx context.Context) (*TaskClaim, error) {
		_, pollCalls, _, _, _ := client.counts()
		if pollCalls == 1 {
			return testClaim("task-1"), nil
		}
		return nil, nil
	}

	runtime, err := NewRuntime(
		client,
		PlaceholderTaskProcessor{},
		WithLogger(testLogger(&buf)),
		WithPollInterval(10*time.Millisecond),
		WithHeartbeatInterval(time.Hour),
		WithRenewalInterval(time.Hour),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	waitFor(t, time.Second, "placeholder failure log", func() bool {
		return bytes.Contains(
			[]byte(buf.String()),
			[]byte(ErrTaskExecutionUnavailable.Error()),
		)
	})

	_, _, _, stateCalls, logCalls := client.counts()
	if stateCalls != 0 || logCalls != 0 {
		t.Errorf(
			"placeholder unexpectedly reported server state: state=%d logs=%d",
			stateCalls,
			logCalls,
		)
	}

	cancel()
	if err := waitForChannel(t, time.Second, "runtime shutdown", runErr); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}
