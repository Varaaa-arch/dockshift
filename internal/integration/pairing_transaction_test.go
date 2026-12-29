package integration_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dockshift/internal/repository"
)

func pairingCodeHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func TestConcurrentPairing(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	repo := repository.NewPairingRepository(db)

	codeHash := pairingCodeHash("concurrent-code")
	now := time.Now().Unix()

	err := repo.Create(
		ctx,
		codeHash,
		"concurrent-node",
		now,
		now+300,
	)
	if err != nil {
		t.Fatal(err)
	}

	const workers = 10

	var wg sync.WaitGroup
	var success atomic.Int32
	var rejected atomic.Int32

	unexpected := make(chan error, workers)
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			<-start

			_, err := repo.Consume(
				ctx,
				codeHash,
				fmt.Sprintf("node-%d", i),
				fmt.Sprintf("token-hash-%d", i),
				now,
			)

			switch {
			case err == nil:
				success.Add(1)

			case errors.Is(err, repository.ErrInvalidPairing):
				rejected.Add(1)

			default:
				unexpected <- err
			}
		}(i)
	}

	close(start)
	wg.Wait()
	close(unexpected)

	for err := range unexpected {
		t.Errorf("unexpected error: %v", err)
	}

	if got := success.Load(); got != 1 {
		t.Errorf("expected 1 success, got %d", got)
	}

	if got := rejected.Load(); got != workers-1 {
		t.Errorf(
			"expected %d rejected, got %d",
			workers-1,
			got,
		)
	}

	var count int

	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM nodes
		WHERE name = ?
	`, "concurrent-node").Scan(&count)
	if err != nil {
		t.Fatal(err)
	}

	if count != 1 {
		t.Errorf("expected 1 node, got %d", count)
	}
}

func TestPairingRollback(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	repo := repository.NewPairingRepository(db)
	nodes := repository.NewNodeRepository(db)

	now := time.Now().Unix()

	// Buat node yang ID-nya sudah digunakan.
	err := nodes.Create(ctx, repository.Node{
		ID:             "duplicate-node",
		Name:           "existing-node",
		AgentTokenHash: "existing-token-hash",
		Status:         "OFFLINE",
	})
	if err != nil {
		t.Fatal(err)
	}

	codeHash := pairingCodeHash("rollback-code")

	err = repo.Create(
		ctx,
		codeHash,
		"rollback-node",
		now,
		now+300,
	)
	if err != nil {
		t.Fatal(err)
	}

	// INSERT harus gagal karena duplicate primary key.
	_, err = repo.Consume(
		ctx,
		codeHash,
		"duplicate-node",
		"new-token-hash",
		now,
	)

	if err == nil {
		t.Fatal("expected duplicate node error")
	}

	var consumedAt sql.NullInt64

	err = db.QueryRowContext(ctx, `
		SELECT consumed_at
		FROM agent_pairings
		WHERE code_hash = ?
	`, codeHash).Scan(&consumedAt)
	if err != nil {
		t.Fatal(err)
	}

	if consumedAt.Valid {
		t.Fatal("pairing code consumed despite rollback")
	}

	// Pairing code harus tetap bisa digunakan.
	node, err := repo.Consume(
		ctx,
		codeHash,
		"new-node-id",
		"new-token-hash",
		now,
	)
	if err != nil {
		t.Fatalf("pairing after rollback: %v", err)
	}

	if node.ID != "new-node-id" {
		t.Errorf("unexpected node ID: %s", node.ID)
	}
}

func TestExpiredPairingCode(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	repo := repository.NewPairingRepository(db)

	now := time.Now().Unix()
	codeHash := pairingCodeHash("expired-code")

	err := repo.Create(
		ctx,
		codeHash,
		"expired-node",
		now-600,
		now-300,
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = repo.Consume(
		ctx,
		codeHash,
		"expired-node-id",
		"expired-token-hash",
		now,
	)

	if !errors.Is(err, repository.ErrInvalidPairing) {
		t.Fatalf("expected ErrInvalidPairing, got %v", err)
	}

	var count int

	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM nodes
		WHERE id = ?
	`, "expired-node-id").Scan(&count)
	if err != nil {
		t.Fatal(err)
	}

	if count != 0 {
		t.Errorf("expired pairing created %d nodes", count)
	}
}
