package booking

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Bangkok is the shop's time zone. Thailand has no daylight saving, so a
// fixed +07:00 is exact and the program does not need the tzdata files,
// which the small Alpine image leaves out.
var Bangkok = time.FixedZone("ICT", 7*60*60)

// Booking rules. They live here, in Go, rather than in the database because
// opening hours can run past midnight and change by weekday, which is
// clearer to write and test as code.
const (
	SlotStep  = 30 * time.Minute    // bookings start and end on the hour or half hour
	MinLength = time.Hour           // shortest booking
	MaxLength = 6 * time.Hour       // longest booking
	BookAhead = 60 * 24 * time.Hour // how far ahead a booking may start
)

// RuleError explains why the shop does not accept a booking. The API sends
// Msg back with status 400. Th, when set, is the same message in Thai for
// the web pages; messages that name a game need it, because the fixed
// translation table cannot know every game's name.
type RuleError struct {
	Msg string
	Th  string
}

func (e *RuleError) Error() string { return e.Msg }

func ruleErr(format string, args ...any) error { return &RuleError{Msg: fmt.Sprintf(format, args...)} }

// checkTime applies the rules that need no database: length, step, and
// how far ahead.
func checkTime(start, end, now time.Time) error {
	length := end.Sub(start)
	switch {
	case !end.After(start):
		return ErrInvalidTime
	case length < MinLength:
		return ruleErr("a booking must be at least %v long", MinLength)
	case length > MaxLength:
		return ruleErr("a booking can be at most %v long", MaxLength)
	case start.Sub(start.Truncate(SlotStep)) != 0 || end.Sub(end.Truncate(SlotStep)) != 0:
		return ruleErr("bookings start and end on the hour or half hour")
	case !start.After(now):
		return ruleErr("that time has already started")
	case start.Sub(now) > BookAhead:
		return ruleErr("bookings open %d days ahead", int(BookAhead.Hours()/24))
	}
	return nil
}

// querier is what both a pool and a transaction can do; the rule checks run
// inside Book's transaction and outside it for the availability search.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// checkShopOpen makes sure [start, end) falls inside one opening period and
// does not touch a closure.
func checkShopOpen(ctx context.Context, q querier, start, end time.Time) error {
	open, close, err := openingOn(ctx, q, start)
	if err != nil || start.Before(open) {
		// After midnight the booking may belong to the night before, when
		// the shop is open past midnight.
		if o, c, err2 := openingOn(ctx, q, start.AddDate(0, 0, -1)); err2 == nil && start.Before(c) {
			open, close, err = o, c, nil
		}
	}
	if err != nil {
		return err
	}
	if start.Before(open) || end.After(close) {
		return ruleErr("the shop is open %s to %s that day", open.Format("15:04"), close.Format("15:04"))
	}

	var reason string
	err = q.QueryRow(ctx, `
		SELECT COALESCE(reason, '') FROM closures
		WHERE period && tstzrange($1, $2, '[)')
		LIMIT 1`, start, end).Scan(&reason)
	if err == nil {
		if reason == "" {
			reason = "closed"
		}
		return ruleErr("the shop is closed then: %s", reason)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read closures: %w", err)
	}
	return nil
}

// openingOn returns when the shop opens and closes on the Bangkok day that
// contains t. A closing time at or before the opening time means the shop
// closes after midnight, on the next day.
func openingOn(ctx context.Context, q querier, t time.Time) (time.Time, time.Time, error) {
	local := t.In(Bangkok)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, Bangkok)

	var opensMin, closesMin int
	err := q.QueryRow(ctx, `
		SELECT extract(epoch FROM opens_at)::int / 60, extract(epoch FROM closes_at)::int / 60
		FROM opening_hours WHERE weekday = $1`, int(day.Weekday()),
	).Scan(&opensMin, &closesMin)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, time.Time{}, ruleErr("the shop is closed on %s", day.Weekday())
	}
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("read opening hours: %w", err)
	}

	open := day.Add(time.Duration(opensMin) * time.Minute)
	close := day.Add(time.Duration(closesMin) * time.Minute) // '24:00' is 1440 minutes: midnight at the end of the day
	if !close.After(open) {
		close = close.Add(24 * time.Hour)
	}
	return open, close, nil
}
