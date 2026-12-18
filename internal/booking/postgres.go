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
// It never locks anything itself. Two requests for the same table and time
// can both read the table and both try to insert; the exclusion constraint
// bookings_no_overlap lets exactly one insert succeed and fails the other
// with error 23P01, which becomes ErrConflict. That holds across any number
// of server processes, which a Go mutex cannot promise.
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

	var price int64
	var minSeats, maxSeats int
	err := s.pool.QueryRow(ctx, `
		SELECT price_per_person_hour, min_seats, max_seats
		FROM game_tables
		WHERE id = $1 AND is_active`,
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
		TableID:       req.TableID,
		Name:          req.Name,
		PartySize:     req.PartySize,
		Start:         req.Start,
		End:           req.End,
		TotalAmount:   total,
		DepositAmount: deposit,
	}

	// '[)' means the start is included and the end is not, so a booking that
	// ends at 18:00 does not clash with one that starts at 18:00.
	err = s.pool.QueryRow(ctx, `
		INSERT INTO bookings
			(table_id, guest_name, party_size, period, status, hold_expires_at, total_amount, deposit_amount)
		VALUES
			($1, $2, $3, tstzrange($4, $5, '[)'), 'pending_payment', now() + make_interval(secs => $6), $7, $8)
		RETURNING id, status::text`,
		req.TableID, req.Name, req.PartySize, req.Start, req.End, HoldFor.Seconds(), total, deposit,
	).Scan(&b.ID, &b.Status)

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgExclusionViolation {
		return Booking{}, ErrConflict
	}
	if err != nil {
		return Booking{}, fmt.Errorf("insert booking: %w", err)
	}
	return b, nil
}

// List returns the bookings that still hold the table (not cancelled,
// expired or finished), earliest first.
func (s *PostgresStore) List(ctx context.Context, tableID int) ([]Booking, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT b.id, b.table_id, COALESCE(b.guest_name, u.display_name), b.party_size,
		       lower(b.period), upper(b.period), b.status::text, b.total_amount, b.deposit_amount
		FROM bookings b
		LEFT JOIN users u ON u.id = b.user_id
		WHERE b.table_id = $1
		  AND b.status IN ('pending_payment', 'confirmed', 'checked_in')
		ORDER BY lower(b.period)`,
		tableID,
	)
	if err != nil {
		return nil, fmt.Errorf("list bookings for table %d: %w", tableID, err)
	}

	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Booking, error) {
		var b Booking
		err := row.Scan(&b.ID, &b.TableID, &b.Name, &b.PartySize,
			&b.Start, &b.End, &b.Status, &b.TotalAmount, &b.DepositAmount)
		return b, err
	})
	if err != nil {
		return nil, fmt.Errorf("read bookings for table %d: %w", tableID, err)
	}
	if list == nil {
		list = []Booking{} // encode as [] rather than null
	}
	return list, nil
}
