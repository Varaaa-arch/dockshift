package storage

import (
	"context"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func TestMigrationUpAndDown(t *testing.T) {
	ctx := context.Background()

	db, err := OpenSQLite(
		ctx,
		filepath.Join(t.TempDir(), "test.db"),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		db.Close()
	})

	files := fstest.MapFS{
		"0001_example.up.sql": &fstest.MapFile{
			Data: []byte(`
				CREATE TABLE example (
					id INTEGER PRIMARY KEY
				);
			`),
		},
		"0001_example.down.sql": &fstest.MapFile{
			Data: []byte(`DROP TABLE example;`),
		},
	}

	// Jalankan migrasi pertama kali.
	if err := MigrateUp(ctx, db, files); err != nil {
		t.Fatal(err)
	}

	// Jalankan ulang untuk menguji idempotency.
	if err := MigrateUp(ctx, db, files); err != nil {
		t.Fatal(err)
	}

	var count int

	err = db.QueryRow(`
		SELECT COUNT(*) FROM schema_migrations
	`).Scan(&count)

	if err != nil {
		t.Fatal(err)
	}

	if count != 1 {
		t.Fatalf("got %d migrations, want 1", count)
	}

	// Rollback migrasi terakhir.
	if err := MigrateDown(ctx, db, files); err != nil {
		t.Fatal(err)
	}

	var exists bool

	err = db.QueryRow(`
		SELECT EXISTS(
			SELECT 1 FROM sqlite_master
			WHERE type = 'table' AND name = 'example'
		)
	`).Scan(&exists)

	if err != nil {
		t.Fatal(err)
	}

	if exists {
		t.Fatal("example table still exists after rollback")
	}
}

func TestMigrationRollbackOnError(t *testing.T) {
	ctx := context.Background()

	db, err := OpenSQLite(
		ctx,
		filepath.Join(t.TempDir(), "test.db"),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		db.Close()
	})

	files := fstest.MapFS{
		"0001_broken.up.sql": &fstest.MapFile{
			Data: []byte(`
				CREATE TABLE broken (
					id INTEGER PRIMARY KEY
				);
				INVALID SQL;
			`),
		},
		"0001_broken.down.sql": &fstest.MapFile{
			Data: []byte(`DROP TABLE broken;`),
		},
	}

	if err := MigrateUp(ctx, db, files); err == nil {
		t.Fatal("expected migration error")
	}

	var exists bool

	err = db.QueryRow(`
		SELECT EXISTS(
			SELECT 1 FROM sqlite_master
			WHERE type = 'table' AND name = 'broken'
		)
	`).Scan(&exists)

	if err != nil {
		t.Fatal(err)
	}

	if exists {
		t.Fatal("failed migration was not rolled back")
	}

	var count int

	err = db.QueryRow(`
		SELECT COUNT(*) FROM schema_migrations
	`).Scan(&count)

	if err != nil {
		t.Fatal(err)
	}

	if count != 0 {
		t.Fatalf("got %d migrations, want 0", count)
	}
}
