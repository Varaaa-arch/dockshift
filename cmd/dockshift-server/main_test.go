package main

import (
	"crypto/rand"
	"encoding/base64"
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
