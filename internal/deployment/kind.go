package deployment

import (
	"errors"
	"fmt"
)

// Kind identifies whether a deployment is a normal release or a
// rollback release.
type Kind string

const (
	KindDeploy   Kind = "deploy"
	KindRollback Kind = "rollback"
)

var ErrUnknownKind = errors.New("unknown deployment kind")

// UnknownKindError is returned when a kind is not part of the
// deployment model.
type UnknownKindError struct {
	Kind Kind
}

func (e *UnknownKindError) Error() string {
	return fmt.Sprintf("unknown deployment kind %q", e.Kind)
}

func (e *UnknownKindError) Unwrap() error {
	return ErrUnknownKind
}

// IsValid reports whether the kind is a known deployment kind.
func (k Kind) IsValid() bool {
	return k == KindDeploy || k == KindRollback
}

// ParseKind parses and validates a persisted or requested kind.
func ParseKind(raw string) (Kind, error) {
	kind := Kind(raw)

	if !kind.IsValid() {
		return "", &UnknownKindError{Kind: kind}
	}

	return kind, nil
}
