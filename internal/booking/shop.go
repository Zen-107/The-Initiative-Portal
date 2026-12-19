package booking

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Zen-107/The-Initiative-Portal/internal/audit"
)

// Table is one physical table in the shop. Prices are satang per person per hour.
type Table struct {
	ID           int    `json:"id"`
	Code         string `json:"code"`
	Zone         string `json:"zone"`
	MinSeats     int    `json:"minSeats"`
	MaxSeats     int    `json:"maxSeats"`
	Price        int64  `json:"price"`
	StudentPrice int64  `json:"studentPrice"`
	Active       bool   `json:"active"`
}

// TableSlot is a table as seen by someone looking for a time: whether it is
// free then and whether the party fits.
type TableSlot struct {
	Table
	Free bool `json:"free"`
	Fits bool `json:"fits"`
}

// Hours is one weekday's opening time, as minutes after midnight. Closes
// may be 1440 (midnight at the end of the day) or smaller than Opens when
// the shop stays open past midnight.
type Hours struct {
	Weekday int `json:"weekday"` // 0 Sunday to 6 Saturday
	Opens   int `json:"opens"`
	Closes  int `json:"closes"`
}

// Closure is a period when the whole shop is shut.
type Closure struct {
	ID     int       `json:"id"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Reason string    `json:"reason"`
}

const selectTables = `
	SELECT t.id, t.code, COALESCE(z.name, ''), t.min_seats, t.max_seats, t.price_per_person_hour,
	       COALESCE(t.student_price_per_person_hour, t.price_per_person_hour), t.is_active
	FROM game_tables t LEFT JOIN zones z ON z.id = t.zone_id`

func scanTable(row pgx.CollectableRow) (Table, error) {
	var t Table
	err := row.Scan(&t.ID, &t.Code, &t.Zone, &t.MinSeats, &t.MaxSeats, &t.Price, &t.StudentPrice, &t.Active)
	return t, err
}

// Tables lists the tables, active ones only unless all is true.
func (s *PostgresStore) Tables(ctx context.Context, all bool) ([]Table, error) {
	rows, err := s.pool.Query(ctx, selectTables+` WHERE $1 OR t.is_active ORDER BY t.code`, all)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTable)
}

// Available lists every active table for [start, end) and says which are
// free and which fit partySize. It applies the same time rules as Book, so
// a customer is not shown a slot they cannot book.
func (s *PostgresStore) Available(ctx context.Context, start, end time.Time, partySize int) ([]TableSlot, error) {
	if err := checkTime(start, end, time.Now()); err != nil {
		return nil, err
	}
	if err := checkShopOpen(ctx, s.pool, start, end); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.code, COALESCE(z.name, ''), t.min_seats, t.max_seats, t.price_per_person_hour,
		       COALESCE(t.student_price_per_person_hour, t.price_per_person_hour), t.is_active,
		       NOT EXISTS (
		           SELECT 1 FROM bookings b
		           WHERE b.table_id = t.id
		             AND b.period && tstzrange($1, $2, '[)')
		             AND (b.status IN ('confirmed', 'checked_in')
		                  OR (b.status = 'pending_payment' AND b.hold_expires_at >= now()))
		       )
		FROM game_tables t LEFT JOIN zones z ON z.id = t.zone_id
		WHERE t.is_active
		ORDER BY t.code`, start, end)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TableSlot, error) {
		var ts TableSlot
		err := row.Scan(&ts.ID, &ts.Code, &ts.Zone, &ts.MinSeats, &ts.MaxSeats, &ts.Price, &ts.StudentPrice, &ts.Active, &ts.Free)
		ts.Fits = partySize >= ts.MinSeats && partySize <= ts.MaxSeats
		return ts, err
	})
}

// TableInput is what an admin sets when adding or editing a table.
type TableInput struct {
	Code         string `json:"code"`
	Zone         string `json:"zone"`
	MinSeats     int    `json:"minSeats"`
	MaxSeats     int    `json:"maxSeats"`
	Price        int64  `json:"price"`
	StudentPrice int64  `json:"studentPrice"`
	Active       bool   `json:"active"`
}

func (in TableInput) check() (TableInput, error) {
	in.Code = strings.TrimSpace(in.Code)
	in.Zone = strings.TrimSpace(in.Zone)
	switch {
	case in.Code == "" || len(in.Code) > 20:
		return in, &RuleError{Msg: "table code must be 1 to 20 characters"}
	case in.MinSeats < 1 || in.MaxSeats < in.MinSeats || in.MaxSeats > 50:
		return in, &RuleError{Msg: "seats must be at least 1, and max must not be below min (50 at most)"}
	case in.Price < 0 || in.StudentPrice < 0 || in.StudentPrice > in.Price:
		return in, &RuleError{Msg: "prices must not be negative, and the student price must not be above the normal price"}
	}
	return in, nil
}

