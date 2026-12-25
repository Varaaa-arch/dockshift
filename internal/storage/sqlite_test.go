package storage

import (
	"context"
	"path/filepath"
	"testing"
)

func TestOpenSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dockshift.db")

	db, err := OpenSQLite(context.Background(), path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	t.Cleanup(func() {
		db.Close()
	})

	tests := []struct {
		name string
		sql  string
		want any
	}{
		{
			name: "WAL enabled",
			sql:  "PRAGMA journal_mode",
			want: "wal",
		},
		{
			name: "foreign keys enabled",
			sql:  "PRAGMA foreign_keys",
			want: int64(1),
		},
		{
			name: "busy timeout configured",
			sql:  "PRAGMA busy_timeout",
			want: int64(5000),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got any

			err := db.QueryRow(tt.sql).Scan(&got)
			if err != nil {
				t.Fatalf("query pragma: %v", err)
			}

			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
