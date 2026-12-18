package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/database"
)

type bookRequest struct {
	Name      string    `json:"name"`
	PartySize int       `json:"partySize"`
	Start     time.Time `json:"start"` // RFC 3339, e.g. 2026-12-20T18:00:00+07:00
	End       time.Time `json:"end"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func tableID(r *http.Request) (int, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	return id, err == nil && id > 0
}

// newStore picks where bookings live. The returned func releases whatever
// the store holds open.
func newStore(ctx context.Context) (booking.Store, func()) {
	// BOOKING_STORE=naive switches to the buggy store, only to watch the
	// double-booking happen over real HTTP. Never run the shop on it.
	if os.Getenv("BOOKING_STORE") == "naive" {
		log.Println("WARNING: using NaiveStore, tables can be double-booked")
		return booking.NewNaiveStore(), func() {}
	}

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Println("DATABASE_URL not set: bookings are kept in memory and lost on restart")
		return booking.NewSafeStore(), func() {}
	}

	pool, err := database.Open(ctx, url)
	if err != nil {
		log.Fatal(err)
	}
	log.Println("bookings are stored in PostgreSQL")
	return booking.NewPostgresStore(pool), pool.Close
}

func main() {
	store, closeStore := newStore(context.Background())
	defer closeStore()
	mux := http.NewServeMux()

	// Serve static files
	fs := http.FileServer(http.Dir("./web"))
	mux.Handle("GET /static/", http.StripPrefix("/static/", fs))

	mux.HandleFunc("GET /api/hello", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"message": "สวัสดีจาก Go!"})
	})

	mux.HandleFunc("GET /api/tables/{id}/bookings", func(w http.ResponseWriter, r *http.Request) {
		id, ok := tableID(r)
		if !ok {
			writeError(w, http.StatusBadRequest, "table id must be a positive number")
			return
		}
		list, err := store.List(r.Context(), id)
		if err != nil {
			log.Printf("list bookings: %v", err)
			writeError(w, http.StatusInternalServerError, "could not read bookings")
			return
		}
		writeJSON(w, http.StatusOK, list)
	})

	mux.HandleFunc("POST /api/tables/{id}/bookings", func(w http.ResponseWriter, r *http.Request) {
		id, ok := tableID(r)
		if !ok {
			writeError(w, http.StatusBadRequest, "table id must be a positive number")
			return
		}
		var req bookRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "body must be JSON with name, partySize, start and end (RFC 3339)")
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			writeError(w, http.StatusBadRequest, "name is required")
			return
		}

		b, err := store.Book(r.Context(), booking.Request{
			TableID:   id,
			Name:      strings.TrimSpace(req.Name),
			PartySize: req.PartySize,
			Start:     req.Start,
			End:       req.End,
		})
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
	})

	// Serve index.html only for the home page; anything else unknown is a 404.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "./web/index.html")
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("Server running on http://localhost:%s", port)
	if err := http.ListenAndServe(":"+port, mux); err != nil {
		log.Print(err)
	}
}