// SaveTable adds a table (id 0) or edits one. Prices already agreed on
// existing bookings do not change: each booking stores its own total.
func (s *PostgresStore) SaveTable(ctx context.Context, actorID int64, id int, in TableInput) (Table, error) {
	in, err := in.check()
	if err != nil {
		return Table{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Table{}, err
	}
	defer tx.Rollback(ctx)

	var zoneID *int
	if in.Zone != "" {
		var z int
		err := tx.QueryRow(ctx, `
			INSERT INTO zones (name) VALUES ($1)
			ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
			RETURNING id`, in.Zone).Scan(&z)
		if err != nil {
			return Table{}, err
		}
		zoneID = &z
	}

	var before *Table
	if id != 0 {
		rows, _ := tx.Query(ctx, selectTables+` WHERE t.id = $1 FOR UPDATE OF t`, id)
		old, err := pgx.CollectExactlyOneRow(rows, scanTable)
		if errors.Is(err, pgx.ErrNoRows) {
			return Table{}, ErrTableNotFound
		}
		if err != nil {
			return Table{}, err
		}
		before = &old
		_, err = tx.Exec(ctx, `
			UPDATE game_tables SET code = $2, zone_id = $3, min_seats = $4, max_seats = $5,
			       price_per_person_hour = $6, student_price_per_person_hour = $7, is_active = $8
			WHERE id = $1`,
			id, in.Code, zoneID, in.MinSeats, in.MaxSeats, in.Price, in.StudentPrice, in.Active)
		if err != nil {
			return Table{}, tableErr(err)
		}
	} else {
		err := tx.QueryRow(ctx, `
			INSERT INTO game_tables (code, zone_id, min_seats, max_seats, price_per_person_hour, student_price_per_person_hour, is_active)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
			in.Code, zoneID, in.MinSeats, in.MaxSeats, in.Price, in.StudentPrice, in.Active).Scan(&id)
		if err != nil {
			return Table{}, tableErr(err)
		}
	}

	rows, _ := tx.Query(ctx, selectTables+` WHERE t.id = $1`, id)
	after, err := pgx.CollectExactlyOneRow(rows, scanTable)
	if err != nil {
		return Table{}, err
	}
	action := "table.create"
	if before != nil {
		action = "table.update"
	}
	if err := audit.Write(ctx, tx, actorID, action, "table", int64(id), before, after); err != nil {
		return Table{}, err
	}
	return after, tx.Commit(ctx)
}

func tableErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return &RuleError{Msg: "another table already has this code"}
	}
	return err
}

// OpeningHours returns the hours for each weekday that has any.
func (s *PostgresStore) OpeningHours(ctx context.Context) ([]Hours, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT weekday, extract(epoch FROM opens_at)::int / 60, extract(epoch FROM closes_at)::int / 60
		FROM opening_hours ORDER BY weekday`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Hours, error) {
		var h Hours
		err := row.Scan(&h.Weekday, &h.Opens, &h.Closes)
		return h, err
	})
}

// SetOpeningHours replaces the whole week. A weekday left out is closed.
func (s *PostgresStore) SetOpeningHours(ctx context.Context, actorID int64, week []Hours) error {
	seen := map[int]bool{}
	for _, h := range week {
		if h.Weekday < 0 || h.Weekday > 6 || seen[h.Weekday] {
			return &RuleError{Msg: "each weekday (0 to 6) may appear once"}
		}
		seen[h.Weekday] = true
		if h.Opens < 0 || h.Opens >= 1440 || h.Closes < 0 || h.Closes > 1440 || h.Opens%30 != 0 || h.Closes%30 != 0 {
			return &RuleError{Msg: "times must be on the hour or half hour, between 00:00 and 24:00"}
		}
		if h.Opens == h.Closes {
			return &RuleError{Msg: "opening and closing time must differ"}
		}
	}
	before, err := s.OpeningHours(ctx)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM opening_hours`); err != nil {
		return err
	}
	for _, h := range week {
		_, err := tx.Exec(ctx, `
			INSERT INTO opening_hours (weekday, opens_at, closes_at)
			VALUES ($1, make_interval(mins => $2)::time, CASE WHEN $3 = 1440 THEN '24:00'::time ELSE make_interval(mins => $3)::time END)`,
			h.Weekday, h.Opens, h.Closes)
		if err != nil {
			return fmt.Errorf("save hours: %w", err)
		}
	}
	if err := audit.Write(ctx, tx, actorID, "shop.set_hours", "shop", 0, before, week); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Closures lists closures that have not ended yet, soonest first.
func (s *PostgresStore) Closures(ctx context.Context) ([]Closure, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, lower(period), upper(period), COALESCE(reason, '')
		FROM closures WHERE upper(period) > now() ORDER BY lower(period)`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Closure, error) {
		var c Closure
		err := row.Scan(&c.ID, &c.Start, &c.End, &c.Reason)
		return c, err
	})
}

// AddClosure shuts the shop for [start, end). Bookings already made in that
// time are not cancelled automatically; staff see them on the timeline and
// contact the customers.
func (s *PostgresStore) AddClosure(ctx context.Context, actorID int64, start, end time.Time, reason string) (Closure, error) {
	if !end.After(start) {
		return Closure{}, ErrInvalidTime
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Closure{}, err
	}
	defer tx.Rollback(ctx)
	c := Closure{Start: start, End: end, Reason: strings.TrimSpace(reason)}
	err = tx.QueryRow(ctx, `
		INSERT INTO closures (period, reason, created_by) VALUES (tstzrange($1, $2, '[)'), NULLIF($3, ''), NULLIF($4, 0))
		RETURNING id`, start, end, c.Reason, actorID).Scan(&c.ID)
	if err != nil {
		return Closure{}, err
	}
	if err := audit.Write(ctx, tx, actorID, "shop.add_closure", "closure", int64(c.ID), nil, c); err != nil {
		return Closure{}, err
	}
	return c, tx.Commit(ctx)
}

// RemoveClosure reopens the shop for a closure's period.
func (s *PostgresStore) RemoveClosure(ctx context.Context, actorID int64, id int) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM closures WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return &RuleError{Msg: "no such closure"}
	}
	if err := audit.Write(ctx, tx, actorID, "shop.remove_closure", "closure", int64(id), nil, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
