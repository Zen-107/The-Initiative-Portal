package booking

import (
	"context"
	"errors"
	"testing"
	"time"
)

// With no deposit (the shop's setting for now) a booking is confirmed at
// once, and one account can hold at most MaxUpcoming bookings.
func TestBookingConfirmedAtOnce(t *testing.T) {
	s, pool := testStore(t)
	ctx := context.Background()
	var userID int64
	var table int
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE email = 'customer@portal.test'`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM game_tables WHERE min_seats <= 2 AND max_seats >= 2 ORDER BY id LIMIT 1`).Scan(&table); err != nil {
		t.Fatal(err)
	}
	evening := time.Now().In(Bangkok).AddDate(0, 0, 7).Truncate(24 * time.Hour)
	evening = time.Date(evening.Year(), evening.Month(), evening.Day(), 18, 0, 0, 0, Bangkok)

	for i := 0; i < MaxUpcoming; i++ {
		day := evening.AddDate(0, 0, i)
		b, err := s.Book(ctx, Request{TableID: table, UserID: userID, PartySize: 2, Start: day, End: day.Add(2 * time.Hour)})
		if err != nil {
			t.Fatalf("booking %d: %v", i+1, err)
		}
		if b.Status != StatusConfirmed || b.DepositAmount != 0 || b.HoldExpiresAt != nil {
			t.Fatalf("booking %d should be confirmed with no deposit or hold: %+v", i+1, b)
		}
	}
	day := evening.AddDate(0, 0, MaxUpcoming)
	_, err := s.Book(ctx, Request{TableID: table, UserID: userID, PartySize: 2, Start: day, End: day.Add(2 * time.Hour)})
	var rule *RuleError
	if !errors.As(err, &rule) {
		t.Fatalf("booking %d: got %v, want the upcoming limit", MaxUpcoming+1, err)
	}
}

// Staff seat a walk-in party at a free table now. It must not run into the
// next booking of that table.
func TestSeatWalkIn(t *testing.T) {
	now := time.Now().In(Bangkok)
	s, pool := testStore(t)
	ctx := context.Background()
	// Open for 24 hours from the start of this hour (or midnight), every
	// day, so the test works at any time of day. A closing time equal to the
	// opening time means the shop closes at that time the next day.
	opens := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, Bangkok)
	if _, err := pool.Exec(ctx, `
		INSERT INTO opening_hours (weekday, opens_at, closes_at)
		SELECT d, $1::time, $1::time FROM generate_series(0, 6) d
		ON CONFLICT (weekday) DO UPDATE SET opens_at = EXCLUDED.opens_at, closes_at = EXCLUDED.closes_at`,
		opens.Format("15:04")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM closures`); err != nil {
		t.Fatal(err)
	}
	var tables []int
	rows, _ := pool.Query(ctx, `SELECT id FROM game_tables WHERE is_active AND min_seats <= 2 AND max_seats >= 2 ORDER BY id LIMIT 2`)
	for rows.Next() {
		var id int
		rows.Scan(&id)
		tables = append(tables, id)
	}
	if len(tables) < 2 {
		t.Fatal("need two tables for two people")
	}

	b, err := s.SeatWalkIn(ctx, 0, WalkIn{TableID: tables[0], Name: "เดินเข้ามา", PartySize: 2, Length: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != StatusCheckedIn || b.UserID != 0 || b.Name != "เดินเข้ามา" || b.End.Sub(b.Start) != time.Hour || b.TotalAmount == 0 {
		t.Fatalf("walk-in should be seated now for an hour with a price: %+v", b)
	}
	if time.Since(b.Start) > time.Minute {
		t.Errorf("walk-in should start now, started %v", b.Start)
	}

	// Someone booked the second table from one hour from now.
	next := now.Truncate(30 * time.Minute).Add(time.Hour)
	if _, err := s.Book(ctx, Request{TableID: tables[1], Name: "จองไว้", PartySize: 2, Start: next, End: next.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	_, err = s.SeatWalkIn(ctx, 0, WalkIn{TableID: tables[1], Name: "ยาวเกิน", PartySize: 2, Length: 2 * time.Hour})
	var rule *RuleError
	if !errors.As(err, &rule) {
		t.Fatalf("walk-in over the next booking: got %v, want a rule error", err)
	}
	if _, err := s.SeatWalkIn(ctx, 0, WalkIn{TableID: tables[1], Name: "สั้นพอ", PartySize: 2, Length: 30 * time.Minute}); err != nil {
		t.Fatalf("30 minutes fits before the next booking: %v", err)
	}
	if _, err := s.SeatWalkIn(ctx, 0, WalkIn{TableID: tables[0], Name: "", PartySize: 2, Length: time.Hour}); !errors.As(err, &rule) {
		t.Errorf("walk-in with no name: got %v, want a rule error", err)
	}
	if _, err := s.SeatWalkIn(ctx, 0, WalkIn{TableID: tables[0], Name: "ซ้อน", PartySize: 2, Length: time.Hour}); err == nil {
		t.Error("a walk-in on a table that is taken now must be refused")
	}
}

// When the shop is open past midnight, a booking just after midnight
// belongs to the night before and is allowed.
func TestBookingAfterMidnight(t *testing.T) {
	s, pool := testStore(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO opening_hours (weekday, opens_at, closes_at)
		SELECT d, '18:00', '02:00' FROM generate_series(0, 6) d
		ON CONFLICT (weekday) DO UPDATE SET opens_at = EXCLUDED.opens_at, closes_at = EXCLUDED.closes_at`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM closures`); err != nil {
		t.Fatal(err)
	}
	var table int
	if err := pool.QueryRow(ctx, `SELECT id FROM game_tables WHERE min_seats <= 2 AND max_seats >= 2 ORDER BY id LIMIT 1`).Scan(&table); err != nil {
		t.Fatal(err)
	}
	d := time.Now().In(Bangkok).AddDate(0, 0, 7)
	midnight := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, Bangkok)
	if _, err := s.Book(ctx, Request{TableID: table, Name: "ดึก", PartySize: 2, Start: midnight.Add(30 * time.Minute), End: midnight.Add(90 * time.Minute)}); err != nil {
		t.Errorf("00:30 to 01:30 with the shop open until 02:00: %v", err)
	}
	if _, err := s.Book(ctx, Request{TableID: table, Name: "ดึกเกิน", PartySize: 2, Start: midnight.Add(time.Hour + 30*time.Minute), End: midnight.Add(3 * time.Hour)}); err == nil {
		t.Error("a booking past 02:00 must be refused")
	}
	if _, err := s.Book(ctx, Request{TableID: table, Name: "เช้า", PartySize: 2, Start: midnight.Add(10 * time.Hour), End: midnight.Add(11 * time.Hour)}); err == nil {
		t.Error("10:00 is outside both nights' hours and must be refused")
	}
}
