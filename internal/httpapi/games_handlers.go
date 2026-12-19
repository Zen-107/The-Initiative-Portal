package httpapi

import (
	"net/http"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
)

func (s *server) listGames(w http.ResponseWriter, r *http.Request) {
	list, err := s.Bookings.Games(r.Context(), false)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) getGame(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	g, err := s.Bookings.Game(r.Context(), id)
	if err == nil && !g.Active {
		err = booking.ErrGameNotFound // off the shelf: hidden from customers
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// listAllGames includes games taken off the shelf, for staff.
func (s *server) listAllGames(w http.ResponseWriter, r *http.Request, _ auth.User) {
	list, err := s.Bookings.Games(r.Context(), true)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// saveGame adds a game (POST) or changes one (PUT with an id).
func (s *server) saveGame(w http.ResponseWriter, r *http.Request, u auth.User) {
	id := 0
	if r.PathValue("id") != "" {
		var ok bool
		if id, ok = pathID(r); !ok {
			badID(w)
			return
		}
	}
	var in booking.GameInput
	if !readJSON(w, r, &in) {
		return
	}
	g, err := s.Bookings.SaveGame(r.Context(), u.ID, id, in)
	if err != nil {
		fail(w, r, err)
		return
	}
	code := http.StatusOK
	if id == 0 {
		code = http.StatusCreated
	}
	writeJSON(w, code, g)
}

func (s *server) extendBooking(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	var req struct {
		Minutes int `json:"minutes"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	b, err := s.Bookings.Extend(r.Context(), u.ID, int64(id), time.Duration(req.Minutes)*time.Minute)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}
