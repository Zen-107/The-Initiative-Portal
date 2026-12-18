package httpapi

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
)

const sessionCookie = "portal_session"

type ctxKey struct{}

// userFrom returns the logged-in user that loadUser found, if any.
func userFrom(ctx context.Context) (auth.User, bool) {
	u, ok := ctx.Value(ctxKey{}).(auth.User)
	return u, ok
}

// loadUser runs before every handler. When the request carries a valid
// session cookie it puts the user into the request context; otherwise the
// request carries on as anonymous.
func (s *server) loadUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err == nil && c.Value != "" {
			u, err := s.Users.UserBySession(r.Context(), c.Value)
			switch {
			case err == nil:
				r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, u))
			case errors.Is(err, auth.ErrNoSession):
				s.clearCookie(w) // expired or logged out elsewhere
			default:
				log.Printf("load session: %v", err)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// requireLogin answers 401 unless loadUser found a user.
func (s *server) requireLogin(h func(http.ResponseWriter, *http.Request, auth.User)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := userFrom(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, "please log in first")
			return
		}
		h(w, r, u)
	})
}

func (s *server) setCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,                 // page scripts cannot read it, so an XSS bug cannot steal it
		SameSite: http.SameSiteLaxMode, // not sent on POSTs that start on other sites
		Secure:   s.SecureCookies,
	})
}

func (s *server) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.SecureCookies,
	})
}

func (s *server) startSession(w http.ResponseWriter, r *http.Request, u auth.User) bool {
	token, expires, err := s.Users.NewSession(r.Context(), u.ID, r.UserAgent(), clientIP(r))
	if err != nil {
		log.Printf("new session for user %d: %v", u.ID, err)
		writeError(w, http.StatusInternalServerError, "could not log in")
		return false
	}
	s.setCookie(w, token, expires)
	return true
}

func (s *server) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"displayName"`
		Phone       string `json:"phone"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u, err := s.Users.Register(r.Context(), auth.Signup{
		Email: req.Email, Password: req.Password, DisplayName: req.DisplayName, Phone: req.Phone,
	})
	var bad *auth.ValidationError
	switch {
	case errors.As(err, &bad):
		writeError(w, http.StatusBadRequest, bad.Msg)
		return
	case errors.Is(err, auth.ErrEmailTaken):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		log.Printf("register: %v", err)
		writeError(w, http.StatusInternalServerError, "could not create account")
		return
	}
	// Signing up logs you in, so the next step can be booking straight away.
	if s.startSession(w, r, u) {
		writeJSON(w, http.StatusCreated, u)
	}
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}

	key := strings.ToLower(strings.TrimSpace(req.Email)) + "|" + clientIP(r)
	if blocked, wait := s.logins.Blocked(key); blocked {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "too many wrong passwords, try again later")
		return
	}

	u, err := s.Users.Login(r.Context(), req.Email, req.Password)
	if errors.Is(err, auth.ErrBadCredentials) {
		s.logins.Fail(key)
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	if err != nil {
		log.Printf("login: %v", err)
		writeError(w, http.StatusInternalServerError, "could not log in")
		return
	}
	s.logins.Reset(key)
	if s.startSession(w, r, u) {
		writeJSON(w, http.StatusOK, u)
	}
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		if err := s.Users.EndSession(r.Context(), c.Value); err != nil {
			log.Printf("logout: %v", err)
		}
	}
	s.clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) me(w http.ResponseWriter, r *http.Request, u auth.User) {
	writeJSON(w, http.StatusOK, u)
}
