package deployment

import (
	"errors"
	"testing"
)

var testStates = []State{
	StateQueued,
	StatePulling,
	StateStarting,
	StateHealthcheck,
	StateHealthy,
	StateActive,
	StateFailed,
	StateRolledBack,
}

var testSources = []Source{
	SourceAgent,
	SourceServer,
}

var validTransitions = map[[2]State]bool{
	{StateQueued, StatePulling}:       true,
	{StateQueued, StateFailed}:        true,
	{StatePulling, StateStarting}:     true,
	{StatePulling, StateFailed}:       true,
	{StateStarting, StateHealthcheck}: true,
	{StateStarting, StateFailed}:      true,
	{StateHealthcheck, StateHealthy}:  true,
	{StateHealthcheck, StateActive}:   true,
	{StateHealthcheck, StateFailed}:   true,
	{StateHealthy, StateActive}:       true,
	{StateHealthy, StateFailed}:       true,
	{StateActive, StateRolledBack}:    true,
}

func TestStateConstants(t *testing.T) {
	expected := map[State]string{
		StateQueued:      "queued",
		StatePulling:     "pulling",
		StateStarting:    "starting",
		StateHealthcheck: "healthcheck",
		StateHealthy:     "healthy",
		StateActive:      "active",
		StateFailed:      "failed",
		StateRolledBack:  "rolled_back",
	}

	for state, want := range expected {
		if string(state) != want {
			t.Errorf(
				"state %v has value %q, want %q",
				state,
				state,
				want,
			)
		}
	}
}

func TestStateIsValid(t *testing.T) {
	for _, state := range testStates {
		if !state.IsValid() {
			t.Errorf("state %q must be valid", state)
		}
	}

	invalid := []State{
		"",
		"pending",
		"success",
		"ACTIVE",
		" rolled_back",
		"unknown",
	}

	for _, state := range invalid {
		if state.IsValid() {
			t.Errorf("state %q must be invalid", state)
		}
	}
}

func TestParseState(t *testing.T) {
	for _, state := range testStates {
		got, err := ParseState(string(state))
		if err != nil {
			t.Fatalf("parse state %q: %v", state, err)
		}

		if got != state {
			t.Errorf("parse state %q = %q", state, got)
		}
	}

	for _, raw := range []string{"", "pending", "success", "ACTIVE"} {
		_, err := ParseState(raw)
		if !errors.Is(err, ErrUnknownState) {
			t.Fatalf(
				"parse state %q: expected ErrUnknownState, got %v",
				raw,
				err,
			)
		}

		var stateErr *UnknownStateError

		if !errors.As(err, &stateErr) {
			t.Fatalf(
				"parse state %q: expected UnknownStateError, got %T",
				raw,
				err,
			)
		}

		if string(stateErr.State) != raw {
			t.Errorf(
				"unknown state = %q, want %q",
				stateErr.State,
				raw,
			)
		}
	}
}

func TestTerminalStates(t *testing.T) {
	for _, state := range testStates {
		want := state == StateFailed || state == StateRolledBack

		if got := state.IsTerminal(); got != want {
			t.Errorf(
				"state %q IsTerminal = %v, want %v",
				state,
				got,
				want,
			)
		}
	}
}

func TestInProgressStates(t *testing.T) {
	for _, state := range testStates {
		want := state == StateQueued ||
			state == StatePulling ||
			state == StateStarting ||
			state == StateHealthcheck ||
			state == StateHealthy

		if got := state.IsInProgress(); got != want {
			t.Errorf(
				"state %q IsInProgress = %v, want %v",
				state,
				got,
				want,
			)
		}
	}
}

func TestCanTransitionToMatrix(t *testing.T) {
	for _, from := range testStates {
		for _, to := range testStates {
			want := validTransitions[[2]State{from, to}]

			if got := from.CanTransitionTo(to); got != want {
				t.Errorf(
					"CanTransitionTo(%q, %q) = %v, want %v",
					from,
					to,
					got,
					want,
				)
			}
		}
	}

	if StateQueued.CanTransitionTo(State("bogus")) {
		t.Error("unknown target state must not be reachable")
	}
}

func TestValidateValidTransitions(t *testing.T) {
	for edge := range validTransitions {
		from, to := edge[0], edge[1]

		for _, source := range testSources {
			if to == StateRolledBack && source != SourceServer {
				continue
			}

			if err := ValidateTransition(
				from,
				to,
				source,
			); err != nil {
				t.Errorf(
					"transition %q -> %q from %q: %v",
					from,
					to,
					source,
					err,
				)
			}

			if !CanTransition(from, to, source) {
				t.Errorf(
					"CanTransition(%q, %q, %q) = false",
					from,
					to,
					source,
				)
			}
		}
	}
}

