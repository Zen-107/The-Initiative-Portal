package payment

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Zen-107/The-Initiative-Portal/internal/audit"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
)

// RefundNoticeBefore is how long before the start a customer may cancel and
// still get their deposit back.
const RefundNoticeBefore = 24 * time.Hour

var (
	ErrNotYours    = errors.New("this booking belongs to someone else")
	ErrHoldExpired = errors.New("the table was held for 15 minutes and that time has passed; please book again")
	ErrNotFound    = errors.New("payment not found")
)

// StateError means the booking or payment is not in a state that allows
// the action, e.g. paying a deposit on a cancelled booking.
type StateError struct{ Msg string }

func (e *StateError) Error() string { return e.Msg }

// Actor is who asks for an action.
type Actor struct {
	ID    int64
	Staff bool
}

type Payment struct {
	ID          int64      `json:"id"`
	BookingID   int64      `json:"bookingId"`
	Kind        string     `json:"kind"`   // deposit, balance, refund
	Method      string     `json:"method"` // promptpay, card, cash
	Amount      int64      `json:"amount"` // satang
	Status      string     `json:"status"` // pending, succeeded, failed, cancelled
	Provider    string     `json:"provider,omitempty"`
	ProviderRef string     `json:"providerRef,omitempty"`
	RefundOf    int64      `json:"refundOf,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	PaidAt      *time.Time `json:"paidAt,omitempty"`
	// Instructions is only filled when a charge has just been made.
	Instructions string `json:"instructions,omitempty"`
}

type Service struct {
	pool     *pgxpool.Pool
	provider Provider
}

func NewService(pool *pgxpool.Pool, p Provider) *Service {
	return &Service{pool: pool, provider: p}
}

func (s *Service) Provider() Provider { return s.provider }

const selectPayments = `
	SELECT id, booking_id, kind::text, method::text, amount, status::text,
	       COALESCE(provider, ''), COALESCE(provider_ref, ''), COALESCE(refund_of, 0), created_at, paid_at
	FROM payments`

func scanPayment(row pgx.CollectableRow) (Payment, error) {
	var p Payment
	err := row.Scan(&p.ID, &p.BookingID, &p.Kind, &p.Method, &p.Amount, &p.Status,
		&p.Provider, &p.ProviderRef, &p.RefundOf, &p.CreatedAt, &p.PaidAt)
	return p, err
}

// Get returns one payment.
func (s *Service) Get(ctx context.Context, id int64) (Payment, error) {
	rows, _ := s.pool.Query(ctx, selectPayments+` WHERE id = $1`, id)
	p, err := pgx.CollectExactlyOneRow(rows, scanPayment)
	if errors.Is(err, pgx.ErrNoRows) {
		return Payment{}, ErrNotFound
	}
	return p, err
}

// ForBooking lists a booking's payments, oldest first.
func (s *Service) ForBooking(ctx context.Context, bookingID int64) ([]Payment, error) {
	rows, err := s.pool.Query(ctx, selectPayments+` WHERE booking_id = $1 ORDER BY id`, bookingID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanPayment)
}

// Unfinished lists refunds that still need a person: cash to hand back at
// the counter, or provider refunds that failed and should be retried.
func (s *Service) Unfinished(ctx context.Context) ([]Payment, error) {
	rows, err := s.pool.Query(ctx, selectPayments+`
		WHERE kind = 'refund' AND status IN ('pending', 'failed') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanPayment)
}

type lockedBooking struct {
	id      int64
	userID  *int64
	tableID int
	status  string
	start   time.Time
	holdExp *time.Time
	deposit int64
	total   int64
	netPaid int64
}

