package main

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestValidateEncryptionKey(t *testing.T) {
	validKey := make([]byte, 32)

	if _, err := rand.Read(validKey); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		key     string
		wantErr bool
	}{
		{
			name:    "missing key",
			key:     "",
			wantErr: true,
		},
		{
			name:    "invalid base64",
			key:     "invalid-key!",
			wantErr: true,
		},
		{
			name: "incorrect key size",
			key: base64.StdEncoding.EncodeToString(
				[]byte("short"),
			),
			wantErr: true,
		},
		{
			name: "valid AES-256 key",
			key: base64.StdEncoding.EncodeToString(
				validKey,
			),
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(
				"DOCKSHIFT_ENCRYPTION_KEY",
				tt.key,
			)

			err := validateEncryptionKey()

			if (err != nil) != tt.wantErr {
				t.Fatalf(
					"expected error=%v, got %v",
					tt.wantErr,
					err,
				)
			}
		})
	}
}

func TestRunRejectsMissingOrInvalidEncryptionKey(t *testing.T) {
	tests := []struct {
		name string
		key  string
	}{
		{
			name: "missing key",
			key:  "",
		},
		{
			name: "invalid key",
			key:  "invalid-key!",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DOCKSHIFT_ENCRYPTION_KEY", tt.key)

			dbPath := filepath.Join(
				t.TempDir(),
				"dockshift.db",
			)
			t.Setenv("DOCKSHIFT_DB_PATH", dbPath)

			if err := run(); err == nil {
				t.Fatal("expected startup error")
			}

			if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
				t.Fatalf(
					"database must not be opened on invalid key: %v",
					err,
				)
			}
		})
	}
}
