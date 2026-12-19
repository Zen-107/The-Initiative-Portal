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

// checkUpcoming refuses a new booking when the account already has
// MaxUpcoming bookings that have not happened yet.
func checkUpcoming(ctx context.Context, q querier, userID int64) error {
	var n int
	err := q.QueryRow(ctx, `
		SELECT count(*) FROM bookings
		WHERE user_id = $1 AND status IN ('pending_payment', 'confirmed') AND upper(period) > now()`,
		userID).Scan(&n)
	if err != nil {
		return fmt.Errorf("count upcoming bookings: %w", err)
	}
	if n >= MaxUpcoming {
		return &RuleError{
			Msg: fmt.Sprintf("an account can have at most %d upcoming bookings", MaxUpcoming),
			Th:  fmt.Sprintf("บัญชีหนึ่งมีการจองที่ยังไม่ถึงเวลาได้ไม่เกิน %d รายการ ยกเลิกรายการที่ไม่ไปแล้ว หรือรอให้รายการเก่าผ่านไปก่อน", MaxUpcoming),
		}
	}
	return nil
}

// WalkIn is a party that comes in without a booking.
type WalkIn struct {
	TableID      int
	Name         string
	PartySize    int
	StudentCount int
	Length       time.Duration
	GameIDs      []int
}

// SeatWalkIn seats a walk-in party at a free table now: the booking starts
// this minute and is marked seated at once. The table must be free for the
// whole length (the exclusion constraint checks the next booking) and the
// shop open until the end.
func (s *PostgresStore) SeatWalkIn(ctx context.Context, staffID int64, in WalkIn) (Booking, error) {
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Name == "" || len([]rune(in.Name)) > 100:
		return Booking{}, &RuleError{Msg: "name must be 1 to 100 characters", Th: "ใส่ชื่อลูกค้า 1 ถึง 100 ตัวอักษร"}
	case in.Length < SlotStep || in.Length > MaxLength || in.Length%SlotStep != 0:
		return Booking{}, &RuleError{Msg: "length must be 30 minutes to 6 hours in half hours", Th: "เลือกเวลาเล่น 30 นาทีถึง 6 ชั่วโมง ทีละครึ่งชั่วโมง"}
	case in.StudentCount < 0 || in.StudentCount > in.PartySize:
		return Booking{}, &RuleError{Msg: "students must be between 0 and the party size", Th: "จำนวนนักศึกษาต้องไม่เกินจำนวนคน"}
	}
	start := time.Now().Truncate(time.Minute)
	end := start.Add(in.Length)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Booking{}, err
	}
	defer tx.Rollback(ctx)

	var rate, studentRate int64
	var minSeats, maxSeats int
	err = tx.QueryRow(ctx, `
		SELECT price_per_person_hour, COALESCE(student_price_per_person_hour, price_per_person_hour), min_seats, max_seats
		FROM game_tables WHERE id = $1 AND is_active FOR NO KEY UPDATE`, in.TableID,
	).Scan(&rate, &studentRate, &minSeats, &maxSeats)
	if errors.Is(err, pgx.ErrNoRows) {
		return Booking{}, ErrTableNotFound
	}
	if err != nil {
		return Booking{}, fmt.Errorf("lock table: %w", err)
	}
	if in.PartySize < minSeats || in.PartySize > maxSeats {
		return Booking{}, ErrPartySize
	}
	if err := checkShopOpen(ctx, tx, start, end); err != nil {
		return Booking{}, err
	}
	games, err := reserveGames(ctx, tx, in.GameIDs, start, end, in.Length, 0)
	if err != nil {
		return Booking{}, err
	}
	total, _ := Price(rate, studentRate, in.PartySize, in.StudentCount, start, end)
	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO bookings (table_id, guest_name, party_size, student_count, period, status, total_amount, deposit_amount)
		VALUES ($1, $2, $3, $4, tstzrange($5, $6, '[)'), 'checked_in', $7, 0)
		RETURNING id`,
		in.TableID, in.Name, in.PartySize, in.StudentCount, start, end, total,
	).Scan(&id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgExclusionViolation {
		return Booking{}, &RuleError{
			Msg: "the table is booked by someone else before that time ends",
			Th:  "โต๊ะนี้มีคนจองไว้ก่อนเวลาที่เลือกจะหมด เลือกเวลาให้สั้นลง หรือใช้โต๊ะอื่น",
		}
	}
	if err != nil {
		return Booking{}, fmt.Errorf("insert walk-in: %w", err)
	}
	for _, g := range games {
		if _, err := tx.Exec(ctx, `INSERT INTO booking_games (booking_id, game_id) VALUES ($1, $2)`, id, g.ID); err != nil {
			return Booking{}, fmt.Errorf("reserve game %d: %w", g.ID, err)
		}
	}
	if err := audit.Write(ctx, tx, staffID, "booking.walk_in", "booking", id, nil,
		map[string]any{"table": in.TableID, "name": in.Name, "party": in.PartySize, "end": end}); err != nil {
		return Booking{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Booking{}, err
	}
	return s.Get(ctx, id)
}

// ClosesAt returns when the shop closes, if it is open at t. After midnight
// it looks at the day before, whose opening may run past midnight.
func (s *PostgresStore) ClosesAt(ctx context.Context, t time.Time) (time.Time, bool) {
	for _, day := range []time.Time{t, t.AddDate(0, 0, -1)} {
		open, close, err := openingOn(ctx, s.pool, day)
		if err == nil && !t.Before(open) && t.Before(close) {
			return close, true
		}
	}
	return time.Time{}, false
}
