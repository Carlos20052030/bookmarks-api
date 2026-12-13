package relay

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
	_ "github.com/jackc/pgx/v5/stdlib"
)

type mockPublisher struct{}

func (m *mockPublisher) Publish(evt dispatcher.Event) error { return nil }
func (m *mockPublisher) Close()                            {}

// testRelayWithDB creates a Relay with a real PostgreSQL connection.
func testRelayWithDB(t *testing.T, db *sql.DB) *Relay {
	r := NewRelay(db, &mockPublisher{})
	return r
}

// TestRelay_ShutdownOnContextCancel verifies that canceling the context
// causes the relay loop to exit cleanly, and that Stop() afterwards is
// safe and non-blocking (idempotent via sync.Once).
//
// This test requires a PostgreSQL database reachable via TEST_DATABASE_URL.
// It is skipped if the database is not available.
func TestRelay_ShutdownOnContextCancel(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://bookmarks:senha_simples_local_123@db:5432/bookmarks?sslmode=disable"
	}

	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Skipf("skipping test; database not available: %v", err)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		t.Skipf("skipping test; database not reachable: %v", err)
	}

	r := testRelayWithDB(t, db)

	ctx, cancel := context.WithCancel(context.Background())
	r.Start(ctx)

	// Let the relay loop run long enough to notice ctx.Done().
	// The ticker fires every 2 seconds; give it ~3 seconds.
	time.Sleep(3 * time.Second)

	// Cancel the context — the relay loop should exit via ctx.Done().
	cancel()

	// Wait for the goroutine to finish (at most 5 seconds).
	// waitGroup.Wait() blocks until the goroutine calls waitGroup.Done().
	// Since the select in Start() exits on ctx.Done(), the goroutine
	// should exit within a tick interval after cancellation.
	done := make(chan struct{})
	go func() {
		r.waitGroup.Wait()
		close(done)
	}()

	select {
	case <-done:
		// Goroutine exited cleanly — test passes
	case <-time.After(5 * time.Second):
		t.Error("relay goroutine did not exit after context cancellation")
		return
	}

	// Calling Stop() after ctx cancellation should be safe and non-blocking.
	// The stopOnce ensures the channel is closed only once, and the goroutine
	// has already exited, so Wait() returns immediately.
	r.Stop()

	// If we reach here without deadlock, the test passes.
	_ = done // suppress unused var warning
}