package deployment

import (
	"errors"
	"fmt"
)

// State represents the lifecycle state of a deployment.
type State string

const (
	StateQueued      State = "queued"
	StatePulling     State = "pulling"
	StateStarting    State = "starting"
	StateHealthcheck State = "healthcheck"
	StateHealthy     State = "healthy"
	StateActive      State = "active"
	StateFailed      State = "failed"
	StateRolledBack  State = "rolled_back"
)

var (
	ErrUnknownState      = errors.New("unknown deployment state")
	ErrInvalidTransition = errors.New(
		"invalid deployment transition",
	)
	ErrTerminalState = errors.New(
		"deployment is in a terminal state",
	)
	ErrServerControlledTransition = errors.New(
		"deployment transition is server-controlled",
	)
	ErrInvalidSource = errors.New(
		"invalid deployment transition source",
	)
	ErrVersionConflict = errors.New(
		"deployment state version conflict",
	)
)

// Source identifies which part of the system requests a transition.
// It is independent from HTTP or agent transport details.
type Source string

const (
	SourceAgent  Source = "agent"
	SourceServer Source = "server"
)

// IsValid reports whether the source is a known transition source.
func (s Source) IsValid() bool {
	return s == SourceAgent || s == SourceServer
}

// UnknownStateError is returned when a state is not part of the
// deployment state machine.
type UnknownStateError struct {
	State State
}

func (e *UnknownStateError) Error() string {
	return fmt.Sprintf("unknown deployment state %q", e.State)
}

func (e *UnknownStateError) Unwrap() error {
	return ErrUnknownState
}

// TransitionError describes a rejected deployment transition.
type TransitionError struct {
	From   State
	To     State
	Source Source
	Err    error
}

func (e *TransitionError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf(
			"deployment transition %q -> %q is invalid",
			e.From,
			e.To,
		)
	}

	return fmt.Sprintf(
		"deployment transition %q -> %q: %v",
		e.From,
		e.To,
		e.Err,
	)
}

func (e *TransitionError) Unwrap() error {
	return e.Err
}

// VersionConflictError is returned when an optimistic concurrency
// check against a deployment state version fails.
type VersionConflictError struct {
	Expected uint64
	Actual   uint64
}

func (e *VersionConflictError) Error() string {
	return fmt.Sprintf(
		"deployment state version conflict: expected %d, actual %d",
		e.Expected,
		e.Actual,
	)
}

func (e *VersionConflictError) Unwrap() error {
	return ErrVersionConflict
}

// IsValid reports whether the state is part of the deployment state
// machine.
func (s State) IsValid() bool {
	switch s {
	case StateQueued,
		StatePulling,
		StateStarting,
		StateHealthcheck,
		StateHealthy,
		StateActive,
		StateFailed,
		StateRolledBack:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether no further transition is possible from
// this state.
func (s State) IsTerminal() bool {
	return s == StateFailed || s == StateRolledBack
}

// IsInProgress reports whether the deployment has been accepted but
// has not reached a final outcome.
func (s State) IsInProgress() bool {
	switch s {
	case StateQueued,
		StatePulling,
		StateStarting,
		StateHealthcheck,
		StateHealthy:
		return true
	default:
		return false
	}
}

// ParseState parses and validates a persisted or reported state.
func ParseState(raw string) (State, error) {
	state := State(raw)

	if !state.IsValid() {
		return "", &UnknownStateError{State: state}
	}

	return state, nil
}
