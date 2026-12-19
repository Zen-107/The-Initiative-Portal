package booking

import (
	"context"
	"errors"
	"testing"
	"time"
)

func addGame(t *testing.T, s *PostgresStore, title string, minMin, maxMin, copies int) int {
	t.Helper()
	g, err := s.SaveGame(context.Background(), 0, 0, GameInput{
		Title: title, Difficulty: 2, MinPlayers: 2, MaxPlayers: 4,
		MinMinutes: minMin, MaxMinutes: maxMin, Copies: copies, Active: true,
	})
	if err != nil {
		t.Fatalf("add %s: %v", title, err)
	}
	return g.ID
}

// A booking reserves its games: a game with one box can be on only one
// table at a time, the chosen games must fit in the booked time, and a
// booking takes at most three.
func TestBookWithGames(t *testing.T) {
	s, pool := testStore(t)
	ctx := context.Background()
	a1, a2 := tableID(t, pool, "A1"), tableID(t, pool, "A2")
	h := time.Hour
	long := addGame(t, s, "Long Game", 120, 180, 1)
	short := addGame(t, s, "Short Game", 30, 45, 2)
	g3 := addGame(t, s, "Third", 15, 20, 1)
	g4 := addGame(t, s, "Fourth", 15, 20, 1)

	book := func(table int, start time.Time, hours time.Duration, games ...int) (Booking, error) {
		return s.Book(ctx, Request{TableID: table, Name: "x", PartySize: 2, Start: start, End: start.Add(hours), GameIDs: games})
	}

	first, err := book(a1, evening, 3*h, long, short)
	if err != nil {
		t.Fatalf("first booking: %v", err)
	}
	got, err := s.GamesFor(ctx, []int64{first.ID})
	if err != nil || len(got[first.ID]) != 2 {
		t.Fatalf("games of the first booking: %v %v", got, err)
	}

	var rule *RuleError
	// The only box of Long Game is on A1 from 18:00 to 21:00.
	if _, err := book(a2, evening.Add(h), 3*h, long); !errors.As(err, &rule) {
		t.Errorf("same box at the same time: got %v", err)
	}
	// Short Game has two boxes, so a second table can have it too.
	if _, err := book(a2, evening.Add(h), 2*h, short); err != nil {
		t.Errorf("second box: %v", err)
	}
	// After A1 ends, Long Game is free again.
	if _, err := book(a2, evening.Add(3*h), 3*h, long); err != nil {
		t.Errorf("box free after the first booking ends: %v", err)
	}
	// One hour is less than the 120 minutes Long Game needs at least.
	if _, err := book(a1, evening.Add(-2*h), h, g3, long); !errors.As(err, &rule) {
		t.Errorf("not enough time: got %v", err)
	}
	// Four games are one too many.
	if _, err := book(a1, evening.Add(6*h), 2*h, short, g3, g4, long); !errors.As(err, &rule) {
		t.Errorf("four games: got %v", err)
	}
	// A game taken off the shelf cannot be chosen.
	if _, err := s.SaveGame(ctx, 0, g4, GameInput{Title: "Fourth", Difficulty: 2, MinPlayers: 2, MaxPlayers: 4,
		MinMinutes: 15, MaxMinutes: 20, Copies: 1, Active: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := book(a1, evening.Add(-3*h), 2*h, g4); err == nil {
		t.Error("closed game was booked")
	}
	// The same title twice is refused, whatever the letter case.
	if _, err := s.SaveGame(ctx, 0, 0, GameInput{Title: "long game", Difficulty: 1, MinPlayers: 1, MaxPlayers: 2,
		MinMinutes: 10, MaxMinutes: 20, Copies: 1, Active: true}); !errors.As(err, &rule) {
		t.Errorf("duplicate title: got %v", err)
	}
}

// Staff add time for a party that wants to keep playing; the price grows
// and the table must still be free.
func TestExtendBooking(t *testing.T) {
	withDeposit(t, 20)
	s, pool := testStore(t)
	ctx := context.Background()
	a1 := tableID(t, pool, "A1")
	h := time.Hour

	b, err := s.Book(ctx, Request{TableID: a1, Name: "x", PartySize: 2, Start: evening, End: evening.Add(2 * h)})
	if err != nil {
		t.Fatal(err)
	}
	var rule *RuleError
	// A booking still waiting for its deposit cannot be extended.
	if _, err := s.Extend(ctx, 0, b.ID, h); !errors.As(err, &rule) {
		t.Errorf("pending booking: got %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE bookings SET status = 'checked_in' WHERE id = $1`, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Extend(ctx, 0, b.ID, 20*time.Minute); !errors.As(err, &rule) {
		t.Errorf("20 minutes is not a half-hour step: got %v", err)
	}
	longer, err := s.Extend(ctx, 0, b.ID, h)
	if err != nil {
		t.Fatalf("extend: %v", err)
	}
	if !longer.End.Equal(evening.Add(3*h)) || longer.TotalAmount != b.TotalAmount*3/2 {
		t.Errorf("after extend: end %v total %d (was %d)", longer.End, longer.TotalAmount, b.TotalAmount)
	}
	// Someone else has the table right after, so no more time.
	if _, err := s.Book(ctx, Request{TableID: a1, Name: "y", PartySize: 2, Start: evening.Add(3 * h), End: evening.Add(4 * h)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Extend(ctx, 0, b.ID, 30*time.Minute); !errors.As(err, &rule) {
		t.Errorf("table taken after: got %v", err)
	}
	if longer.Overdue(evening.Add(2*h)) || !longer.Overdue(evening.Add(3*h+time.Minute)) {
		t.Error("overdue should start only after the new end")
	}
}