// lockBooking reads a booking and locks it until tx ends, so two staff
// members pressing buttons at once are handled one after the other.
func lockBooking(ctx context.Context, tx pgx.Tx, id int64) (lockedBooking, error) {
	var b lockedBooking
	err := tx.QueryRow(ctx, `
		SELECT id, user_id, table_id, status::text, lower(period), hold_expires_at, deposit_amount, total_amount
		FROM bookings WHERE id = $1 FOR UPDATE`, id,
	).Scan(&b.id, &b.userID, &b.tableID, &b.status, &b.start, &b.holdExp, &b.deposit, &b.total)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, booking.ErrNotFound
	}
	if err != nil {
		return b, err
	}
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(sum(CASE WHEN kind = 'refund' THEN -amount ELSE amount END), 0)
		FROM payments WHERE booking_id = $1 AND status = 'succeeded'`, id).Scan(&b.netPaid)
	return b, err
}

func (b lockedBooking) ownedBy(a Actor) bool {
	return a.Staff || (b.userID != nil && *b.userID == a.ID)
}

func setStatus(ctx context.Context, tx pgx.Tx, actorID, id int64, from, to string) error {
	if _, err := tx.Exec(ctx, `UPDATE bookings SET status = $2, updated_at = now() WHERE id = $1`, id, to); err != nil {
		return err
	}
	return audit.Write(ctx, tx, actorID, "booking."+to, "booking", id,
		map[string]string{"status": from}, map[string]string{"status": to})
}

// StartDeposit asks the provider to collect the deposit. key comes from
// the page that shows the pay button: pressing it twice, or retrying after
// a dropped connection, reuses the same payment instead of charging twice.
func (s *Service) StartDeposit(ctx context.Context, a Actor, bookingID int64, key string) (Payment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Payment{}, err
	}
	defer tx.Rollback(ctx)

	b, err := lockBooking(ctx, tx, bookingID)
	if err != nil {
		return Payment{}, err
	}
	if !b.ownedBy(a) {
		return Payment{}, ErrNotYours
	}

	// Same key again: hand back the payment already made.
	rows, _ := tx.Query(ctx, selectPayments+` WHERE idempotency_key = $1`, key)
	if old, err := pgx.CollectExactlyOneRow(rows, scanPayment); err == nil {
		if old.BookingID != bookingID {
			return Payment{}, &StateError{"this payment key belongs to another booking"}
		}
		tx.Rollback(ctx)
		return s.withInstructions(ctx, old, key)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return Payment{}, err
	}

	if b.status != booking.StatusPendingPayment {
		return Payment{}, &StateError{"this booking is not waiting for a deposit"}
	}
	if b.holdExp != nil && time.Now().After(*b.holdExp) {
		return Payment{}, ErrHoldExpired
	}

	rows, _ = tx.Query(ctx, `
		INSERT INTO payments (booking_id, kind, method, amount, status, provider, idempotency_key)
		VALUES ($1, 'deposit', 'promptpay', $2, 'pending', $3, $4)
		RETURNING `+paymentColumns, bookingID, b.deposit, s.provider.Name(), key)
	p, err := pgx.CollectExactlyOneRow(rows, scanPayment)
	if err != nil {
		return Payment{}, fmt.Errorf("insert payment: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Payment{}, err
	}
	// The provider is called after the commit: a slow provider must not
	// keep the booking row locked.
	return s.withInstructions(ctx, p, key)
}

const paymentColumns = `id, booking_id, kind::text, method::text, amount, status::text,
	COALESCE(provider, ''), COALESCE(provider_ref, ''), COALESCE(refund_of, 0), created_at, paid_at`

// withInstructions (re)creates the provider charge for p. The provider
// treats the same key as the same charge, so this is safe to repeat.
func (s *Service) withInstructions(ctx context.Context, p Payment, key string) (Payment, error) {
	if p.Status != "pending" {
		return p, nil
	}
	c, err := s.provider.CreateCharge(ctx, p.Amount, fmt.Sprintf("Deposit for booking %d", p.BookingID), key)
	if err != nil {
		s.pool.Exec(ctx, `UPDATE payments SET status = 'failed' WHERE id = $1 AND status = 'pending'`, p.ID)
		return Payment{}, fmt.Errorf("create charge: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE payments SET provider_ref = $2 WHERE id = $1`, p.ID, c.Ref); err != nil {
		return Payment{}, err
	}
	p.ProviderRef = c.Ref
	p.Instructions = c.Instructions
	return p, nil
}

