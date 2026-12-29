package security

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func newTestEncryptor(t *testing.T) *Encryptor {
	t.Helper()

	key := make([]byte, 32)

	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	encryptor, err := NewEncryptor(
		base64.StdEncoding.EncodeToString(key),
	)
	if err != nil {
		t.Fatal(err)
	}

	return encryptor
}

func TestEncryptionRoundTrip(t *testing.T) {
	encryptor := newTestEncryptor(t)

	const plaintext = "DATABASE_PASSWORD=super-secret"

	ciphertext, err := encryptor.Encrypt(plaintext)
	if err != nil {
		t.Fatal(err)
	}

	if ciphertext == plaintext {
		t.Fatal("plaintext was not encrypted")
	}

	if !strings.HasPrefix(ciphertext, "v1:") {
		t.Fatal("missing encryption version")
	}

	decrypted, err := encryptor.Decrypt(ciphertext)
	if err != nil {
		t.Fatal(err)
	}

	if decrypted != plaintext {
		t.Errorf(
			"expected %q, got %q",
			plaintext,
			decrypted,
		)
	}
}

func TestEncryptionUsesRandomNonce(t *testing.T) {
	encryptor := newTestEncryptor(t)

	first, err := encryptor.Encrypt("same-value")
	if err != nil {
		t.Fatal(err)
	}

	second, err := encryptor.Encrypt("same-value")
	if err != nil {
		t.Fatal(err)
	}

	if first == second {
		t.Fatal("ciphertexts must differ")
	}
}

func TestEncryptionRejectsInvalidKey(t *testing.T) {
	tests := []struct {
		name string
		key  string
	}{
		{
			name: "empty key",
			key:  "",
		},
		{
			name: "invalid base64",
			key:  "not-valid-base64!",
		},
		{
			name: "short key",
			key: base64.StdEncoding.EncodeToString(
				[]byte("short"),
			),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewEncryptor(tt.key)

			if err == nil {
				t.Fatal("expected invalid key error")
			}
		})
	}
}

func TestEncryptionRejectsInvalidCiphertext(t *testing.T) {
	encryptor := newTestEncryptor(t)

	tests := []string{
		"",
		"plain-text",
		"v2:unknown-version",
		"v1:not-base64!",
		"v1:c2hvcnQ=",
	}

	for _, value := range tests {
		_, err := encryptor.Decrypt(value)

		if !errors.Is(err, ErrInvalidCiphertext) {
			t.Errorf(
				"expected ErrInvalidCiphertext, got %v",
				err,
			)
		}
	}
}

func TestEncryptionRejectsTampering(t *testing.T) {
	encryptor := newTestEncryptor(t)

	value, err := encryptor.Encrypt("secret-value")
	if err != nil {
		t.Fatal(err)
	}

	data, err := base64.StdEncoding.DecodeString(
		strings.TrimPrefix(value, "v1:"),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Modifikasi satu byte ciphertext.
	data[len(data)-1] ^= 0x01

	tampered := "v1:" +
		base64.StdEncoding.EncodeToString(data)

	_, err = encryptor.Decrypt(tampered)

	if !errors.Is(err, ErrInvalidCiphertext) {
		t.Fatalf("expected tampering rejection, got %v", err)
	}
}

func TestEncryptionRejectsWrongKey(t *testing.T) {
	first := newTestEncryptor(t)
	second := newTestEncryptor(t)

	value, err := first.Encrypt("secret-value")
	if err != nil {
		t.Fatal(err)
	}

	_, err = second.Decrypt(value)

	if !errors.Is(err, ErrInvalidCiphertext) {
		t.Fatalf("expected wrong key rejection, got %v", err)
	}
}

func TestEncryptionEmptyPlaintext(t *testing.T) {
	encryptor := newTestEncryptor(t)

	value, err := encryptor.Encrypt("")
	if err != nil {
		t.Fatal(err)
	}

	plaintext, err := encryptor.Decrypt(value)
	if err != nil {
		t.Fatal(err)
	}

	if plaintext != "" {
		t.Fatal("expected empty plaintext")
	}
}
