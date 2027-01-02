package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"dockshift/internal/deployment"
)

var (
	ErrRuntimeNotConfigured     = errors.New("agent runtime is not configured")
	ErrRuntimeAlreadyRunning    = errors.New("agent runtime is already running")
	ErrInvalidRuntimeConfig     = errors.New("invalid agent runtime configuration")
	ErrLeaseLost                = errors.New("agent task lease is no longer valid")
	ErrTaskExecutionUnavailable = errors.New(
		"task execution is not available until Phase 4.2",
	)
)

// SessionStateReport is a state report emitted by a task processor
// through its TaskSession. Runtime supplies task_id and lease_token.
type SessionStateReport struct {
	State           string
	ExpectedVersion uint64
	ErrorMessage    string
	ContainerID     string
	ContainerName   string
}

// TaskSession is the lease-fenced reporting boundary handed to a task
// processor. Phase 4.2+ processors implement actual execution and use
// this session to report state and logs with the runtime's lease.
type TaskSession interface {
	ReportState(
		ctx context.Context,
		report SessionStateReport,
	) (*StateReportResult, error)
	IngestLogs(
		ctx context.Context,
		entries []LogEntry,
	) (*LogIngestResult, error)
}

// TaskProcessor is the execution boundary for a claimed task. Phase
// 4.1 intentionally does not include Docker execution; Phase 4.2-4.3
// will provide a concrete processor.
type TaskProcessor interface {
	ProcessTask(
		ctx context.Context,
		task Task,
		session TaskSession,
	) error
}

// TaskProcessorFunc adapts a function to TaskProcessor.
type TaskProcessorFunc func(
	ctx context.Context,
	task Task,
	session TaskSession,
) error

func (f TaskProcessorFunc) ProcessTask(
	ctx context.Context,
	task Task,
	session TaskSession,
) error {
	if f == nil {
		return ErrRuntimeNotConfigured
	}

	return f(ctx, task, session)
}

// PlaceholderTaskProcessor is used by cmd/dockshift-agent in Phase 4.1.
// It deliberately does not report active/completed: task execution
// arrives in Phase 4.2-4.3.
type PlaceholderTaskProcessor struct{}

func (PlaceholderTaskProcessor) ProcessTask(
	ctx context.Context,
	task Task,
	session TaskSession,
) error {
	return ErrTaskExecutionUnavailable
}

type runtimeOptions struct {
	logger            *log.Logger
	now               func() time.Time
	pollInterval      time.Duration
	heartbeatInterval time.Duration
	renewalInterval   time.Duration
	renewalSet        bool
}

// RuntimeOption configures a Runtime.
type RuntimeOption func(*runtimeOptions)

// WithLogger overrides the runtime logger. The logger must never be
// given the agent token or lease token.
func WithLogger(logger *log.Logger) RuntimeOption {
	return func(options *runtimeOptions) {
		if logger != nil {
			options.logger = logger
		}
	}
}

// WithClock overrides the clock used for lease renewal scheduling,
// primarily for deterministic tests.
func WithClock(now func() time.Time) RuntimeOption {
	return func(options *runtimeOptions) {
		if now != nil {
			options.now = now
		}
	}
}

// WithPollInterval overrides the task polling interval.
func WithPollInterval(interval time.Duration) RuntimeOption {
	return func(options *runtimeOptions) {
		options.pollInterval = interval
	}
}

// WithHeartbeatInterval overrides the heartbeat interval.
func WithHeartbeatInterval(interval time.Duration) RuntimeOption {
	return func(options *runtimeOptions) {
		options.heartbeatInterval = interval
	}
}

// WithRenewalInterval overrides lease renewal scheduling with a fixed
// interval. By default Runtime renews at half of the remaining lease
// time reported by the server.
func WithRenewalInterval(interval time.Duration) RuntimeOption {
	return func(options *runtimeOptions) {
		options.renewalInterval = interval
		options.renewalSet = true
	}
}