// HandleEvent applies a webhook. The provider may send the same event more
// than once; payment_events' unique key makes every repeat a no-op.
func (s *Service) HandleEvent(ctx context.Context, ev Event, payload []byte) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if payload == nil {
		payload = []byte(`{}`)
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO payment_events (provider, event_id, payload) VALUES ($1, $2, $3)
		ON CONFLICT (provider, event_id) DO NOTHING`, s.provider.Name(), ev.ID, payload)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil // seen before
	}
	markDone := func() error {
		_, err := tx.Exec(ctx, `UPDATE payment_events SET processed_at = now() WHERE provider = $1 AND event_id = $2`,
			s.provider.Name(), ev.ID)
		return err
	}

	rows, _ := tx.Query(ctx, selectPayments+` WHERE provider = $1 AND provider_ref = $2 FOR UPDATE`,
		s.provider.Name(), ev.ChargeRef)
	p, err := pgx.CollectExactlyOneRow(rows, scanPayment)
	if errors.Is(err, pgx.ErrNoRows) {
		log.Printf("webhook %s: no payment with charge %s", ev.ID, ev.ChargeRef)
		if err := markDone(); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	if p.Status != "pending" {
		if err := markDone(); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if !ev.Succeeded {
		if _, err := tx.Exec(ctx, `UPDATE payments SET status = 'failed' WHERE id = $1`, p.ID); err != nil {
			return err
		}
		if err := markDone(); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	if _, err := tx.Exec(ctx, `UPDATE payments SET status = 'succeeded', paid_at = now() WHERE id = $1`, p.ID); err != nil {
		return err
	}
	needsRefund, err := confirmAfterDeposit(ctx, tx, p.BookingID)
	if err != nil {
		return err
	}
	if err := markDone(); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if needsRefund {
		p.Status = "succeeded"
		_, err := s.refund(ctx, Actor{}, p, p.Amount)
		return err
	}
	return nil
}

// confirmAfterDeposit confirms a booking whose deposit just arrived. It
// reports true when the money must go back instead: the booking was
// cancelled, already paid, or its hold expired and someone else has since
// taken the table.
func confirmAfterDeposit(ctx context.Context, tx pgx.Tx, bookingID int64) (bool, error) {
	// Lock the table first, like Book does, so this cannot deadlock with a
	// booking being made for the same table.
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM game_tables WHERE id = (SELECT table_id FROM bookings WHERE id = $1) FOR NO KEY UPDATE`,
		bookingID); err != nil {
		return false, err
	}
	b, err := lockBooking(ctx, tx, bookingID)
	if err != nil {
		return false, err
	}
	switch b.status {
	case booking.StatusPendingPayment:
		if _, err := tx.Exec(ctx, `UPDATE bookings SET hold_expires_at = NULL WHERE id = $1`, b.id); err != nil {
			return false, err
		}
		return false, setStatus(ctx, tx, 0, b.id, b.status, booking.StatusConfirmed)
	case booking.StatusExpired:
		// Paid a little late. Keep the booking if the table is still free;
		// the exclusion constraint decides, inside a savepoint so a clash
		// does not spoil the rest of the transaction.
		sp, err := tx.Begin(ctx)
		if err != nil {
			return false, err
		}
		_, err = sp.Exec(ctx, `UPDATE bookings SET status = 'confirmed', hold_expires_at = NULL, updated_at = now() WHERE id = $1`, b.id)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23P01" {
			sp.Rollback(ctx)
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if err := sp.Commit(ctx); err != nil {
			return false, err
		}
		return false, audit.Write(ctx, tx, 0, "booking.confirmed", "booking", b.id,
			map[string]string{"status": b.status}, map[string]string{"status": "confirmed", "note": "paid after the hold expired"})
	default:
		return true, nil
	}
}