func TestValidateInvalidTransitions(t *testing.T) {
	for _, from := range testStates {
		for _, to := range testStates {
			if from == to {
				continue
			}

			if validTransitions[[2]State{from, to}] {
				continue
			}

			for _, source := range testSources {
				err := ValidateTransition(from, to, source)

				want := ErrInvalidTransition

				if from.IsTerminal() {
					want = ErrTerminalState
				}

				if !errors.Is(err, want) {
					t.Errorf(
						"transition %q -> %q from %q: expected %v, got %v",
						from,
						to,
						source,
						want,
						err,
					)
				}

				var transitionErr *TransitionError

				if !errors.As(err, &transitionErr) {
					t.Errorf(
						"transition %q -> %q: expected TransitionError, got %T",
						from,
						to,
						err,
					)
				}
			}
		}
	}
}

func TestSameStateTransitionsAreIdempotent(t *testing.T) {
	for _, state := range testStates {
		for _, source := range testSources {
			if err := ValidateTransition(
				state,
				state,
				source,
			); err != nil {
				t.Errorf(
					"same-state transition %q from %q: %v",
					state,
					source,
					err,
				)
			}

			if CanTransition(state, state, source) {
				t.Errorf(
					"same-state transition %q must not be a state change",
					state,
				)
			}

			if state.CanTransitionTo(state) {
				t.Errorf(
					"CanTransitionTo(%q, %q) must be false",
					state,
					state,
				)
			}

			snapshot := Snapshot{
				State:   state,
				Version: 7,
			}

			result, err := snapshot.Apply(
				state,
				source,
				7,
			)
			if err != nil {
				t.Errorf(
					"apply same-state %q from %q: %v",
					state,
					source,
					err,
				)
			}

			if result.Changed {
				t.Errorf(
					"same-state %q must not report a change",
					state,
				)
			}

			if result.Version != 7 {
				t.Errorf(
					"same-state %q changed version to %d",
					state,
					result.Version,
				)
			}

			if result.From != state || result.State != state {
				t.Errorf(
					"same-state %q result = %q -> %q",
					state,
					result.From,
					result.State,
				)
			}
		}
	}
}

func TestTerminalStateTransitionsRejected(t *testing.T) {
	terminals := []State{StateFailed, StateRolledBack}

	for _, from := range terminals {
		for _, to := range testStates {
			if from == to {
				continue
			}

			for _, source := range testSources {
				err := ValidateTransition(from, to, source)

				if !errors.Is(err, ErrTerminalState) {
					t.Errorf(
						"terminal transition %q -> %q from %q: %v",
						from,
						to,
						source,
						err,
					)
				}
			}
		}
	}
}

func TestUnknownStatesRejected(t *testing.T) {
	unknown := State("unknown")

	fromErrors := []error{
		ValidateTransition(unknown, StateQueued, SourceAgent),
		ValidateTransition(StateQueued, unknown, SourceAgent),
	}

	for _, err := range fromErrors {
		if !errors.Is(err, ErrUnknownState) {
			t.Errorf(
				"expected ErrUnknownState, got %v",
				err,
			)
		}

		var stateErr *UnknownStateError

		if !errors.As(err, &stateErr) {
			t.Errorf(
				"expected UnknownStateError, got %T",
				err,
			)
		}

		var transitionErr *TransitionError

		if !errors.As(err, &transitionErr) {
			t.Errorf(
				"expected TransitionError, got %T",
				err,
			)
		}
	}

	snapshot := Snapshot{
		State:   unknown,
		Version: 1,
	}

	if _, err := snapshot.Apply(
		StateQueued,
		SourceAgent,
		1,
	); !errors.Is(err, ErrUnknownState) {
		t.Errorf(
			"apply from unknown state: expected ErrUnknownState, got %v",
			err,
		)
	}
}

