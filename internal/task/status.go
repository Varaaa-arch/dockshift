package task

import (
	"errors"
	"fmt"
	"time"
)

// Status represents the lifecycle status of an agent task.
type Status string

const (
	StatusPending   Status = "pending"
	StatusLeased    Status = "leased"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
)

const (
	// DefaultMaxAttempts is the maximum number of execution attempts for
	// an agent task before it is failed by the server.
	DefaultMaxAttempts = 3
	// DefaultLeaseDuration is how long an agent owns a claimed task
	// before the lease can be recovered.
	DefaultLeaseDuration = 2 * time.Minute
)

var ErrUnknownStatus = errors.New("unknown agent task status")

// UnknownStatusError is returned when a status is not part of the agent
// task lifecycle.
type UnknownStatusError struct {
	Status Status
}

func (e *UnknownStatusError) Error() string {
	return fmt.Sprintf("unknown agent task status %q", e.Status)
}

func (e *UnknownStatusError) Unwrap() error {
	return ErrUnknownStatus
}

// IsValid reports whether the status is part of the agent task lifecycle.
func (s Status) IsValid() bool {
	switch s {
	case StatusPending, StatusLeased, StatusCompleted, StatusFailed:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether no further task transitions are expected.
func (s Status) IsTerminal() bool {
	return s == StatusCompleted || s == StatusFailed
}

// ParseStatus parses and validates a persisted or requested status.
func ParseStatus(raw string) (Status, error) {
	status := Status(raw)

	if !status.IsValid() {
		return "", &UnknownStatusError{Status: status}
	}

	return status, nil
}
