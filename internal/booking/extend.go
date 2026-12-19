package booking

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Zen-107/The-Initiative-Portal/internal/audit"
)

// MaxExtend is the most time staff can add in one go.
const MaxExtend = 3 * time.Hour

// Overdue reports whether the party is still marked as seated after their
// time ended: staff should extend the booking or mark them as gone.
func (b Booking) Overdue(now time.Time) bool {
	return b.Status == StatusCheckedIn && now.After(b.End)
}

// Extend adds time to the end of a booking that is confirmed or seated,
// for a party that wants to keep playing. The table must be free for the
// extra time, the shop open, and the reserved games free too. The extra
// time costs the table's current price and is added to the total; the
// deposit stays as it was.
func (s *PostgresStore) Extend(ctx context.Context, actorID, id int64, add time.Duration) (Booking, error) {
	if add <= 0 || add > MaxExtend || add%SlotStep != 0 {
		return Booking{}, &RuleError{
			Msg: "extend by 30 minutes to 3 hours, in steps of 30 minutes",
			Th:  "เพิ่มเวลาได้ครั้งละ 30 นาทีถึง 3 ชั่วโมง ทีละครึ่งชั่วโมง",
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Booking{}, err
	}
	defer tx.Rollback(ctx)

	// Lock the table before the booking, the same order Book uses, so the
	// two can never wait on each other.
	var tableID int
	err = tx.QueryRow(ctx, `SELECT table_id FROM bookings WHERE id = $1`, id).Scan(&tableID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Booking{}, ErrNotFound
	}
	if err != nil {
		return Booking{}, err
	}
	var rate, studentRate int64
	err = tx.QueryRow(ctx, `
		SELECT price_per_person_hour, COALESCE(student_price_per_person_hour, price_per_person_hour)
		FROM game_tables WHERE id = $1 FOR NO KEY UPDATE`, tableID).Scan(&rate, &studentRate)
	if err != nil {
		return Booking{}, fmt.Errorf("lock table: %w", err)
	}

	var (
		status          string
		start, end      time.Time
		party, students int
		total           int64
	)
	err = tx.QueryRow(ctx, `
		SELECT status::text, lower(period), upper(period), party_size, student_count, total_amount
		FROM bookings WHERE id = $1 FOR UPDATE`, id).Scan(&status, &start, &end, &party, &students, &total)
	if err != nil {
		return Booking{}, err
	}
	if status != StatusConfirmed && status != StatusCheckedIn {
		return Booking{}, &RuleError{
			Msg: "only a confirmed or seated booking can be extended",
			Th:  "เพิ่มเวลาได้เฉพาะการจองที่ยืนยันแล้วหรือลูกค้านั่งอยู่",
		}
	}
	newEnd := end.Add(add)
	if err := checkShopOpen(ctx, tx, start, newEnd); err != nil {
		return Booking{}, err
	}

	var gameIDs []int
	rows, err := tx.Query(ctx, `SELECT game_id FROM booking_games WHERE booking_id = $1`, id)
	if err != nil {
		return Booking{}, err
	}
	if gameIDs, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		return Booking{}, err
	}
	if _, err := reserveGames(ctx, tx, gameIDs, start, newEnd, newEnd.Sub(start), id); err != nil {
		return Booking{}, err
	}

	extra, _ := Price(rate, studentRate, party, students, end, newEnd)
	_, err = tx.Exec(ctx, `
		UPDATE bookings SET period = tstzrange(lower(period), $2, '[)'), total_amount = total_amount + $3
		WHERE id = $1`, id, newEnd, extra)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgExclusionViolation {
		return Booking{}, &RuleError{
			Msg: "the table is booked by someone else right after; it cannot be extended that long",
			Th:  "มีคนจองโต๊ะนี้ต่อจากนี้แล้ว เพิ่มเวลานานขนาดนั้นไม่ได้ ลองเพิ่มน้อยลงหรือย้ายโต๊ะ",
		}
	}
	if err != nil {
		return Booking{}, fmt.Errorf("extend booking: %w", err)
	}
	if err := audit.Write(ctx, tx, actorID, "booking.extend", "booking", id,
		map[string]any{"end": end, "total": total},
		map[string]any{"end": newEnd, "total": total + extra}); err != nil {
		return Booking{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Booking{}, err
	}
	return s.Get(ctx, id)
}
