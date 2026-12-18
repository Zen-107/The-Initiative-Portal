// Package httpapi turns HTTP requests into calls on the booking and auth
// stores. It owns routing, cookies, permissions and JSON; the rules about
// bookings and accounts live in their own packages.
package httpapi

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/mail"
)

// Bookings is what the API needs from a booking store. PostgresStore has it.
type Bookings interface {
	Book(ctx context.Context, req booking.Request) (booking.Booking, error)
	List(ctx context.Context, tableID int) ([]booking.Booking, error)
	ListByUser(ctx context.Context, userID int64) ([]booking.Booking, error)
}

// Users is what the API needs from the account store. auth.Store has it.
type Users interface {
	Register(ctx context.Context, in auth.Signup) (auth.User, error)
	Login(ctx context.Context, email, password string) (auth.User, error)
	NewSession(ctx context.Context, userID int64, userAgent, ip string) (string, time.Time, error)
	UserBySession(ctx context.Context, token string) (auth.User, error)
	EndSession(ctx context.Context, token string) error
	IssueCode(ctx context.Context, userID int64, purpose auth.Purpose, email string) (string, error)
	VerifyEmail(ctx context.Context, userID int64, code string) (auth.User, error)
}

type Config struct {
	Bookings Bookings
	Users    Users
	Mailer   mail.Mailer
	// SecureCookies adds the Secure flag so the browser only sends the
	// session cookie over HTTPS. Turn it on everywhere except localhost.
	SecureCookies bool
	// WebDir holds index.html and the static files.
	WebDir string
}

type server struct {
	Config
	logins *auth.Limiter
}

// New builds the whole HTTP handler.
func New(cfg Config) http.Handler {
	s := &server{
		Config: cfg,
		// 5 wrong passwords for one email from one address, then wait 15 minutes.
		logins: auth.NewLimiter(5, 15*time.Minute),
	}

	mux := http.NewServeMux()

	fs := http.FileServer(http.Dir(cfg.WebDir))
	mux.Handle("GET /static/", http.StripPrefix("/static/", fs))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, cfg.WebDir+"/index.html")
	})
	mux.HandleFunc("GET /api/hello", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"message": "สวัสดีจาก Go!"})
	})

	mux.HandleFunc("POST /api/auth/register", s.register)
	mux.HandleFunc("POST /api/auth/login", s.login)
	mux.HandleFunc("POST /api/auth/logout", s.logout)
	mux.Handle("GET /api/auth/me", s.requireLogin(s.me))
	mux.Handle("POST /api/auth/verify-email", s.requireLogin(s.verifyEmail))
	mux.Handle("POST /api/auth/verify-email/resend", s.requireLogin(s.resendVerifyEmail))

	mux.HandleFunc("GET /api/tables/{id}/bookings", s.listTableBookings)
	mux.Handle("POST /api/tables/{id}/bookings", s.requireLogin(s.createBooking))
	mux.Handle("GET /api/bookings/mine", s.requireLogin(s.myBookings))

	// CrossOriginProtection (Go 1.25) refuses POST, PUT and DELETE that a
	// browser sends from another site, using the Sec-Fetch-Site and Origin
	// headers. Together with the SameSite cookie this stops another website
	// from making a logged-in customer's browser book or log out in secret.
	return http.NewCrossOriginProtection().Handler(s.loadUser(mux))
}

// clientIP is the address the request came from. Behind a reverse proxy
// this would be the proxy; reading X-Forwarded-For safely is a deployment
// step (roadmap phase 6).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
