package booking

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Zen-107/The-Initiative-Portal/internal/database/dbtest"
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

// testStore gives the test its own fresh database (see package dbtest).
func testStore(t *testing.T) (*PostgresStore, *pgxpool.Pool) {
	t.Helper()
	pool := dbtest.New(t)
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

// Every loser of a rush must get ErrConflict (409), not a database error
// (500). Before Book locked the table's row this failed with "deadlock
// detected": concurrent inserts into an exclusion constraint each wait for
// the other's uncommitted row, so two of them can wait on each other forever
// until Postgres kills one. It runs several rounds with a big pool so many
// inserts really overlap, because the deadlock depends on timing.
func TestPostgresStoreRushOnlyConflicts(t *testing.T) {
	_, small := testStore(t)
	ctx := context.Background()

	cfg := small.Config().Copy()
	cfg.MaxConns = 40
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := NewPostgresStore(pool)
	a1 := tableID(t, pool, "A1")

	// Like cmd/rush: every request comes from one account.
	var userID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE email = 'customer@portal.test'`).Scan(&userID); err != nil {
		t.Fatal(err)
	}

	const rounds, n = 10, 200
	for round := 0; round < rounds; round++ {
		day := evening.AddDate(0, 0, round)
		errs := make(chan error, n)
		start := make(chan struct{})
		for i := 0; i < n; i++ {
			go func() {
				<-start
				_, err := s.Book(ctx, Request{TableID: a1, UserID: userID, Name: "x", PartySize: 2, Start: day, End: day.Add(3 * time.Hour)})
				errs <- err
			}()
		}
		close(start)

		var ok, conflict int
		others := map[string]int{}
		for i := 0; i < n; i++ {
			switch err := <-errs; {
			case err == nil:
				ok++
			case errors.Is(err, ErrConflict):
				conflict++
			default:
				others[err.Error()]++
			}
		}
		if ok != 1 || conflict != n-1 {
			t.Fatalf("round %d: got %d booked, %d conflicts, other errors %v; want 1 and %d", round+1, ok, conflict, others, n-1)
		}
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
