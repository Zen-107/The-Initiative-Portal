package httpapi

import (
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/audit"
	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/payment"
)

// slot is what the public sees of someone else's booking: only when the
// table is taken, never who took it.
type slot struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

func (s *server) listTables(w http.ResponseWriter, r *http.Request) {
	list, err := s.Bookings.Tables(r.Context(), false)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) shopHours(w http.ResponseWriter, r *http.Request) {
	hours, err := s.Bookings.OpeningHours(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	closures, err := s.Bookings.Closures(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hours": hours, "closures": closures})
}

// availability answers GET /api/availability?start=...&end=...&partySize=4
func (s *server) availability(w http.ResponseWriter, r *http.Request) {
	start, ok1 := parseTime(r, "start")
	end, ok2 := parseTime(r, "end")
	party, err := strconv.Atoi(r.URL.Query().Get("partySize"))
	if !ok1 || !ok2 || err != nil || party < 1 {
		writeError(w, http.StatusBadRequest, "give start and end as RFC 3339 times and partySize as a number")
		return
	}
	list, err := s.Bookings.Available(r.Context(), start, end, party)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) listTableBookings(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	list, err := s.Bookings.List(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	if u, ok := userFrom(r.Context()); ok && u.Role.IsStaff() {
		writeJSON(w, http.StatusOK, list)
		return
	}
	slots := make([]slot, len(list))
	for i, b := range list {
		slots[i] = slot{b.Start, b.End}
	}
	writeJSON(w, http.StatusOK, slots)
}

// bookingInput is the body of POST /api/tables/{id}/bookings.
type bookingInput struct {
	Name         string    `json:"name"` // staff only: a walk-in's name
	PartySize    int       `json:"partySize"`
	StudentCount int       `json:"studentCount"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	GameIDs      []int     `json:"gameIds,omitempty"` // up to 3 games to have ready at the table
}

// book applies who-may-book-what, then books. Pages and API share it.
func (s *server) book(r *http.Request, u auth.User, tableID int, in bookingInput) (booking.Booking, error) {
	if !u.EmailVerified {
		return booking.Booking{}, errNotVerified
	}
	req := booking.Request{
		TableID: tableID, UserID: u.ID, PartySize: in.PartySize,
		StudentCount: in.StudentCount, Start: in.Start, End: in.End, GameIDs: in.GameIDs,
	}
	if in.Name != "" && !u.Role.IsStaff() {
		return booking.Booking{}, &Forbidden{"only staff can book under another name"}
	}
	if in.Name != "" {
		// A walk-in or phone booking made at the counter. Staff look at
		// student cards themselves, so any student count is accepted.
		req.UserID, req.Name = 0, in.Name
	} else if in.StudentCount > 0 && !u.IsStudent() {
		return booking.Booking{}, &booking.RuleError{Msg: "verify a university email (.ac.th) on your account first to get the student price"}
	}
	return s.Bookings.Book(r.Context(), req)
}

// Forbidden is an action the account may not take yet (403).
type Forbidden struct{ Msg string }

func (e *Forbidden) Error() string { return e.Msg }

var errNotVerified = &Forbidden{"verify your email with the 6-digit code first, then you can book"}

func (s *server) createBooking(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	var in bookingInput
	if !readJSON(w, r, &in) {
		return
	}
	b, err := s.book(r, u, id, in)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (s *server) myBookings(w http.ResponseWriter, r *http.Request, u auth.User) {
	list, err := s.Bookings.ListByUser(r.Context(), u.ID)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// ownBooking loads a booking the user may see: their own, or any for staff.
func (s *server) ownBooking(w http.ResponseWriter, r *http.Request, u auth.User) (booking.Booking, bool) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return booking.Booking{}, false
	}
	b, err := s.Bookings.Get(r.Context(), int64(id))
	if err == nil && !u.Role.IsStaff() && b.UserID != u.ID {
		err = booking.ErrNotFound // do not reveal that the id exists
	}
	if err != nil {
		fail(w, r, err)
		return booking.Booking{}, false
	}
	return b, true
}

func (s *server) getBooking(w http.ResponseWriter, r *http.Request, u auth.User) {
	b, ok := s.ownBooking(w, r, u)
	if !ok {
		return
	}
	payments, err := s.Payments.ForBooking(r.Context(), b.ID)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"booking": b, "payments": payments})
}

func actor(u auth.User) payment.Actor { return payment.Actor{ID: u.ID, Staff: u.Role.IsStaff()} }

func (s *server) payDeposit(w http.ResponseWriter, r *http.Request, u auth.User) {
	b, ok := s.ownBooking(w, r, u)
	if !ok {
		return
	}
	key, ok := idempotencyKey(w, r)
	if !ok {
		return
	}
	p, err := s.Payments.StartDeposit(r.Context(), actor(u), b.ID, key)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// simulatePayment plays the payment provider for the demo: it sends the
// signed webhook the provider would send once the customer has paid.
func (s *server) simulatePayment(w http.ResponseWriter, r *http.Request, u auth.User) {
	demo, ok := s.Payments.Provider().(payment.Demo)
	if !ok {
		writeError(w, http.StatusNotFound, "payments are real here; pay with your banking app")
		return
	}
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	if err := s.simulate(r, u, demo, int64(id)); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) simulate(r *http.Request, u auth.User, demo payment.Demo, paymentID int64) error {
	p, err := s.Payments.Get(r.Context(), paymentID)
	if err != nil {
		return err
	}
	b, err := s.Bookings.Get(r.Context(), p.BookingID)
	if err != nil {
		return err
	}
	if !u.Role.IsStaff() && b.UserID != u.ID {
		return payment.ErrNotFound
	}
	if p.ProviderRef == "" {
		return &payment.StateError{Msg: "this payment has no charge to pay"}
	}
	// Through the same signature check a real webhook passes.
	body, sig := demo.SimulatePayment(p.ProviderRef)
	ev, err := demo.ParseWebhook(http.Header{payment.SignatureHeader: {sig}}, body)
	if err != nil {
		return err
	}
	return s.Payments.HandleEvent(r.Context(), ev, body)
}

// webhook receives the provider's notice that money arrived. It answers 2xx
// once the event is stored, so the provider stops retrying; a repeat of the
// same event is a no-op.
func (s *server) webhook(w http.ResponseWriter, r *http.Request) {
	p := s.Payments.Provider()
	if r.PathValue("provider") != p.Name() {
		writeError(w, http.StatusNotFound, "unknown payment provider")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body too large")
		return
	}
	ev, err := p.ParseWebhook(r.Header, body)
	if err != nil {
		log.Printf("webhook refused: %v", err)
		writeError(w, http.StatusBadRequest, "webhook refused")
		return
	}
	if err := s.Payments.HandleEvent(r.Context(), ev, body); err != nil {
		fail(w, r, err) // 500: the provider will retry later
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) cancelBooking(w http.ResponseWriter, r *http.Request, u auth.User) {
	b, ok := s.ownBooking(w, r, u)
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason"`
		Refund bool   `json:"refund"` // staff only
	}
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	res, err := s.Payments.Cancel(r.Context(), actor(u), b.ID, req.Reason, req.Refund)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// dayBookings answers GET /api/admin/bookings?date=2026-12-25 (Bangkok day, default today).
func (s *server) dayBookings(w http.ResponseWriter, r *http.Request, _ auth.User) {
	day, err := parseDay(r.URL.Query().Get("date"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "date must look like 2026-12-25")
		return
	}
	list, err := s.Bookings.ListBetween(r.Context(), day, day.AddDate(0, 0, 1))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func parseDay(v string) (time.Time, error) {
	if v == "" {
		n := time.Now().In(booking.Bangkok)
		return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, booking.Bangkok), nil
	}
	return time.ParseInLocation("2006-01-02", v, booking.Bangkok)
}

func (s *server) recordCash(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	key, ok := idempotencyKey(w, r)
	if !ok {
		return
	}
	var req struct {
		Kind   string `json:"kind"`   // deposit or balance
		Amount int64  `json:"amount"` // satang
	}
	if !readJSON(w, r, &req) {
		return
	}
	p, err := s.Payments.RecordCash(r.Context(), u.ID, int64(id), req.Kind, req.Amount, key)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *server) moveBooking(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	var req struct {
		Status string `json:"status"` // checked_in, completed or no_show
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.Payments.Move(r.Context(), u.ID, int64(id), req.Status); err != nil {
		fail(w, r, err)
		return
	}
	b, err := s.Bookings.Get(r.Context(), int64(id))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *server) unfinishedRefunds(w http.ResponseWriter, r *http.Request, _ auth.User) {
	list, err := s.Payments.Unfinished(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) finishRefund(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	p, err := s.Payments.FinishRefund(r.Context(), u.ID, int64(id))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// walkIn seats a party that came in without a booking, starting now.
func (s *server) walkIn(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	var req struct {
		Name         string `json:"name"`
		PartySize    int    `json:"partySize"`
		StudentCount int    `json:"studentCount"`
		Minutes      int    `json:"minutes"`
		GameIDs      []int  `json:"gameIds"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	b, err := s.Bookings.SeatWalkIn(r.Context(), u.ID, booking.WalkIn{
		TableID: id, Name: req.Name, PartySize: req.PartySize, StudentCount: req.StudentCount,
		Length: time.Duration(req.Minutes) * time.Minute, GameIDs: req.GameIDs,
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (s *server) auditLog(w http.ResponseWriter, r *http.Request, _ auth.User) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("entityId"), 10, 64)
	list, err := audit.Recent(r.Context(), s.Bookings.Pool(), r.URL.Query().Get("entity"), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) allTables(w http.ResponseWriter, r *http.Request, _ auth.User) {
	list, err := s.Bookings.Tables(r.Context(), true)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// saveTable handles POST /api/admin/tables (new) and PUT /api/admin/tables/{id}.
func (s *server) saveTable(w http.ResponseWriter, r *http.Request, u auth.User) {
	id := 0
	if r.PathValue("id") != "" {
		var ok bool
		if id, ok = pathID(r); !ok {
			badID(w)
			return
		}
	}
	var in booking.TableInput
	if !readJSON(w, r, &in) {
		return
	}
	t, err := s.Bookings.SaveTable(r.Context(), u.ID, id, in)
	if err != nil {
		fail(w, r, err)
		return
	}
	code := http.StatusOK
	if id == 0 {
		code = http.StatusCreated
	}
	writeJSON(w, code, t)
}

func (s *server) setHours(w http.ResponseWriter, r *http.Request, u auth.User) {
	var week []booking.Hours
	if !readJSON(w, r, &week) {
		return
	}
	if err := s.Bookings.SetOpeningHours(r.Context(), u.ID, week); err != nil {
		fail(w, r, err)
		return
	}
	s.shopHours(w, r)
}

func (s *server) addClosure(w http.ResponseWriter, r *http.Request, u auth.User) {
	var req struct {
		Start  time.Time `json:"start"`
		End    time.Time `json:"end"`
		Reason string    `json:"reason"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	c, err := s.Bookings.AddClosure(r.Context(), u.ID, req.Start, req.End, req.Reason)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *server) removeClosure(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	if err := s.Bookings.RemoveClosure(r.Context(), u.ID, id); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// report answers GET /api/admin/report?from=2026-12-01&to=2026-12-31 (to is included).
func (s *server) report(w http.ResponseWriter, r *http.Request, _ auth.User) {
	from, err1 := parseDay(r.URL.Query().Get("from"))
	to, err2 := parseDay(r.URL.Query().Get("to"))
	if err1 != nil || err2 != nil || to.Before(from) || to.Sub(from) > 92*24*time.Hour {
		writeError(w, http.StatusBadRequest, "from and to must look like 2026-12-25, with at most 92 days between them")
		return
	}
	days, err := s.Bookings.Report(r.Context(), from, to.AddDate(0, 0, 1))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, days)
}
