package deployment

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	// MaxIdempotencyKeyBytes is the maximum accepted Idempotency-Key
	// length in UTF-8 bytes.
	MaxIdempotencyKeyBytes = 128

	requestFingerprintVersion = "dockshift.deployment.request.v1"
)

var (
	ErrInvalidIdempotencyKey     = errors.New("invalid idempotency key")
	ErrInvalidRequestFingerprint = errors.New("invalid request fingerprint")
)

// InvalidIdempotencyKeyError identifies a rejected Idempotency-Key.
// Its message intentionally never includes the raw key value.
type InvalidIdempotencyKeyError struct {
	Reason string
}

func (e *InvalidIdempotencyKeyError) Error() string {
	if e.Reason == "" {
		return ErrInvalidIdempotencyKey.Error()
	}

	return fmt.Sprintf("%s: %s", ErrInvalidIdempotencyKey, e.Reason)
}

func (e *InvalidIdempotencyKeyError) Unwrap() error {
	return ErrInvalidIdempotencyKey
}

// InvalidRequestFingerprintError identifies a request that cannot be
// fingerprinted, for example because a required field is empty.
type InvalidRequestFingerprintError struct {
	Operation Kind
	Reason    string
}

func (e *InvalidRequestFingerprintError) Error() string {
	prefix := ErrInvalidRequestFingerprint.Error()

	if e.Operation != "" {
		prefix = fmt.Sprintf("%s for %s", prefix, e.Operation)
	}

	if e.Reason == "" {
		return prefix
	}

	return fmt.Sprintf("%s: %s", prefix, e.Reason)
}

func (e *InvalidRequestFingerprintError) Unwrap() error {
	return ErrInvalidRequestFingerprint
}

// ValidateIdempotencyKey checks the raw idempotency key without
// mutating it. Keys must be non-empty, at most 128 bytes, and must not
// consist solely of whitespace. Error messages never include the key.
func ValidateIdempotencyKey(key string) error {
	if key == "" {
		return &InvalidIdempotencyKeyError{Reason: "must not be empty"}
	}

	if len(key) > MaxIdempotencyKeyBytes {
		return &InvalidIdempotencyKeyError{
			Reason: fmt.Sprintf(
				"must not exceed %d bytes",
				MaxIdempotencyKeyBytes,
			),
		}
	}

	if strings.TrimSpace(key) == "" {
		return &InvalidIdempotencyKeyError{
			Reason: "must not be whitespace only",
		}
	}

	return nil
}

// HashIdempotencyKey validates the raw key and returns its SHA-256
// digest as lowercase hexadecimal. The raw key is never returned.
func HashIdempotencyKey(key string) (string, error) {
	if err := ValidateIdempotencyKey(key); err != nil {
		return "", err
	}

	sum := sha256.Sum256([]byte(key))

	return hex.EncodeToString(sum[:]), nil
}

// HashDeployRequest computes the deterministic SHA-256 fingerprint for
// a deploy request. The fingerprint covers the operation kind, project
// ID, and validated image tag. Generated IDs and timestamps are never
// included.
func HashDeployRequest(projectID, imageTag string) (string, error) {
	projectID = strings.TrimSpace(projectID)
	imageTag = strings.TrimSpace(imageTag)

	return hashRequestFingerprint(
		KindDeploy,
		projectID,
		[]string{imageTag},
		[]string{"project_id", "image_tag"},
	)
}

// HashRollbackRequest computes the deterministic SHA-256 fingerprint
// for a rollback request. The fingerprint covers the operation kind,
// project ID, and target deployment ID. Generated IDs and timestamps
// are never included.
func HashRollbackRequest(
	projectID string,
	targetDeploymentID string,
) (string, error) {
	projectID = strings.TrimSpace(projectID)
	targetDeploymentID = strings.TrimSpace(targetDeploymentID)

	return hashRequestFingerprint(
		KindRollback,
		projectID,
		[]string{targetDeploymentID},
		[]string{"target_deployment_id"},
	)
}

func hashRequestFingerprint(
	kind Kind,
	projectID string,
	fields []string,
	fieldNames []string,
) (string, error) {
	if !kind.IsValid() {
		return "", &InvalidRequestFingerprintError{
			Operation: kind,
			Reason:    "invalid operation kind",
		}
	}

	if projectID == "" {
		return "", &InvalidRequestFingerprintError{
			Operation: kind,
			Reason:    "project ID is required",
		}
	}

	for i, field := range fields {
		if field == "" {
			name := "field"
			if i < len(fieldNames) {
				name = fieldNames[i]
			}

			return "", &InvalidRequestFingerprintError{
				Operation: kind,
				Reason:    fmt.Sprintf("%s is required", name),
			}
		}
	}

	var builder strings.Builder

	writeCanonicalField(&builder, requestFingerprintVersion)
	writeCanonicalField(&builder, string(kind))
	writeCanonicalField(&builder, projectID)

	for _, field := range fields {
		writeCanonicalField(&builder, field)
	}

	sum := sha256.Sum256([]byte(builder.String()))

	return hex.EncodeToString(sum[:]), nil
}

func writeCanonicalField(builder *strings.Builder, value string) {
	fmt.Fprintf(builder, "%d:", len(value))
	builder.WriteString(value)
	builder.WriteByte('|')
}