// RecordCash saves money taken at the counter. A deposit confirms a
// booking that was waiting for one.
func (s *Service) RecordCash(ctx context.Context, staffID, bookingID int64, kind string, amount int64, key string) (Payment, error) {
	if kind != "deposit" && kind != "balance" {
		return Payment{}, &StateError{"kind must be deposit or balance"}
	}
	if amount <= 0 {
		return Payment{}, &StateError{"amount must be more than 0"}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Payment{}, err
	}
	defer tx.Rollback(ctx)

	rows, _ := tx.Query(ctx, selectPayments+` WHERE idempotency_key = $1`, key)
	if old, err := pgx.CollectExactlyOneRow(rows, scanPayment); err == nil {
		return old, nil // the same form sent twice
	}

	if kind == "deposit" {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM game_tables WHERE id = (SELECT table_id FROM bookings WHERE id = $1) FOR NO KEY UPDATE`, bookingID); err != nil {
			return Payment{}, err
		}
	}
	b, err := lockBooking(ctx, tx, bookingID)
	if err != nil {
		return Payment{}, err
	}
	switch {
	case kind == "deposit" && b.status != booking.StatusPendingPayment:
		return Payment{}, &StateError{"a deposit is only taken while the booking waits for one"}
	case kind == "balance" && b.status != booking.StatusConfirmed && b.status != booking.StatusCheckedIn:
		return Payment{}, &StateError{"the rest is paid once the booking is confirmed or the customer has arrived"}
	case b.netPaid+amount > b.total:
		return Payment{}, &StateError{fmt.Sprintf("that is more than the %d satang still owed", b.total-b.netPaid)}
	}

	rows, _ = tx.Query(ctx, `
		INSERT INTO payments (booking_id, kind, method, amount, status, idempotency_key, recorded_by, paid_at)
		VALUES ($1, $2, 'cash', $3, 'succeeded', $4, NULLIF($5, 0), now())
		RETURNING `+paymentColumns, bookingID, kind, amount, key, staffID)
	p, err := pgx.CollectExactlyOneRow(rows, scanPayment)
	if err != nil {
		return Payment{}, fmt.Errorf("record cash: %w", err)
	}
	if err := audit.Write(ctx, tx, staffID, "payment.cash", "booking", bookingID, nil, p); err != nil {
		return Payment{}, err
	}
	if kind == "deposit" {
		if _, err := tx.Exec(ctx, `UPDATE bookings SET hold_expires_at = NULL WHERE id = $1`, b.id); err != nil {
			return Payment{}, err
		}
		if err := setStatus(ctx, tx, staffID, b.id, b.status, booking.StatusConfirmed); err != nil {
			return Payment{}, err
		}
	}
	return p, tx.Commit(ctx)
}

// Move changes a booking's status for staff: check-in when the customer
// arrives, complete when they leave having paid in full, or no-show.
func (s *Service) Move(ctx context.Context, staffID, bookingID int64, to string) error {
	allowed := map[string]string{
		booking.StatusCheckedIn: booking.StatusConfirmed,
		booking.StatusNoShow:    booking.StatusConfirmed,
		booking.StatusCompleted: booking.StatusCheckedIn,
	}
	from, ok := allowed[to]
	if !ok {
		return &StateError{"unknown status change"}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	b, err := lockBooking(ctx, tx, bookingID)
	if err != nil {
		return err
	}
	if b.status != from {
		return &StateError{fmt.Sprintf("only a %s booking can become %s; this one is %s", from, to, b.status)}
	}
	if to == booking.StatusCompleted && b.netPaid < b.total {
		return &StateError{fmt.Sprintf("%d satang is still owed", b.total-b.netPaid)}
	}
	if err := setStatus(ctx, tx, staffID, b.id, b.status, to); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CancelResult says what happened to the money.
type CancelResult struct {
	Refunded       int64 `json:"refunded"`       // satang sent back through the provider
	CashToHandBack int64 `json:"cashToHandBack"` // satang staff must give back at the counter
	Kept           int64 `json:"kept"`           // satang the shop keeps (late cancellation)
}

// Cancel cancels a booking. A customer cancelling at least 24 hours ahead
// gets everything back; later, the deposit is kept. Staff choose.
func (s *Service) Cancel(ctx context.Context, a Actor, bookingID int64, reason string, staffRefund bool) (CancelResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CancelResult{}, err
	}
	defer tx.Rollback(ctx)
	b, err := lockBooking(ctx, tx, bookingID)
	if err != nil {
		return CancelResult{}, err
	}
	if !b.ownedBy(a) {
		return CancelResult{}, ErrNotYours
	}
	if b.status != booking.StatusPendingPayment && b.status != booking.StatusConfirmed {
		return CancelResult{}, &StateError{"only a booking that is waiting for payment or confirmed can be cancelled"}
	}
	refund := staffRefund
	if !a.Staff {
		refund = time.Until(b.start) >= RefundNoticeBefore
	}

	if _, err := tx.Exec(ctx, `
		UPDATE bookings SET status = 'cancelled', cancelled_at = now(), cancel_reason = NULLIF($2, ''), updated_at = now()
		WHERE id = $1`, b.id, reason); err != nil {
		return CancelResult{}, err
	}
	if err := audit.Write(ctx, tx, a.ID, "booking.cancelled", "booking", b.id,
		map[string]string{"status": b.status}, map[string]any{"status": "cancelled", "reason": reason, "refund": refund}); err != nil {
		return CancelResult{}, err
	}

	// What each payment still has left to give back.
	rows, _ := tx.Query(ctx, `
		SELECT `+paymentColumns+`
		FROM payments p
		WHERE booking_id = $1 AND kind <> 'refund' AND status = 'succeeded'`, b.id)
	paid, err := pgx.CollectRows(rows, scanPayment)
	if err != nil {
		return CancelResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CancelResult{}, err
	}

	var res CancelResult
	for _, p := range paid {
		left, err := s.refundable(ctx, p.ID, p.Amount)
		if err != nil {
			return res, err
		}
		if left == 0 {
			continue
		}
		if !refund {
			res.Kept += left
			continue
		}
		r, err := s.refund(ctx, a, p, left)
		if err != nil {
			return res, err
		}
		if r.Method == "cash" && r.Status == "pending" {
			res.CashToHandBack += left
		} else if r.Status == "succeeded" {
			res.Refunded += left
		}
	}
	return res, nil
}

func (s *Service) refundable(ctx context.Context, paymentID, amount int64) (int64, error) {
	var back int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(sum(amount), 0) FROM payments
		WHERE refund_of = $1 AND status IN ('pending', 'succeeded')`, paymentID).Scan(&back)
	return amount - back, err
}

