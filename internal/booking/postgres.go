package booking

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// HoldFor is how long a new booking keeps its table while waiting for the
// deposit, when a deposit is asked for.
const HoldFor = 15 * time.Minute

// DepositPercent is the share of the total price paid up front. It is 0 for
// now: customers book from anywhere and pay at the shop, so a booking is
// confirmed at once. The online payment code (internal/payment) stays ready:
// set this above 0 and new bookings wait for the deposit again, holding the
// table for HoldFor. It is a variable only so tests can turn the deposit on;
// change it here, not at run time.
var DepositPercent = 0

// MaxUpcoming is how many bookings one account may have waiting at once.
// With no deposit, this is what stops one account from taking every table
// and never coming.
const MaxUpcoming = 3

// pgExclusionViolation is the Postgres error code raised when a row breaks an
// EXCLUDE constraint, here bookings_no_overlap.
const pgExclusionViolation = "23P01"

// Price returns the total and the deposit in satang. students of the party
// pay studentRate, the rest pay rate, both per person per hour. Time is
// counted in whole minutes and any fraction of a satang is dropped, so the
// shop never charges more than the posted rate.
func Price(rate, studentRate int64, partySize, students int, start, end time.Time) (total, deposit int64) {
	minutes := int64(end.Sub(start) / time.Minute)
	perHour := rate*int64(partySize-students) + studentRate*int64(students)
	total = perHour * minutes / 60
	deposit = total * int64(DepositPercent) / 100
	return total, deposit
}

