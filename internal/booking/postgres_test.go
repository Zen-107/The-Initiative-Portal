package booking

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Zen-107/The-Initiative-Portal/internal/database"
)

func TestPrice(t *testing.T) {
	cases := []struct {
		name           string
		perHour        int64
		party          int
		length         time.Duration
		total, deposit int64
	}{
		{"4 people, 3 hours at 60 baht", 6000, 4, 3 * time.Hour, 72000, 14400},
		{"half hour", 6000, 2, 30 * time.Minute, 6000, 1200},
		{"leftover seconds are not charged", 6000, 1, time.Hour + 59*time.Second, 6000, 1200},
		{"fraction of a satang is dropped", 100, 1, 10 * time.Minute, 16, 3},
	}
	for _, c := range cases {
		total, deposit := Price(c.perHour, c.party, evening, evening.Add(c.length))
		if total != c.total || deposit != c.deposit {
			t.Errorf("%s: got total %d deposit %d, want %d and %d", c.name, total, deposit, c.total, c.deposit)
		}
	}
}

// testStore wipes and rebuilds the database named by TEST_DATABASE_URL.
// The tests are skipped when it is not set. Never point it at real data.
func testStore(t *testing.T) (*PostgresStore, *pgxpool.Pool) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL tests")
	}
	ctx := context.Background()
	// "up" first so goose has its version table even on an empty database.
	for _, cmd := range []string{"up", "reset", "up"} {
		if err := database.Migrate(ctx, url, cmd); err != nil {
			t.Fatalf("migrate %s: %v", cmd, err)
		}
	}
	if err := database.Seed(ctx, url); err != nil {
		t.Fatalf("seed: %v", err)
	}
	pool, err := database.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return NewPostgresStore(pool), pool
}

func tableID(t *testing.T, pool *pgxpool.Pool, code string) int {
	t.Helper()
	var id int
	if err := pool.QueryRow(context.Background(), `SELECT id FROM game_tables WHERE code = $1`, code).Scan(&id); err != nil {
		t.Fatalf("table %s: %v", code, err)
	}
	return id
}

// The same rush as the in-memory tests, against the database. No Go lock is
// involved: only the exclusion constraint stops the other 99.
func TestPostgresStoreBooksOnce(t *testing.T) {
	s, pool := testStore(t)
	a1 := tableID(t, pool, "A1")

	ctx := context.Background()
	got := rushTable(s, a1, 100)
	if got != 1 {
		t.Fatalf("expected exactly 1 booking, got %d", got)
	}
	list, err := s.List(ctx, a1)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 stored booking, got %d", len(list))
	}
	b := list[0]
	if b.Status != StatusPendingPayment || b.TotalAmount != 36000 || b.DepositAmount != 7200 {
		t.Errorf("unexpected booking %+v", b)
	}
}

func TestPostgresStoreRules(t *testing.T) {
	s, pool := testStore(t)
	a1 := tableID(t, pool, "A1") // seats 2 to 4
	a2 := tableID(t, pool, "A2")
	h := time.Hour

	cases := []struct {
		name       string
		table      int
		party      int
		start, end time.Time
		want       error
	}{
		{"first booking", a1, 2, evening, evening.Add(3 * h), nil},
		{"same time", a1, 2, evening, evening.Add(3 * h), ErrConflict},
		{"starts inside", a1, 2, evening.Add(h), evening.Add(4 * h), ErrConflict},
		{"covers it", a1, 2, evening.Add(-h), evening.Add(5 * h), ErrConflict},
		{"ends exactly when it starts", a1, 2, evening.Add(-2 * h), evening, nil},
		{"starts exactly when it ends", a1, 2, evening.Add(3 * h), evening.Add(4 * h), nil},
		{"other table same time", a2, 2, evening, evening.Add(3 * h), nil},
		{"too many people", a2, 5, evening.Add(5 * h), evening.Add(6 * h), ErrPartySize},
		{"too few people", a2, 1, evening.Add(5 * h), evening.Add(6 * h), ErrPartySize},
		{"no such table", 9999, 2, evening, evening.Add(h), ErrTableNotFound},
		{"end before start", a2, 2, evening, evening.Add(-h), ErrInvalidTime},
	}
	for _, c := range cases {
		_, err := s.Book(context.Background(), Request{TableID: c.table, Name: "x", PartySize: c.party, Start: c.start, End: c.end})
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}

// A cancelled booking no longer holds the table.
func TestPostgresStoreCancelledFreesTable(t *testing.T) {
	s, pool := testStore(t)
	a1 := tableID(t, pool, "A1")
	ctx := context.Background()
	req := Request{TableID: a1, Name: "x", PartySize: 2, Start: evening, End: evening.Add(2 * time.Hour)}

	b, err := s.Book(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE bookings SET status = 'cancelled' WHERE id = $1`, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Book(ctx, req); err != nil {
		t.Fatalf("booking after cancel: %v", err)
	}
}
