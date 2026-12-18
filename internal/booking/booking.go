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
package booking

import (
	"errors"
	"sync"
	"time"
)

// ErrConflict means the table is already booked for part of the requested time.
var ErrConflict = errors.New("table already booked for that time")

// ErrInvalidTime means the booking ends before (or when) it starts.
var ErrInvalidTime = errors.New("booking must end after it starts")

type Booking struct {
	ID      int       `json:"id"`
	TableID int       `json:"tableId"`
	Name    string    `json:"name"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
}

// Overlaps reports whether two time ranges share any moment.
// A booking that ends at 18:00 does not overlap one that starts at 18:00.
func Overlaps(aStart, aEnd, bStart, bEnd time.Time) bool {
	return aStart.Before(bEnd) && bStart.Before(aEnd)
}

type Store interface {
	Book(tableID int, name string, start, end time.Time) (Booking, error)
	List(tableID int) []Booking
}

// records is the shared storage both stores use. It is not safe for
// concurrent use; the stores decide how to lock around it.
type records struct {
	nextID  int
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

func (r *records) save(tableID int, name string, start, end time.Time) Booking {
	b := Booking{ID: r.nextID, TableID: tableID, Name: name, Start: start, End: end}
	r.nextID++
	r.byTable[tableID] = append(r.byTable[tableID], b)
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

func (s *NaiveStore) Book(tableID int, name string, start, end time.Time) (Booking, error) {
	if !end.After(start) {
		return Booking{}, ErrInvalidTime
	}

	s.mu.Lock()
	free := s.r.isFree(tableID, start, end)
	s.mu.Unlock()

	if !free {
		return Booking{}, ErrConflict
	}

	time.Sleep(s.Gap) // other requests can pass the check during this gap

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.save(tableID, name, start, end), nil
}

func (s *NaiveStore) List(tableID int) []Booking {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.list(tableID)
}

// SafeStore is the fix: the check and the save happen under one lock.
type SafeStore struct {
	mu sync.Mutex
	r  records
}

func NewSafeStore() *SafeStore {
	return &SafeStore{r: newRecords()}
}

func (s *SafeStore) Book(tableID int, name string, start, end time.Time) (Booking, error) {
	if !end.After(start) {
		return Booking{}, ErrInvalidTime
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.r.isFree(tableID, start, end) {
		return Booking{}, ErrConflict
	}
	return s.r.save(tableID, name, start, end), nil
}

func (s *SafeStore) List(tableID int) []Booking {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.list(tableID)
}