// Runtime owns the agent lifecycle: heartbeat, task polling, lease
// renewal, process fencing, and graceful shutdown.
type Runtime struct {
	client            Client
	processor         TaskProcessor
	logger            *log.Logger
	now               func() time.Time
	pollInterval      time.Duration
	heartbeatInterval time.Duration
	renewalInterval   time.Duration

	runMu   sync.Mutex
	running bool
}

// NewRuntime validates dependencies and constructs a Runtime.
func NewRuntime(
	client Client,
	processor TaskProcessor,
	options ...RuntimeOption,
) (*Runtime, error) {
	if client == nil || processor == nil {
		return nil, ErrRuntimeNotConfigured
	}

	cfg := runtimeOptions{
		logger:            log.New(os.Stderr, "dockshift-agent: ", log.LstdFlags|log.LUTC),
		now:               time.Now,
		pollInterval:      DefaultPollInterval,
		heartbeatInterval: DefaultHeartbeatInterval,
	}

	for _, option := range options {
		if option != nil {
			option(&cfg)
		}
	}

	if cfg.logger == nil {
		return nil, fmt.Errorf("%w: logger is required", ErrInvalidRuntimeConfig)
	}
	if cfg.now == nil {
		return nil, fmt.Errorf("%w: clock is required", ErrInvalidRuntimeConfig)
	}
	if cfg.pollInterval <= 0 {
		return nil, fmt.Errorf(
			"%w: poll interval must be greater than zero",
			ErrInvalidRuntimeConfig,
		)
	}
	if cfg.heartbeatInterval <= 0 {
		return nil, fmt.Errorf(
			"%w: heartbeat interval must be greater than zero",
			ErrInvalidRuntimeConfig,
		)
	}
	if cfg.renewalSet && cfg.renewalInterval <= 0 {
		return nil, fmt.Errorf(
			"%w: renewal interval must be greater than zero",
			ErrInvalidRuntimeConfig,
		)
	}

	return &Runtime{
		client:            client,
		processor:         processor,
		logger:            cfg.logger,
		now:               cfg.now,
		pollInterval:      cfg.pollInterval,
		heartbeatInterval: cfg.heartbeatInterval,
		renewalInterval:   cfg.renewalInterval,
	}, nil
}

// Run runs heartbeat and task polling until ctx is canceled. Graceful
// shutdown cancels in-flight task processing through its context and
// waits for background loops before returning.
func (r *Runtime) Run(ctx context.Context) error {
	if r == nil || r.client == nil || r.processor == nil {
		return ErrRuntimeNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}

	if !r.beginRun() {
		return ErrRuntimeAlreadyRunning
	}
	defer r.endRun()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := r.client.Heartbeat(runCtx); err != nil {
		if runCtx.Err() != nil {
			return nil
		}
		return fmt.Errorf("validate server connectivity: %w", err)
	}

	var heartbeatWG sync.WaitGroup
	heartbeatWG.Add(1)
	go func() {
		defer heartbeatWG.Done()
		r.heartbeatLoop(runCtx)
	}()

	r.pollLoop(runCtx)
	cancel()
	heartbeatWG.Wait()

	return nil
}

func (r *Runtime) beginRun() bool {
	r.runMu.Lock()
	defer r.runMu.Unlock()

	if r.running {
		return false
	}
	r.running = true

	return true
}

func (r *Runtime) endRun() {
	r.runMu.Lock()
	r.running = false
	r.runMu.Unlock()
}

func (r *Runtime) heartbeatLoop(ctx context.Context) {
	timer := time.NewTimer(r.heartbeatInterval)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			r.sendHeartbeat(ctx)
			timer.Reset(r.heartbeatInterval)
		}
	}
}

func (r *Runtime) sendHeartbeat(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	if err := r.client.Heartbeat(ctx); err != nil {
		if ctx.Err() != nil {
			return
		}
		r.logger.Printf("heartbeat failed: %v", err)
	}
}