func TestRollbackRestrictions(t *testing.T) {
	err := ValidateTransition(
		StateActive,
		StateRolledBack,
		SourceAgent,
	)

	if !errors.Is(err, ErrServerControlledTransition) {
		t.Fatalf(
			"agent rollback transition: expected server-controlled error, got %v",
			err,
		)
	}

	var transitionErr *TransitionError

	if !errors.As(err, &transitionErr) {
		t.Fatalf("expected TransitionError, got %T", err)
	}

	if transitionErr.From != StateActive ||
		transitionErr.To != StateRolledBack ||
		transitionErr.Source != SourceAgent {
		t.Errorf("unexpected transition error details: %+v", transitionErr)
	}

	if CanTransition(
		StateActive,
		StateRolledBack,
		SourceAgent,
	) {
		t.Error("agent must not be able to trigger rollback cutover")
	}

	if err := ValidateTransition(
		StateActive,
		StateRolledBack,
		SourceServer,
	); err != nil {
		t.Errorf(
			"server rollback transition: %v",
			err,
		)
	}

	if !CanTransition(
		StateActive,
		StateRolledBack,
		SourceServer,
	) {
		t.Error("server must be able to trigger rollback cutover")
	}
}

func TestInvalidSourceRejected(t *testing.T) {
	err := ValidateTransition(
		StateQueued,
		StatePulling,
		Source("http"),
	)

	if !errors.Is(err, ErrInvalidSource) {
		t.Fatalf(
			"expected ErrInvalidSource, got %v",
			err,
		)
	}

	err = ValidateTransition(
		StateQueued,
		StateQueued,
		Source(""),
	)

	if !errors.Is(err, ErrInvalidSource) {
		t.Fatalf(
			"same-state with invalid source: got %v",
			err,
		)
	}
}

func TestApplyVersioning(t *testing.T) {
	snapshot := Snapshot{
		State:   StateQueued,
		Version: 0,
	}

	steps := []struct {
		state  State
		source Source
	}{
		{StatePulling, SourceAgent},
		{StateStarting, SourceAgent},
		{StateHealthcheck, SourceAgent},
		{StateActive, SourceAgent},
		{StateRolledBack, SourceServer},
	}

	for i, step := range steps {
		result, err := snapshot.Apply(
			step.state,
			step.source,
			snapshot.Version,
		)
		if err != nil {
			t.Fatalf(
				"step %d (%q): %v",
				i,
				step.state,
				err,
			)
		}

		if !result.Changed {
			t.Errorf(
				"step %d (%q) must report a change",
				i,
				step.state,
			)
		}

		if result.Version != snapshot.Version+1 {
			t.Errorf(
				"step %d version = %d, want %d",
				i,
				result.Version,
				snapshot.Version+1,
			)
		}

		if result.From != snapshot.State ||
			result.State != step.state {
			t.Errorf(
				"step %d transition = %q -> %q",
				i,
				result.From,
				result.State,
			)
		}

		snapshot = Snapshot{
			State:   result.State,
			Version: result.Version,
		}
	}

	if snapshot.Version != 5 {
		t.Errorf("final version = %d, want 5", snapshot.Version)
	}
}

func TestApplyRejectsStaleVersion(t *testing.T) {
	snapshot := Snapshot{
		State:   StatePulling,
		Version: 3,
	}

	result, err := snapshot.Apply(
		StateStarting,
		SourceAgent,
		2,
	)

	if !errors.Is(err, ErrVersionConflict) {
		t.Fatalf(
			"expected ErrVersionConflict, got %v",
			err,
		)
	}

	var conflictErr *VersionConflictError

	if !errors.As(err, &conflictErr) {
		t.Fatalf(
			"expected VersionConflictError, got %T",
			err,
		)
	}

	if conflictErr.Expected != 2 || conflictErr.Actual != 3 {
		t.Errorf(
			"conflict = expected %d actual %d",
			conflictErr.Expected,
			conflictErr.Actual,
		)
	}

	if result != (TransitionResult{}) {
		t.Errorf(
			"stale transition returned result %+v",
			result,
		)
	}
}

func TestOptimisticConcurrencySimulation(t *testing.T) {
	loaded := Snapshot{
		State:   StateQueued,
		Version: 0,
	}

	first, err := loaded.Apply(
		StatePulling,
		SourceAgent,
		loaded.Version,
	)
	if err != nil {
		t.Fatalf("first transition: %v", err)
	}

	current := Snapshot{
		State:   first.State,
		Version: first.Version,
	}

	// A second request that read version 0 before the first write
	// must be rejected when applied against the current version 1.
	_, err = current.Apply(
		StateStarting,
		SourceAgent,
		0,
	)

	if !errors.Is(err, ErrVersionConflict) {
		t.Fatalf(
			"stale concurrent transition: expected ErrVersionConflict, got %v",
			err,
		)
	}
}
