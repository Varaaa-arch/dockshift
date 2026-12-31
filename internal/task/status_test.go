package task

import (
	"errors"
	"testing"
)

func TestStatusValidationAndParsing(t *testing.T) {
	valid := []Status{
		StatusPending,
		StatusLeased,
		StatusCompleted,
		StatusFailed,
	}

	for _, status := range valid {
		if !status.IsValid() {
			t.Errorf("status %q should be valid", status)
		}

		parsed, err := ParseStatus(string(status))
		if err != nil {
			t.Errorf("parse status %q: %v", status, err)
		}
		if parsed != status {
			t.Errorf("parsed status = %q, want %q", parsed, status)
		}
	}

	if StatusCompleted.IsTerminal() == false ||
		StatusFailed.IsTerminal() == false {
		t.Error("completed and failed should be terminal")
	}

	if StatusPending.IsTerminal() || StatusLeased.IsTerminal() {
		t.Error("pending and leased should not be terminal")
	}

	_, err := ParseStatus("running")
	if !errors.Is(err, ErrUnknownStatus) {
		t.Errorf("parse invalid status error = %v, want ErrUnknownStatus", err)
	}

	var unknown *UnknownStatusError
	if !errors.As(err, &unknown) || unknown.Status != "running" {
		t.Errorf("invalid status error = %#v", err)
	}

	if DefaultMaxAttempts != 3 {
		t.Errorf("DefaultMaxAttempts = %d, want 3", DefaultMaxAttempts)
	}

	if DefaultLeaseDuration.Minutes() != 2 {
		t.Errorf("DefaultLeaseDuration = %s, want 2m", DefaultLeaseDuration)
	}
}