func (r *Runtime) pollLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}

		claim, err := r.client.PollTask(ctx)
		if ctx.Err() != nil {
			return
		}

		switch {
		case err != nil:
			r.logger.Printf("task poll failed: %v", err)
		case claim != nil:
			r.processTask(ctx, claim)
		}

		if !waitForInterval(ctx, r.pollInterval) {
			return
		}
	}
}

func waitForInterval(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (r *Runtime) processTask(parent context.Context, claim *TaskClaim) {
	if claim == nil {
		return
	}

	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	session := newTaskSession(r.client, claim)

	renewCtx, stopRenew := context.WithCancel(ctx)
	var renewWG sync.WaitGroup
	renewWG.Add(1)
	go func() {
		defer renewWG.Done()
		r.renewLoop(renewCtx, claim, session, cancel)
	}()

	r.logger.Printf(
		"task %s claimed for deployment %s (attempt %d, kind %s)",
		claim.Task.TaskID,
		claim.Task.DeploymentID,
		claim.Task.Attempt,
		claim.Task.Kind,
	)

	err := r.processor.ProcessTask(ctx, claim.Task, session)

	stopRenew()
	session.markFinished()
	renewWG.Wait()

	if err == nil {
		r.logger.Printf("task %s processing finished", claim.Task.TaskID)
		return
	}

	switch {
	case parent.Err() != nil:
		// Shutdown canceled processing; no warning needed.
	case session.isLeaseLost():
		r.logger.Printf(
			"task %s stopped: lease is no longer valid",
			claim.Task.TaskID,
		)
	default:
		r.logger.Printf(
			"task %s processing failed: %s",
			claim.Task.TaskID,
			redactSecret(err.Error(), claim.LeaseToken),
		)
	}
}

func (r *Runtime) renewLoop(
	ctx context.Context,
	claim *TaskClaim,
	session *taskSession,
	cancelProcessing context.CancelFunc,
) {
	expiresAt := claim.Task.LeaseExpiresAt
	first := true
	terminal := session.terminalChannel()

	for {
		delay := r.nextRenewDelay(expiresAt, first)
		first = false

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			stopTimer(timer)
			return
		case <-terminal:
			stopTimer(timer)
			return
		case <-timer.C:
		}

		renewedAt, err, attempted := session.tryRenew(
			ctx,
			func() (time.Time, error) {
				return r.client.RenewTask(
					ctx,
					claim.Task.TaskID,
					claim.LeaseToken,
				)
			},
		)
		if !attempted {
			return
		}

		if err != nil {
			if ctx.Err() != nil || session.wasFinished() {
				return
			}

			cancelProcessing()
			r.logger.Printf(
				"lease renewal failed for task %s: %s",
				claim.Task.TaskID,
				redactSecret(err.Error(), claim.LeaseToken),
			)
			return
		}

		if renewedAt.IsZero() {
			if ctx.Err() != nil || session.wasFinished() {
				return
			}

			cancelProcessing()
			r.logger.Printf(
				"lease renewal for task %s returned no expiry",
				claim.Task.TaskID,
			)
			return
		}

		expiresAt = renewedAt
	}
}

func (r *Runtime) nextRenewDelay(
	expiresAt time.Time,
	first bool,
) time.Duration {
	if r.renewalInterval > 0 {
		return r.renewalInterval
	}

	remaining := expiresAt.Sub(r.now())
	if remaining <= 0 {
		if first {
			// Attempt renewal immediately so the server can decide
			// whether the lease is still valid (handles clock skew).
			return 0
		}

		return time.Second
	}

	delay := remaining / 2
	if delay <= 0 {
		return time.Nanosecond
	}

	return delay
}

