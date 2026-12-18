package httpapi

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
)

// slot is what anyone may see of someone else's booking: only that the
// table is taken from Start to End, not who took it.
type slot struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// listTableBookings shows when a table is taken. Staff get the full
// bookings; everyone else gets bare time slots.
func (s *server) listTableBookings(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "table id must be a positive number")
		return
	}
	list, err := s.Bookings.List(r.Context(), id)
	if err != nil {
		log.Printf("list bookings: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read bookings")
		return
	}

	if u, ok := userFrom(r.Context()); ok && u.Role.IsStaff() {
		writeJSON(w, http.StatusOK, list)
		return
	}
	slots := make([]slot, len(list))
	for i, b := range list {
		slots[i] = slot{Start: b.Start, End: b.End}
	}
	writeJSON(w, http.StatusOK, slots)
}

func (s *server) createBooking(w http.ResponseWriter, r *http.Request, u auth.User) {
	if !u.EmailVerified {
		writeError(w, http.StatusForbidden, "please verify your email first; the code was sent when you signed up")
		return
	}
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "table id must be a positive number")
		return
	}
	var req struct {
		// Name is only for staff booking on behalf of a walk-in or phone
		// customer. A customer's booking always goes under their own account.
		Name      string    `json:"name"`
		PartySize int       `json:"partySize"`
		Start     time.Time `json:"start"` // RFC 3339, e.g. 2026-12-20T18:00:00+07:00
		End       time.Time `json:"end"`
	}
	if !readJSON(w, r, &req) {
		return
	}

	breq := booking.Request{
		TableID:   id,
		UserID:    u.ID,
		Name:      u.DisplayName,
		PartySize: req.PartySize,
		Start:     req.Start,
		End:       req.End,
	}
	if guest := strings.TrimSpace(req.Name); guest != "" {
		if !u.Role.IsStaff() {
			writeError(w, http.StatusForbidden, "only staff can book for someone else; leave name out")
			return
		}
		breq.UserID = 0
		breq.Name = guest
	}

	b, err := s.Bookings.Book(r.Context(), breq)
	switch {
	case errors.Is(err, booking.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, booking.ErrInvalidTime), errors.Is(err, booking.ErrPartySize):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, booking.ErrTableNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case err != nil:
		log.Printf("book table %d: %v", id, err)
		writeError(w, http.StatusInternalServerError, "could not save booking")
	default:
		writeJSON(w, http.StatusCreated, b)
	}
}

func (s *server) myBookings(w http.ResponseWriter, r *http.Request, u auth.User) {
	list, err := s.Bookings.ListByUser(r.Context(), u.ID)
	if err != nil {
		log.Printf("my bookings: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read bookings")
		return
	}
	writeJSON(w, http.StatusOK, list)
}