// PostgresStore keeps bookings in PostgreSQL.
//
// Two rules work together:
//
//   - The exclusion constraint bookings_no_overlap is what guarantees no
//     double booking. An overlapping insert fails with error 23P01, which
//     becomes ErrConflict. It holds across any number of server processes,
//     which a Go mutex cannot promise.
//   - Book also locks the table's row in game_tables for the length of its
//     transaction, so bookings for the same table go one at a time. Without
//     this, many inserts at once each wait for the others' uncommitted rows
//     inside the constraint check, and two of them can wait on each other
//     forever; Postgres then kills one with "deadlock detected" (40P01) and
//     the customer sees a 500 instead of a 409. Bookings for different
//     tables do not wait for each other.
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (s *PostgresStore) Book(ctx context.Context, req Request) (Booking, error) {
	if err := req.check(); err != nil {
		return Booking{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Booking{}, err
	}
	defer tx.Rollback(ctx) // does nothing once Commit has succeeded

	// FOR NO KEY UPDATE queues other bookers of this table behind us until
	// we commit. It is the weakest lock that does that: it still lets other
	// transactions read the row and insert rows whose foreign key points at
	// it, which FOR UPDATE would block.
	var price, studentPrice int64
	var minSeats, maxSeats int
	err = tx.QueryRow(ctx, `
		SELECT price_per_person_hour, COALESCE(student_price_per_person_hour, price_per_person_hour),
		       min_seats, max_seats
		FROM game_tables
		WHERE id = $1 AND is_active
		FOR NO KEY UPDATE`,
		req.TableID,
	).Scan(&price, &studentPrice, &minSeats, &maxSeats)
	if errors.Is(err, pgx.ErrNoRows) {
		return Booking{}, ErrTableNotFound
	}
	if err != nil {
		return Booking{}, fmt.Errorf("read table %d: %w", req.TableID, err)
	}
	if req.PartySize < minSeats || req.PartySize > maxSeats {
		return Booking{}, ErrPartySize
	}
	if err := checkTime(req.Start, req.End, time.Now()); err != nil {
		return Booking{}, err
	}
	if err := checkShopOpen(ctx, tx, req.Start, req.End); err != nil {
		return Booking{}, err
	}
	if req.UserID != 0 {
		if err := checkUpcoming(ctx, tx, req.UserID); err != nil {
			return Booking{}, err
		}
	}

	// Holds that ran out still sit in the exclusion constraint until the
	// background job marks them expired. Expire this table's now, while we
	// hold its lock, so a customer is never refused because of a dead hold.
	if _, err := tx.Exec(ctx, expireHoldsSQL+` AND table_id = $1`+expireHoldsAudit, req.TableID); err != nil {
		return Booking{}, fmt.Errorf("expire old holds: %w", err)
	}

	games, err := reserveGames(ctx, tx, req.GameIDs, req.Start, req.End, req.End.Sub(req.Start), 0)
	if err != nil {
		return Booking{}, err
	}

	total, deposit := Price(price, studentPrice, req.PartySize, req.StudentCount, req.Start, req.End)
	b := Booking{
		UserID:        req.UserID,
		TableID:       req.TableID,
		Name:          req.Name,
		PartySize:     req.PartySize,
		StudentCount:  req.StudentCount,
		Start:         req.Start,
		End:           req.End,
		TotalAmount:   total,
		DepositAmount: deposit,
	}

	// A booking belongs to an account or, for walk-ins, carries a guest name;
	// the table's CHECK constraint insists on at least one.
	var userID, guestName any
	if req.UserID != 0 {
		userID = req.UserID
	} else {
		guestName = req.Name
	}

	// With no deposit to pay the booking is confirmed at once; otherwise it
	// holds the table for HoldFor while the customer pays.
	status, hold := StatusConfirmed, any(nil)
	if deposit > 0 {
		status, hold = StatusPendingPayment, time.Now().Add(HoldFor)
	}

	// '[)' means the start is included and the end is not, so a booking that
	// ends at 18:00 does not clash with one that starts at 18:00.
	err = tx.QueryRow(ctx, `
		INSERT INTO bookings
			(table_id, user_id, guest_name, party_size, student_count, period, status, hold_expires_at, total_amount, deposit_amount)
		VALUES
			($1, $2, $3, $4, $5, tstzrange($6, $7, '[)'), $8, $9, $10, $11)
		RETURNING id, status::text, hold_expires_at, created_at`,
		req.TableID, userID, guestName, req.PartySize, req.StudentCount, req.Start, req.End, status, hold, total, deposit,
	).Scan(&b.ID, &b.Status, &b.HoldExpiresAt, &b.CreatedAt)

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgExclusionViolation {
		return Booking{}, ErrConflict
	}
	if err != nil {
		return Booking{}, fmt.Errorf("insert booking: %w", err)
	}
	for _, g := range games {
		if _, err := tx.Exec(ctx, `INSERT INTO booking_games (booking_id, game_id) VALUES ($1, $2)`, b.ID, g.ID); err != nil {
			return Booking{}, fmt.Errorf("reserve game %d: %w", g.ID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Booking{}, fmt.Errorf("commit booking: %w", err)
	}
	// Read it back for the fields the database fills in, such as the
	// account's display name and the table code.
	if full, err := s.Get(ctx, b.ID); err == nil {
		return full, nil
	}
	return b, nil
}

// selectBookings is the shared start of every query that reads bookings.
// The name shown is the guest name, or the account's display name.
const selectBookings = `
	SELECT b.id, b.table_id, t.code, COALESCE(b.user_id, 0), COALESCE(b.guest_name, u.display_name), b.party_size,
	       b.student_count, lower(b.period), upper(b.period), b.status::text, b.hold_expires_at,
	       b.total_amount, b.deposit_amount, b.created_at,
	       COALESCE((SELECT sum(CASE WHEN p.kind = 'refund' THEN -p.amount ELSE p.amount END)
	                 FROM payments p WHERE p.booking_id = b.id AND p.status = 'succeeded'), 0)
	FROM bookings b
	JOIN game_tables t ON t.id = b.table_id
	LEFT JOIN users u ON u.id = b.user_id`

func (s *PostgresStore) query(ctx context.Context, sql string, args ...any) ([]Booking, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Booking, error) {
		var b Booking
		err := row.Scan(&b.ID, &b.TableID, &b.TableCode, &b.UserID, &b.Name, &b.PartySize,
			&b.StudentCount, &b.Start, &b.End, &b.Status, &b.HoldExpiresAt,
			&b.TotalAmount, &b.DepositAmount, &b.CreatedAt, &b.PaidAmount)
		return b, err
	})
	if list == nil {
		list = []Booking{} // encode as [] rather than null
	}
	return list, err
}

// List returns the bookings that still hold the table (not cancelled,
// expired or finished), earliest first.
func (s *PostgresStore) List(ctx context.Context, tableID int) ([]Booking, error) {
	list, err := s.query(ctx, selectBookings+`
		WHERE b.table_id = $1
		  AND b.status IN ('pending_payment', 'confirmed', 'checked_in')
		ORDER BY lower(b.period)`,
		tableID,
	)
	if err != nil {
		return nil, fmt.Errorf("list bookings for table %d: %w", tableID, err)
	}
	return list, nil
}

// ListByUser returns every booking a customer has made, in any status,
// latest first.
func (s *PostgresStore) ListByUser(ctx context.Context, userID int64) ([]Booking, error) {
	list, err := s.query(ctx, selectBookings+`
		WHERE b.user_id = $1
		ORDER BY lower(b.period) DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list bookings for user %d: %w", userID, err)
	}
	return list, nil
}

// expireHoldsSQL marks unpaid bookings whose hold has run out as expired
// and logs each one as done by the system. Callers may add conditions
// between the two parts.
const expireHoldsSQL = `
	WITH expired AS (
		UPDATE bookings SET status = 'expired', updated_at = now()
		WHERE status = 'pending_payment' AND hold_expires_at < now()`
const expireHoldsAudit = `
		RETURNING id
	)
	INSERT INTO audit_logs (action, entity, entity_id, after)
	SELECT 'booking.expire', 'booking', id, '{"status":"expired"}' FROM expired`

// Pool gives read access to the database for reports that span packages.
func (s *PostgresStore) Pool() *pgxpool.Pool { return s.pool }

// ExpireHolds releases every table whose hold ran out. It is safe to run
// from many servers at once: a booking can only be expired once.
func (s *PostgresStore) ExpireHolds(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, expireHoldsSQL+expireHoldsAudit)
	if err != nil {
		return 0, fmt.Errorf("expire holds: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RunExpiry calls ExpireHolds every interval until ctx is cancelled.
func (s *PostgresStore) RunExpiry(ctx context.Context, every time.Duration, logf func(string, ...any)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := s.ExpireHolds(ctx)
			if err != nil && ctx.Err() == nil {
				logf("expire holds: %v", err)
			} else if n > 0 {
				logf("released %d unpaid bookings", n)
			}
		}
	}
}

// Get returns one booking.
func (s *PostgresStore) Get(ctx context.Context, id int64) (Booking, error) {
	list, err := s.query(ctx, selectBookings+` WHERE b.id = $1`, id)
	if err != nil {
		return Booking{}, fmt.Errorf("get booking %d: %w", id, err)
	}
	if len(list) == 0 {
		return Booking{}, ErrNotFound
	}
	return list[0], nil
}

// ListBetween returns every booking that overlaps [from, to), for the staff
// timeline, earliest first.
func (s *PostgresStore) ListBetween(ctx context.Context, from, to time.Time) ([]Booking, error) {
	list, err := s.query(ctx, selectBookings+`
		WHERE b.period && tstzrange($1, $2, '[)')
		ORDER BY t.code, lower(b.period)`, from, to)
	if err != nil {
		return nil, fmt.Errorf("list bookings: %w", err)
	}
	return list, nil
}
