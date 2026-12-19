package payment

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/database/dbtest"
)

func TestDemoSignature(t *testing.T) {
	d := Demo{Secret: []byte("k")}
	body, sig := d.SimulatePayment("demo_ch_1")
	if _, err := d.ParseWebhook(http.Header{SignatureHeader: {sig}}, body); err != nil {
		t.Fatal(err)
	}
	if _, err := (Demo{Secret: []byte("other")}).ParseWebhook(http.Header{SignatureHeader: {sig}}, body); err != ErrBadSignature {
		t.Errorf("wrong key: %v", err)
	}
	body[len(body)-2] ^= 1
	if _, err := d.ParseWebhook(http.Header{SignatureHeader: {sig}}, body); err == nil {
		t.Error("changed body was accepted")
	}
}

var evening = func() time.Time {
	d := time.Now().In(booking.Bangkok).AddDate(0, 0, 7)
	return time.Date(d.Year(), d.Month(), d.Day(), 18, 0, 0, 0, booking.Bangkok)
}()

// setup turns the deposit on (20%, as the shop first planned), since these
// tests are about paying it; the shop runs with no deposit for now.
func setup(t *testing.T) (*Service, *booking.PostgresStore, *pgxpool.Pool, Demo) {
	old := booking.DepositPercent
	booking.DepositPercent = 20
	t.Cleanup(func() { booking.DepositPercent = old })
	pool := dbtest.New(t)
	d := Demo{Secret: []byte("test")}
	return NewService(pool, d), booking.NewPostgresStore(pool), pool, d
}

func pay(t *testing.T, s *Service, d Demo, p Payment) {
	t.Helper()
	body, sig := d.SimulatePayment(p.ProviderRef)
	ev, err := d.ParseWebhook(http.Header{SignatureHeader: {sig}}, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.HandleEvent(context.Background(), ev, body); err != nil {
		t.Fatal(err)
	}
	// The provider sends the same event again: nothing more happens.
	if err := s.HandleEvent(context.Background(), ev, body); err != nil {
		t.Fatal(err)
	}
}

func TestLatePaymentIsRefundedWhenTableTaken(t *testing.T) {
	s, bookings, pool, d := setup(t)
	ctx := context.Background()
	req := booking.Request{TableID: 1, Name: "ช้า", PartySize: 2, Start: evening, End: evening.Add(2 * time.Hour)}

	late, err := bookings.Book(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.StartDeposit(ctx, Actor{Staff: true}, late.ID, NewKey())
	if err != nil {
		t.Fatal(err)
	}
	// The hold runs out and someone else books the table.
	pool.Exec(ctx, `UPDATE bookings SET hold_expires_at = now() - interval '1 second' WHERE id = $1`, late.ID)
	req.Name = "เร็ว"
	if _, err := bookings.Book(ctx, req); err != nil {
		t.Fatal(err)
	}

	// Now the late money arrives: it must go straight back.
	pay(t, s, d, p)
	list, _ := s.ForBooking(ctx, late.ID)
	if len(list) != 2 || list[1].Kind != "refund" || list[1].Status != "succeeded" || list[1].Amount != p.Amount {
		t.Fatalf("payments: %+v", list)
	}
	b, _ := bookings.Get(ctx, late.ID)
	if b.Status != booking.StatusExpired || b.PaidAmount != 0 {
		t.Errorf("late booking: %+v", b)
	}
}

func TestLatePaymentKeepsFreeTable(t *testing.T) {
	s, bookings, pool, d := setup(t)
	ctx := context.Background()
	b, _ := bookings.Book(ctx, booking.Request{TableID: 1, Name: "x", PartySize: 2, Start: evening, End: evening.Add(2 * time.Hour)})
	p, err := s.StartDeposit(ctx, Actor{Staff: true}, b.ID, NewKey())
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE bookings SET hold_expires_at = now() - interval '1 second' WHERE id = $1`, b.ID)
	bookings.ExpireHolds(ctx)
	pay(t, s, d, p)
	got, _ := bookings.Get(ctx, b.ID)
	if got.Status != booking.StatusConfirmed {
		t.Errorf("table was still free, booking should be confirmed: %s", got.Status)
	}
}

func TestLateCancelKeepsDeposit(t *testing.T) {
	s, bookings, pool, _ := setup(t)
	ctx := context.Background()
	// Book a week ahead, then move it to start in 2 hours.
	var userID int64
	pool.QueryRow(ctx, `SELECT id FROM users WHERE email = 'customer@portal.test'`).Scan(&userID)
	b, _ := bookings.Book(ctx, booking.Request{TableID: 1, UserID: userID, PartySize: 2, Start: evening, End: evening.Add(2 * time.Hour)})
	if _, err := s.RecordCash(ctx, 0, b.ID, "deposit", b.DepositAmount, NewKey()); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE bookings SET period = tstzrange(now() + interval '2 hours', now() + interval '4 hours') WHERE id = $1`, b.ID)

	if _, err := s.Cancel(ctx, Actor{ID: userID + 1}, b.ID, "", false); err != ErrNotYours {
		t.Errorf("someone else's booking: %v", err)
	}
	res, err := s.Cancel(ctx, Actor{ID: userID}, b.ID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kept != b.DepositAmount || res.Refunded != 0 || res.CashToHandBack != 0 {
		t.Errorf("late cancel: %+v", res)
	}
}

func TestStaffCancelRefundsCash(t *testing.T) {
	s, bookings, _, _ := setup(t)
	ctx := context.Background()
	b, _ := bookings.Book(ctx, booking.Request{TableID: 1, Name: "x", PartySize: 2, Start: evening, End: evening.Add(2 * time.Hour)})
	key := NewKey()
	p1, err := s.RecordCash(ctx, 0, b.ID, "deposit", b.DepositAmount, key)
	if err != nil {
		t.Fatal(err)
	}
	// The same form sent twice records the money once.
	p2, _ := s.RecordCash(ctx, 0, b.ID, "deposit", b.DepositAmount, key)
	if p1.ID != p2.ID {
		t.Error("cash recorded twice")
	}
	res, err := s.Cancel(ctx, Actor{Staff: true}, b.ID, "ร้านปิด", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Refunded != b.DepositAmount {
		t.Errorf("staff refund: %+v", res)
	}
	got, _ := bookings.Get(ctx, b.ID)
	if got.PaidAmount != 0 || got.Status != booking.StatusCancelled {
		t.Errorf("after refund: %+v", got)
	}
}
