package httpapi

import (
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/payment"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// Status says which HTTP status an error from the stores becomes, and the
// message to show. Unknown errors are 500 with a general message; their
// detail goes to the log only. The web pages use it too.
func Status(err error) (int, string) {
	var (
		rule    *booking.RuleError
		state   *payment.StateError
		invalid *auth.ValidationError
		tooSoon *auth.TooSoonError
		limit   *LimitError
	)
	switch {
	case errors.Is(err, auth.ErrBadCredentials):
		return http.StatusUnauthorized, err.Error()
	case errors.Is(err, errBot):
		return http.StatusBadRequest, err.Error()
	case errors.As(err, &limit):
		return http.StatusTooManyRequests, err.Error()
	case errors.Is(err, booking.ErrConflict),
		errors.Is(err, auth.ErrEmailTaken),
		errors.Is(err, auth.ErrStudentEmailTaken),
		errors.Is(err, auth.ErrOwnRole),
		errors.As(err, &state):
		return http.StatusConflict, err.Error()
	case errors.Is(err, booking.ErrInvalidTime),
		errors.Is(err, booking.ErrPartySize),
		errors.Is(err, auth.ErrCodeWrong),
		errors.Is(err, auth.ErrNotUniversityEmail),
		errors.As(err, &rule),
		errors.As(err, &invalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, booking.ErrTableNotFound),
		errors.Is(err, booking.ErrNotFound),
		errors.Is(err, booking.ErrGameNotFound),
		errors.Is(err, payment.ErrNotFound),
		errors.Is(err, auth.ErrUserNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, payment.ErrNotYours), errors.As(err, new(*Forbidden)):
		return http.StatusForbidden, err.Error()
	case errors.Is(err, payment.ErrHoldExpired),
		errors.Is(err, auth.ErrCodeExpired),
		errors.Is(err, auth.ErrCodeTooManyTries):
		return http.StatusGone, err.Error()
	case errors.As(err, &tooSoon):
		return http.StatusTooManyRequests, err.Error()
	}
	return http.StatusInternalServerError, "something went wrong on our side; please try again"
}

// fail answers with the status Status picks, logging what is unexpected.
func fail(w http.ResponseWriter, r *http.Request, err error) {
	code, msg := Status(err)
	var tooSoon *auth.TooSoonError
	if errors.As(err, &tooSoon) {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(tooSoon.Wait.Seconds()))))
	}
	var limit *LimitError
	if errors.As(err, &limit) {
		retryAfter(w, limit.Wait)
	}
	if code == http.StatusInternalServerError {
		log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	}
	writeError(w, code, msg)
}

// readJSON decodes a small JSON body into v and refuses fields v does not
// have, so a typo such as "partysize" is reported instead of ignored.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "body is not valid JSON for this request: "+err.Error())
		return false
	}
	return true
}

func pathID(r *http.Request) (int, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	return id, err == nil && id > 0
}

func badID(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, "id must be a positive number")
}

// idempotencyKey reads the Idempotency-Key header, which must be a UUID.
func idempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	k := r.Header.Get("Idempotency-Key")
	if len(k) != 36 || k[8] != '-' || k[13] != '-' || k[18] != '-' || k[23] != '-' {
		writeError(w, http.StatusBadRequest, "send an Idempotency-Key header holding a UUID, the same one when retrying")
		return "", false
	}
	return k, true
}

// parseTime reads an RFC 3339 time from the query string.
func parseTime(r *http.Request, name string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, r.URL.Query().Get(name))
	return t, err == nil
}
