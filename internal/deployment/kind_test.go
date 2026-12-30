package deployment

import (
	"errors"
	"testing"
)

func TestKindIsValidAndParse(t *testing.T) {
	for _, kind := range []Kind{KindDeploy, KindRollback} {
		if !kind.IsValid() {
			t.Errorf("kind %q must be valid", kind)
		}

		got, err := ParseKind(string(kind))
		if err != nil {
			t.Fatalf("parse kind %q: %v", kind, err)
		}

		if got != kind {
			t.Errorf("parse kind %q = %q", kind, got)
		}
	}

	for _, raw := range []string{"", "release", "DEPLOY"} {
		_, err := ParseKind(raw)
		if !errors.Is(err, ErrUnknownKind) {
			t.Fatalf(
				"parse kind %q: expected ErrUnknownKind, got %v",
				raw,
				err,
			)
		}

		var kindErr *UnknownKindError

		if !errors.As(err, &kindErr) {
			t.Fatalf(
				"parse kind %q: expected UnknownKindError, got %T",
				raw,
				err,
			)
		}
	}
}
