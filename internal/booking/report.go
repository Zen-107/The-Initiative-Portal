package booking

import (
	"context"
	"time"
)

// DayReport sums up one day in the shop. Money is in satang.
type DayReport struct {
	Date      string `json:"date"`      // YYYY-MM-DD, Bangkok time
	Collected int64  `json:"collected"` // deposits and balances received that day
	Refunded  int64  `json:"refunded"`  // refunds paid out that day
	Net       int64  `json:"net"`       // Collected - Refunded
	Bookings  int    `json:"bookings"`  // confirmed, checked-in or completed bookings that touch the day
	// BookedHours is table-hours taken by those bookings within the day.
	BookedHours float64 `json:"bookedHours"`
	// OpenTableHours is the day's opening hours times the number of active
	// tables today. Closures are not subtracted.
	OpenTableHours float64 `json:"openTableHours"`
	// Utilization is BookedHours / OpenTableHours, in percent.
	Utilization float64 `json:"utilization"`
}

// Report returns one DayReport for each Bangkok day from 'from' up to but
// not including 'to'.
func (s *PostgresStore) Report(ctx context.Context, from, to time.Time) ([]DayReport, error) {
	from = startOfDay(from)
	to = startOfDay(to)
	var days []DayReport
	byDate := map[string]*DayReport{}
	for d := from; d.Before(to); d = d.AddDate(0, 0, 1) {
		days = append(days, DayReport{Date: d.Format("2006-01-02")})
	}
	for i := range days {
		byDate[days[i].Date] = &days[i]
	}

	rows, err := s.pool.Query(ctx, `
		SELECT to_char(paid_at AT TIME ZONE 'Asia/Bangkok', 'YYYY-MM-DD'),
		       COALESCE(sum(amount) FILTER (WHERE kind <> 'refund'), 0),
		       COALESCE(sum(amount) FILTER (WHERE kind = 'refund'), 0)
		FROM payments
		WHERE status = 'succeeded' AND paid_at >= $1 AND paid_at < $2
		GROUP BY 1`, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var date string
		var in, out int64
		if err := rows.Scan(&date, &in, &out); err != nil {
			return nil, err
		}
		if d := byDate[date]; d != nil {
			d.Collected, d.Refunded, d.Net = in, out, in-out
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var tables int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM game_tables WHERE is_active`).Scan(&tables); err != nil {
		return nil, err
	}
	for i := range days {
		day, _ := time.ParseInLocation("2006-01-02", days[i].Date, Bangkok)
		var hours float64
		if open, close, err := openingOn(ctx, s.pool, day); err == nil {
			hours = close.Sub(open).Hours()
		}
		var booked float64
		var count int
		err := s.pool.QueryRow(ctx, `
			SELECT COALESCE(sum(extract(epoch FROM
			           least(upper(period), $2::timestamptz) - greatest(lower(period), $1::timestamptz))) / 3600, 0),
			       count(*)
			FROM bookings
			WHERE period && tstzrange($1, $2, '[)') AND status IN ('confirmed', 'checked_in', 'completed')`,
			day, day.AddDate(0, 0, 1)).Scan(&booked, &count)
		if err != nil {
			return nil, err
		}
		days[i].Bookings = count
		days[i].BookedHours = booked
		days[i].OpenTableHours = hours * float64(tables)
		if days[i].OpenTableHours > 0 {
			days[i].Utilization = 100 * booked / days[i].OpenTableHours
		}
	}
	return days, nil
}

func startOfDay(t time.Time) time.Time {
	l := t.In(Bangkok)
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, Bangkok)
}
