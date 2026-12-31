package deployment

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func TestValidateAndHashIdempotencyKey(t *testing.T) {
	secretKey := "secret-idempotency-key"

	hash, err := HashIdempotencyKey(secretKey)
	if err != nil {
		t.Fatalf("hash valid key: %v", err)
	}

	sum := sha256.Sum256([]byte(secretKey))
	wantHash := hex.EncodeToString(sum[:])

	if hash != wantHash {
		t.Errorf("hash = %q, want %q", hash, wantHash)
	}

	if len(hash) != 64 || strings.ToLower(hash) != hash {
		t.Errorf("hash %q is not 64-char lowercase hex", hash)
	}

	// Keys are opaque: validation does not trim or alter valid key bytes.
	spacedHash, err := HashIdempotencyKey("  padded key  ")
	if err != nil {
		t.Fatalf("hash padded key: %v", err)
	}

	paddedSum := sha256.Sum256([]byte("  padded key  "))
	if spacedHash != hex.EncodeToString(paddedSum[:]) {
		t.Error("valid padded key was normalized before hashing")
	}

	maxKey := strings.Repeat("k", MaxIdempotencyKeyBytes)
	if _, err := HashIdempotencyKey(maxKey); err != nil {
		t.Errorf("hash 128-byte key: %v", err)
	}

	invalidKeys := []struct {
		name string
		key  string
	}{
		{name: "empty", key: ""},
		{name: "spaces", key: "   "},
		{name: "tabs and newlines", key: "\t\n\r "},
		{
			name: "too long",
			key:  strings.Repeat("k", MaxIdempotencyKeyBytes+1),
		},
		{
			name: "multibyte too long",
			key:  strings.Repeat("é", 65), // 130 UTF-8 bytes
		},
	}

	for _, tc := range invalidKeys {
		t.Run(tc.name, func(t *testing.T) {
			_, err := HashIdempotencyKey(tc.key)
			if err == nil {
				t.Fatal("expected invalid idempotency key error")
			}

			if !errors.Is(err, ErrInvalidIdempotencyKey) {
				t.Errorf(
					"error = %v, want ErrInvalidIdempotencyKey",
					err,
				)
			}

			var invalid *InvalidIdempotencyKeyError
			if !errors.As(err, &invalid) {
				t.Fatalf(
					"error type = %T, want *InvalidIdempotencyKeyError",
					err,
				)
			}

			if tc.key != "" && strings.Contains(err.Error(), tc.key) {
				t.Errorf("error leaked raw key: %q", err.Error())
			}

			if strings.Contains(err.Error(), secretKey) {
				t.Errorf("error leaked unrelated secret key: %q", err.Error())
			}
		})
	}
}

func TestRequestFingerprints(t *testing.T) {
	deployHash, err := HashDeployRequest("project-1", "v1.0.0")
	if err != nil {
		t.Fatalf("deploy fingerprint: %v", err)
	}

	deployHashAgain, err := HashDeployRequest("project-1", "v1.0.0")
	if err != nil {
		t.Fatalf("deploy fingerprint repeat: %v", err)
	}

	if deployHash != deployHashAgain {
		t.Errorf(
			"deploy fingerprint not deterministic: %q != %q",
			deployHash,
			deployHashAgain,
		)
	}

	if len(deployHash) != 64 || strings.ToLower(deployHash) != deployHash {
		t.Errorf("deploy hash %q is not lowercase sha256", deployHash)
	}

	trimmedHash, err := HashDeployRequest(
		"  project-1  ",
		"  v1.0.0  ",
	)
	if err != nil {
		t.Fatalf("trimmed deploy fingerprint: %v", err)
	}

	if trimmedHash != deployHash {
		t.Error("trimmed validated deploy fields changed fingerprint")
	}

	differentTag, err := HashDeployRequest("project-1", "v2.0.0")
	if err != nil {
		t.Fatalf("different tag fingerprint: %v", err)
	}

	if differentTag == deployHash {
		t.Error("different image tag produced identical fingerprint")
	}

	differentProject, err := HashDeployRequest("project-2", "v1.0.0")
	if err != nil {
		t.Fatalf("different project fingerprint: %v", err)
	}

	if differentProject == deployHash {
		t.Error("different project produced identical fingerprint")
	}

	// Length-prefixed canonical fields prevent boundary ambiguity.
	left, err := HashDeployRequest("ab", "c")
	if err != nil {
		t.Fatalf("left boundary fingerprint: %v", err)
	}

	right, err := HashDeployRequest("a", "bc")
	if err != nil {
		t.Fatalf("right boundary fingerprint: %v", err)
	}

	if left == right {
		t.Error("canonical field boundaries are ambiguous")
	}

	rollbackHash, err := HashRollbackRequest(
		"project-1",
		"deploy-target",
	)
	if err != nil {
		t.Fatalf("rollback fingerprint: %v", err)
	}

	if len(rollbackHash) != 64 || strings.ToLower(rollbackHash) != rollbackHash {
		t.Errorf("rollback hash %q is not lowercase sha256", rollbackHash)
	}

	rollbackAgain, err := HashRollbackRequest(
		"project-1",
		"deploy-target",
	)
	if err != nil {
		t.Fatalf("rollback fingerprint repeat: %v", err)
	}

	if rollbackHash != rollbackAgain {
		t.Error("rollback fingerprint not deterministic")
	}

	differentTarget, err := HashRollbackRequest(
		"project-1",
		"deploy-other",
	)
	if err != nil {
		t.Fatalf("different target fingerprint: %v", err)
	}

	if differentTarget == rollbackHash {
		t.Error("different rollback target produced identical fingerprint")
	}

	if deployHash == rollbackHash {
		t.Error("deploy and rollback fingerprints collided")
	}
}

func TestRequestFingerprintValidation(t *testing.T) {
	if _, err := HashDeployRequest("", "v1"); !errors.Is(
		err,
		ErrInvalidRequestFingerprint,
	) {
		t.Errorf(
			"empty deploy project: got %v, want ErrInvalidRequestFingerprint",
			err,
		)
	}

	if _, err := HashDeployRequest("project-1", "   "); !errors.Is(
		err,
		ErrInvalidRequestFingerprint,
	) {
		t.Errorf(
			"empty deploy tag: got %v, want ErrInvalidRequestFingerprint",
			err,
		)
	}

	if _, err := HashRollbackRequest("project-1", ""); !errors.Is(
		err,
		ErrInvalidRequestFingerprint,
	) {
		t.Errorf(
			"empty rollback target: got %v, want ErrInvalidRequestFingerprint",
			err,
		)
	}

	var invalid *InvalidRequestFingerprintError
	if _, err := HashDeployRequest("", "v1"); !errors.As(err, &invalid) {
		t.Errorf(
			"empty deploy project error type = %T, want *InvalidRequestFingerprintError",
			err,
		)
	}

	if invalid != nil && invalid.Operation != KindDeploy {
		t.Errorf(
			"invalid operation = %q, want deploy",
			invalid.Operation,
		)
	}
}