// refund gives amount of payment p back. Provider payments go back through
// the provider. Cash is handed back by staff: done at once when staff ask,
// otherwise left pending for the counter.
func (s *Service) refund(ctx context.Context, a Actor, p Payment, amount int64) (Payment, error) {
	key := NewKey()
	var recordedBy any
	if a.ID != 0 {
		recordedBy = a.ID
	}
	rows, _ := s.pool.Query(ctx, `
		INSERT INTO payments (booking_id, kind, method, amount, status, provider, idempotency_key, recorded_by, refund_of)
		VALUES ($1, 'refund', $2, $3, 'pending', NULLIF($4, ''), $5, $6, $7)
		RETURNING `+paymentColumns, p.BookingID, p.Method, amount, p.Provider, key, recordedBy, p.ID)
	r, err := pgx.CollectExactlyOneRow(rows, scanPayment)
	if err != nil {
		return Payment{}, fmt.Errorf("insert refund: %w", err)
	}
	if r.Method == "cash" && !a.Staff {
		return r, nil
	}
	return s.finishRefund(ctx, a.ID, r, p.ProviderRef, key)
}

func (s *Service) finishRefund(ctx context.Context, actorID int64, r Payment, chargeRef, key string) (Payment, error) {
	ref := ""
	if r.Method != "cash" {
		var err error
		ref, err = s.provider.Refund(ctx, chargeRef, r.Amount, key)
		if err != nil {
			log.Printf("refund %d through %s: %v", r.ID, s.provider.Name(), err)
			s.pool.Exec(ctx, `UPDATE payments SET status = 'failed' WHERE id = $1`, r.ID)
			r.Status = "failed"
			return r, nil
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return r, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE payments SET status = 'succeeded', paid_at = now(), provider_ref = NULLIF($2, '')
		WHERE id = $1`, r.ID, ref); err != nil {
		return r, err
	}
	if err := audit.Write(ctx, tx, actorID, "payment.refund", "booking", r.BookingID, nil,
		map[string]any{"payment": r.ID, "amount": r.Amount, "method": r.Method}); err != nil {
		return r, err
	}
	r.Status, r.ProviderRef = "succeeded", ref
	return r, tx.Commit(ctx)
}

// FinishRefund is for staff: hand back cash that is waiting, or retry a
// provider refund that failed.
func (s *Service) FinishRefund(ctx context.Context, staffID, refundID int64) (Payment, error) {
	var r Payment
	var key, chargeRef string
	err := s.pool.QueryRow(ctx, `
		SELECT r.id, r.booking_id, r.kind::text, r.method::text, r.amount, r.status::text,
		       COALESCE(r.provider, ''), COALESCE(r.provider_ref, ''), COALESCE(r.refund_of, 0), r.created_at, r.paid_at,
		       r.idempotency_key::text, COALESCE(o.provider_ref, '')
		FROM payments r JOIN payments o ON o.id = r.refund_of
		WHERE r.id = $1 AND r.kind = 'refund'`, refundID,
	).Scan(&r.ID, &r.BookingID, &r.Kind, &r.Method, &r.Amount, &r.Status, &r.Provider, &r.ProviderRef,
		&r.RefundOf, &r.CreatedAt, &r.PaidAt, &key, &chargeRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return Payment{}, ErrNotFound
	}
	if err != nil {
		return Payment{}, err
	}
	if r.Status == "succeeded" {
		return r, nil
	}
	return s.finishRefund(ctx, staffID, r, chargeRef, key)
}
