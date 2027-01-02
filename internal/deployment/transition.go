package deployment

type transitionRule struct {
	allowedSources map[Source]struct{}
}

var (
	agentOrServerSources = map[Source]struct{}{
		SourceAgent:  {},
		SourceServer: {},
	}
	serverOnlySources = map[Source]struct{}{
		SourceServer: {},
	}
)

// transitionTable defines every valid state-changing edge in the
// deployment state machine. Same-state retries are handled separately
// as idempotent no-ops by Apply.
var transitionTable = map[State]map[State]transitionRule{
	StateQueued: {
		StatePulling: {allowedSources: agentOrServerSources},
		StateFailed:  {allowedSources: agentOrServerSources},
	},
	StatePulling: {
		StateStarting: {allowedSources: agentOrServerSources},
		StateFailed:   {allowedSources: agentOrServerSources},
	},
	StateStarting: {
		StateHealthcheck: {allowedSources: agentOrServerSources},
		StateFailed:      {allowedSources: agentOrServerSources},
	},
	StateHealthcheck: {
		StateHealthy: {allowedSources: agentOrServerSources},
		StateActive:  {allowedSources: agentOrServerSources},
		StateFailed:  {allowedSources: agentOrServerSources},
	},
	StateHealthy: {
		StateActive: {allowedSources: agentOrServerSources},
		StateFailed: {allowedSources: agentOrServerSources},
	},
	StateActive: {
		StateRolledBack: {allowedSources: serverOnlySources},
	},
}

// Snapshot is the state and optimistic-lock version of a deployment.
// Persistence layers can use Version in a conditional update such as
// WHERE state = ? AND state_version = ?.
type Snapshot struct {
	State   State
	Version uint64
}

// TransitionResult is the outcome of applying a requested transition.
// Changed is false for an idempotent same-state retry; in that case
// Version is not incremented.
type TransitionResult struct {
	From    State
	State   State
	Version uint64
	Changed bool
}

// CanTransitionTo reports whether to is a valid next state for s in
// the transition table. It intentionally does not treat a same-state
// retry as a transition. Source restrictions are enforced by
// ValidateTransition and Apply.
func (s State) CanTransitionTo(to State) bool {
	if !s.IsValid() || !to.IsValid() || s == to {
		return false
	}

	_, ok := transitionTable[s][to]

	return ok
}

// CanTransition reports whether a state-changing transition is valid
// for the given source. Same-state retries return false because they
// do not change state; use ValidateTransition or Apply to accept them
// as idempotent no-ops.
func CanTransition(from, to State, source Source) bool {
	if from == to {
		return false
	}

	return ValidateTransition(from, to, source) == nil
}

// ValidateTransition validates a requested transition. Same-state
// requests are accepted as idempotent retries when both states and the
// source are valid. It does not mutate any deployment state.
func ValidateTransition(
	from State,
	to State,
	source Source,
) error {
	if !from.IsValid() {
		return &TransitionError{
			From:   from,
			To:     to,
			Source: source,
			Err:    &UnknownStateError{State: from},
		}
	}

	if !to.IsValid() {
		return &TransitionError{
			From:   from,
			To:     to,
			Source: source,
			Err:    &UnknownStateError{State: to},
		}
	}

	if !source.IsValid() {
		return &TransitionError{
			From:   from,
			To:     to,
			Source: source,
			Err:    ErrInvalidSource,
		}
	}

	if from == to {
		return nil
	}

	if from.IsTerminal() {
		return &TransitionError{
			From:   from,
			To:     to,
			Source: source,
			Err:    ErrTerminalState,
		}
	}

	rule, ok := transitionTable[from][to]
	if !ok {
		return &TransitionError{
			From:   from,
			To:     to,
			Source: source,
			Err:    ErrInvalidTransition,
		}
	}

	if _, allowed := rule.allowedSources[source]; !allowed {
		return &TransitionError{
			From:   from,
			To:     to,
			Source: source,
			Err:    ErrServerControlledTransition,
		}
	}

	return nil
}

// Apply validates and applies a transition against a versioned
// snapshot. expectedVersion must match the snapshot version to
// preserve optimistic concurrency semantics. A same-state retry is an
// idempotent no-op that preserves the version.
func (s Snapshot) Apply(
	next State,
	source Source,
	expectedVersion uint64,
) (TransitionResult, error) {
	if err := ValidateTransition(s.State, next, source); err != nil {
		return TransitionResult{}, err
	}

	if s.Version != expectedVersion {
		return TransitionResult{}, &VersionConflictError{
			Expected: expectedVersion,
			Actual:   s.Version,
		}
	}

	if s.State == next {
		return TransitionResult{
			From:    s.State,
			State:   s.State,
			Version: s.Version,
			Changed: false,
		}, nil
	}

	return TransitionResult{
		From:    s.State,
		State:   next,
		Version: s.Version + 1,
		Changed: true,
	}, nil
}
