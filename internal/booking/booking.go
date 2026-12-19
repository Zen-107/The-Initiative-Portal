// Package booking holds table reservations for the board game cafe.
//
// It has two stores on purpose, so the double-booking bug can be seen and
// compared side by side:
//
//   - NaiveStore checks for a free slot and then saves, as two separate steps.
//     Each step is locked on its own, so there is no data race, but two
//     requests can both pass the check before either one saves.
//   - SafeStore holds one lock across the check and the save, so only one
//     request at a time can claim a table.
//
// Both keep data in memory. PostgresStore (postgres.go) is the one the shop
// runs on: the database itself refuses overlapping bookings, so the rule
// holds no matter how many server processes are running.
package booking

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrConflict means the table is already booked for part of the requested time.
var ErrConflict = errors.New("table already booked for that time")

// ErrInvalidTime means the booking ends before (or when) it starts.
var ErrInvalidTime = errors.New("booking must end after it starts")

// ErrPartySize means the number of people is below 1 or does not fit the table.
var ErrPartySize = errors.New("party size does not fit this table")

// ErrTableNotFound means there is no active table with that id.
var ErrTableNotFound = errors.New("table not found")

// ErrNotFound means there is no booking with that id.
var ErrNotFound = errors.New("booking not found")

// Request is what a customer asks for.
type Request struct {
	TableID int
	// UserID is the customer's account. 0 means staff are booking for a
	// walk-in or phone customer who has no account, known only by Name.
	UserID    int64
	Name      string
	PartySize int
	// StudentCount is how many of the party pay the student price.
	StudentCount int
	Start        time.Time
	End          time.Time
	// GameIDs are the games the party wants ready at the table, at most
	// MaxGamesPerBooking.
	GameIDs []int
}

// check holds the rules every store applies before touching its storage.
func (r Request) check() error {
	if !r.End.After(r.Start) {
		return ErrInvalidTime
	}
	if r.PartySize < 1 {
		return ErrPartySize
	}
	if r.StudentCount < 0 || r.StudentCount > r.PartySize {
		return &RuleError{Msg: "the number of students must be between 0 and the party size"}
	}
	return nil
}

// Booking statuses, the same values as the booking_status enum in Postgres.
const (
	StatusPendingPayment = "pending_payment"
	StatusConfirmed      = "confirmed"
	StatusCheckedIn      = "checked_in"
	StatusCompleted      = "completed"
	StatusCancelled      = "cancelled"
	StatusNoShow         = "no_show"
	StatusExpired        = "expired"
)

type Booking struct {
	ID        int64     `json:"id"`
	TableID   int       `json:"tableId"`
	UserID    int64     `json:"userId,omitempty"` // 0 for a walk-in booked by staff
	Name      string    `json:"name"`
	PartySize int       `json:"partySize"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Status    string    `json:"status"`
	// Money in satang (100 satang = 1 baht). The in-memory stores leave these at 0.
	TotalAmount   int64 `json:"totalAmount"`
	DepositAmount int64 `json:"depositAmount"`
	// PaidAmount is what has been paid so far, after refunds.
	PaidAmount    int64      `json:"paidAmount"`
	StudentCount  int        `json:"studentCount"`
	TableCode     string     `json:"tableCode,omitempty"`
	HoldExpiresAt *time.Time `json:"holdExpiresAt,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
}

// Overlaps reports whether two time ranges share any moment.
// A booking that ends at 18:00 does not overlap one that starts at 18:00.
func Overlaps(aStart, aEnd, bStart, bEnd time.Time) bool {
	return aStart.Before(bEnd) && bStart.Before(aEnd)
}

// Store saves bookings. The context lets a store give up when the HTTP
// request that started the work is cancelled or times out.
type Store interface {
	Book(ctx context.Context, req Request) (Booking, error)
	List(ctx context.Context, tableID int) ([]Booking, error)
}

// records is the shared storage both stores use. It is not safe for
// concurrent use; the stores decide how to lock around it.
type records struct {
	nextID  int64
	byTable map[int][]Booking
}

func newRecords() records {
	return records{nextID: 1, byTable: map[int][]Booking{}}
}

func (r *records) isFree(tableID int, start, end time.Time) bool {
	for _, b := range r.byTable[tableID] {
		if Overlaps(start, end, b.Start, b.End) {
			return false
		}
	}
	return true
}

func (r *records) save(req Request) Booking {
	b := Booking{
		ID:        r.nextID,
		TableID:   req.TableID,
		Name:      req.Name,
		PartySize: req.PartySize,
		Start:     req.Start,
		End:       req.End,
		Status:    StatusConfirmed, // no payments in memory, so skip straight to confirmed
	}
	r.nextID++
	r.byTable[req.TableID] = append(r.byTable[req.TableID], b)
	return b
}

func (r *records) list(tableID int) []Booking {
	return append([]Booking(nil), r.byTable[tableID]...)
}

// NaiveStore shows the bug. Do not use it in the server.
type NaiveStore struct {
	mu sync.Mutex
	r  records
	// Gap stands in for the time between "SELECT ... is it free?" and
	// "INSERT ..." in a real database. A real gap is shorter but never zero.
	Gap time.Duration
}

func NewNaiveStore() *NaiveStore {
	return &NaiveStore{r: newRecords(), Gap: time.Millisecond}
}

func (s *NaiveStore) Book(_ context.Context, req Request) (Booking, error) {
	if err := req.check(); err != nil {
		return Booking{}, err
	}

	s.mu.Lock()
	free := s.r.isFree(req.TableID, req.Start, req.End)
	s.mu.Unlock()

	if !free {
		return Booking{}, ErrConflict
	}

	time.Sleep(s.Gap) // other requests can pass the check during this gap

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.save(req), nil
}

func (s *NaiveStore) List(_ context.Context, tableID int) ([]Booking, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.list(tableID), nil
}

// SafeStore is the fix: the check and the save happen under one lock.
type SafeStore struct {
	mu sync.Mutex
	r  records
}

func NewSafeStore() *SafeStore {
	return &SafeStore{r: newRecords()}
}

func (s *SafeStore) Book(_ context.Context, req Request) (Booking, error) {
	if err := req.check(); err != nil {
		return Booking{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.r.isFree(req.TableID, req.Start, req.End) {
		return Booking{}, ErrConflict
	}
	return s.r.save(req), nil
}

func (s *SafeStore) List(_ context.Context, tableID int) ([]Booking, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.list(tableID), nil
}
