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

// HoldFor is how long a new booking keeps its table while waiting for the deposit.
const HoldFor = 15 * time.Minute

// DepositPercent is the share of the total price paid up front.
const DepositPercent = 20

// pgExclusionViolation is the Postgres error code raised when a row breaks an
// EXCLUDE constraint, here bookings_no_overlap.
const pgExclusionViolation = "23P01"

// Price returns the total and the deposit in satang. Time is counted in whole
// minutes and any fraction of a satang is dropped, so the shop never charges
// more than the posted rate.
func Price(perPersonHour int64, partySize int, start, end time.Time) (total, deposit int64) {
	minutes := int64(end.Sub(start) / time.Minute)
	total = perPersonHour * int64(partySize) * minutes / 60
	deposit = total * DepositPercent / 100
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
	var price int64
	var minSeats, maxSeats int
	err = tx.QueryRow(ctx, `
		SELECT price_per_person_hour, min_seats, max_seats
		FROM game_tables
		WHERE id = $1 AND is_active
		FOR NO KEY UPDATE`,
		req.TableID,
	).Scan(&price, &minSeats, &maxSeats)
	if errors.Is(err, pgx.ErrNoRows) {
		return Booking{}, ErrTableNotFound
	}
	if err != nil {
		return Booking{}, fmt.Errorf("read table %d: %w", req.TableID, err)
	}
	if req.PartySize < minSeats || req.PartySize > maxSeats {
		return Booking{}, ErrPartySize
	}

	total, deposit := Price(price, req.PartySize, req.Start, req.End)
	b := Booking{
		UserID:        req.UserID,
		TableID:       req.TableID,
		Name:          req.Name,
		PartySize:     req.PartySize,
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

	// '[)' means the start is included and the end is not, so a booking that
	// ends at 18:00 does not clash with one that starts at 18:00.
	err = tx.QueryRow(ctx, `
		INSERT INTO bookings
			(table_id, user_id, guest_name, party_size, period, status, hold_expires_at, total_amount, deposit_amount)
		VALUES
			($1, $2, $3, $4, tstzrange($5, $6, '[)'), 'pending_payment', now() + make_interval(secs => $7), $8, $9)
		RETURNING id, status::text`,
		req.TableID, userID, guestName, req.PartySize, req.Start, req.End, HoldFor.Seconds(), total, deposit,
	).Scan(&b.ID, &b.Status)

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgExclusionViolation {
		return Booking{}, ErrConflict
	}
	if err != nil {
		return Booking{}, fmt.Errorf("insert booking: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Booking{}, fmt.Errorf("commit booking: %w", err)
	}
	return b, nil
}

// selectBookings is the shared start of every query that reads bookings.
// The name shown is the guest name, or the account's display name.
const selectBookings = `
	SELECT b.id, b.table_id, COALESCE(b.user_id, 0), COALESCE(b.guest_name, u.display_name), b.party_size,
	       lower(b.period), upper(b.period), b.status::text, b.total_amount, b.deposit_amount
	FROM bookings b
	LEFT JOIN users u ON u.id = b.user_id`

func (s *PostgresStore) query(ctx context.Context, sql string, args ...any) ([]Booking, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Booking, error) {
		var b Booking
		err := row.Scan(&b.ID, &b.TableID, &b.UserID, &b.Name, &b.PartySize,
			&b.Start, &b.End, &b.Status, &b.TotalAmount, &b.DepositAmount)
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