func stopTimer(timer *time.Timer) {
	if timer == nil {
		return
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func channelClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func redactSecret(message string, secret string) string {
	if secret == "" {
		return message
	}

	return strings.ReplaceAll(message, secret, "[REDACTED]")
}

type taskSession struct {
	client Client
	claim  *TaskClaim

	terminal     chan struct{}
	terminalOnce sync.Once

	// mu serializes lease operations and terminal/finished transitions.
	// tryRenew intentionally holds it while the renewal request is in
	// flight so a terminal report cannot race with a new renewal call.
	mu        sync.Mutex
	leaseLost bool
	finished  bool
}

func newTaskSession(client Client, claim *TaskClaim) *taskSession {
	return &taskSession{
		client:   client,
		claim:    claim,
		terminal: make(chan struct{}),
	}
}

func (s *taskSession) ReportState(
	ctx context.Context,
	report SessionStateReport,
) (*StateReportResult, error) {
	if s == nil || s.client == nil || s.claim == nil {
		return nil, ErrRuntimeNotConfigured
	}
	if !s.isActive() {
		return nil, ErrLeaseLost
	}
	if ctx == nil {
		ctx = context.Background()
	}

	result, err := s.client.ReportDeploymentState(
		ctx,
		s.claim.Task.DeploymentID,
		StateReportRequest{
			TaskID:          s.claim.Task.TaskID,
			LeaseToken:      s.claim.LeaseToken,
			State:           report.State,
			ExpectedVersion: report.ExpectedVersion,
			ErrorMessage:    report.ErrorMessage,
			ContainerID:     report.ContainerID,
			ContainerName:   report.ContainerName,
		},
	)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf(
			"%w: state report returned no result",
			ErrUnexpectedResponse,
		)
	}

	if result.State == string(deployment.StateActive) ||
		result.State == string(deployment.StateHealthy) ||
		result.State == string(deployment.StateFailed) {
		s.markTerminal()
	}

	return result, nil
}

func (s *taskSession) IngestLogs(
	ctx context.Context,
	entries []LogEntry,
) (*LogIngestResult, error) {
	if s == nil || s.client == nil || s.claim == nil {
		return nil, ErrRuntimeNotConfigured
	}
	if !s.isActive() {
		return nil, ErrLeaseLost
	}
	if ctx == nil {
		ctx = context.Background()
	}

	result, err := s.client.IngestDeploymentLogs(
		ctx,
		s.claim.Task.DeploymentID,
		LogBatchRequest{
			TaskID:     s.claim.Task.TaskID,
			LeaseToken: s.claim.LeaseToken,
			Entries:    entries,
		},
	)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf(
			"%w: log ingest returned no result",
			ErrUnexpectedResponse,
		)
	}

	return result, nil
}

func (s *taskSession) terminalChannel() <-chan struct{} {
	if s == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}

	return s.terminal
}

func (s *taskSession) isActive() bool {
	if s == nil {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return !s.leaseLost &&
		!s.finished &&
		!channelClosed(s.terminal)
}

func (s *taskSession) tryRenew(
	ctx context.Context,
	renew func() (time.Time, error),
) (time.Time, error, bool) {
	if s == nil || renew == nil {
		return time.Time{}, ErrRuntimeNotConfigured, false
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.leaseLost ||
		s.finished ||
		channelClosed(s.terminal) ||
		ctx.Err() != nil {
		return time.Time{}, nil, false
	}

	renewedAt, err := renew()
	if err != nil || renewedAt.IsZero() {
		// Fence the session before releasing the lock so the processor
		// cannot continue using a lease the server has rejected.
		s.leaseLost = true
	}

	return renewedAt, err, true
}

func (s *taskSession) markTerminal() {
	if s == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.finished = true
	s.terminalOnce.Do(func() {
		close(s.terminal)
	})
}

func (s *taskSession) markFinished() {
	if s == nil {
		return
	}

	s.mu.Lock()
	s.finished = true
	s.mu.Unlock()
}

func (s *taskSession) wasFinished() bool {
	if s == nil {
		return true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.finished || channelClosed(s.terminal)
}

func (s *taskSession) isLeaseLost() bool {
	if s == nil {
		return true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.leaseLost
}
