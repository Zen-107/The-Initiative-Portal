// Package httpapi turns HTTP requests into calls on the booking, payment
// and auth stores. It owns routing, cookies, permissions and JSON; the
// rules themselves live in those packages.
package httpapi

import (
	"net"
	"net/http"
	"strings"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/mail"
	"github.com/Zen-107/The-Initiative-Portal/internal/payment"
)

type Config struct {
	Bookings *booking.PostgresStore
	Users    *auth.Store
	Payments *payment.Service
	Mailer   mail.Mailer
	// SecureCookies adds the Secure flag so the browser only sends the
	// session cookie over HTTPS. Turn it on everywhere except localhost.
	SecureCookies bool
	// TrustProxy reads the client address from X-Forwarded-For. Turn it on
	// only behind a reverse proxy that sets that header, or anyone could
	// pretend to come from any address and dodge the login limit.
	TrustProxy bool
}

type server struct {
	Config
	guard *guard
}

// Handler is the website and the API, plus the user loading that every
// page and API call needs.
type Handler struct {
	Mux *http.ServeMux
	s   *server
}

// New builds the website and the API on one mux. The templates are
// embedded in the binary, so a template that does not parse is a bug in
// this build and New panics, which every test run catches.
func New(cfg Config) *Handler {
	s := &server{
		Config: cfg,
		guard:  newGuard(),
	}
	mux := http.NewServeMux()
	s.routes(mux)
	p, err := loadPages(s)
	if err != nil {
		panic("load templates: " + err.Error())
	}
	p.routes(mux)
	return &Handler{Mux: mux, s: s}
}

// ServeHTTP runs every request through the user loader and the
// cross-origin check.
//
// CrossOriginProtection (Go 1.25) refuses POST, PUT and DELETE that a
// browser sends from another site, using the Sec-Fetch-Site and Origin
// headers. Together with the SameSite cookie this stops another website
// from making a logged-in customer's browser book or pay in secret.
// Webhooks come from the provider's servers, not a browser, so they send
// neither header and pass.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	securityHeaders(http.NewCrossOriginProtection().Handler(h.s.loadUser(h.Mux))).ServeHTTP(w, r)
}

func (s *server) routes(mux *http.ServeMux) {
	login, staff, admin := s.requireLogin, s.requireRole(auth.RoleStaff, auth.RoleAdmin), s.requireRole(auth.RoleAdmin)

	// Accounts
	mux.HandleFunc("POST /api/auth/register", s.register)
	mux.HandleFunc("POST /api/auth/login", s.login)
	mux.HandleFunc("POST /api/auth/logout", s.logout)
	mux.Handle("GET /api/auth/me", login(s.me))
	mux.Handle("POST /api/auth/verify-email", login(s.verifyEmail))
	mux.Handle("POST /api/auth/verify-email/resend", login(s.resendVerifyEmail))
	mux.HandleFunc("POST /api/auth/password/forgot", s.forgotPassword)
	mux.HandleFunc("POST /api/auth/password/reset", s.resetPassword)
	mux.Handle("POST /api/me/student", login(s.startStudent))
	mux.Handle("POST /api/me/student/verify", login(s.verifyStudent))

	// The shop, open to everyone
	mux.HandleFunc("GET /api/tables", s.listTables)
	mux.HandleFunc("GET /api/shop/hours", s.shopHours)
	mux.HandleFunc("GET /api/availability", s.availability)
	mux.HandleFunc("GET /api/games", s.listGames)
	mux.HandleFunc("GET /api/games/{id}", s.getGame)
	mux.HandleFunc("GET /api/tables/{id}/bookings", s.listTableBookings)

	// Customers
	mux.Handle("POST /api/tables/{id}/bookings", login(s.createBooking))
	mux.Handle("GET /api/bookings/mine", login(s.myBookings))
	mux.Handle("GET /api/bookings/{id}", login(s.getBooking))
	mux.Handle("POST /api/bookings/{id}/pay", login(s.payDeposit))
	mux.Handle("POST /api/bookings/{id}/cancel", login(s.cancelBooking))
	mux.Handle("POST /api/payments/{id}/simulate", login(s.simulatePayment))
	mux.HandleFunc("POST /api/webhooks/{provider}", s.webhook)

	// Staff
	mux.Handle("GET /api/admin/bookings", staff(s.dayBookings))
	mux.Handle("POST /api/admin/bookings/{id}/cash", staff(s.recordCash))
	mux.Handle("POST /api/admin/bookings/{id}/status", staff(s.moveBooking))
	mux.Handle("GET /api/admin/refunds", staff(s.unfinishedRefunds))
	mux.Handle("POST /api/admin/refunds/{id}/finish", staff(s.finishRefund))
	mux.Handle("GET /api/admin/audit", staff(s.auditLog))

	// Admin
	mux.Handle("GET /api/admin/users", admin(s.listUsers))
	// Staff look up customers at the counter and confirm student cards.
	mux.Handle("GET /api/staff/customers", staff(s.listUsers))
	// Staff look after the games on the shelf, and keep a table for a
	// party that wants to play longer.
	mux.Handle("GET /api/staff/games", staff(s.listAllGames))
	mux.Handle("POST /api/staff/games", staff(s.saveGame))
	mux.Handle("PUT /api/staff/games/{id}", staff(s.saveGame))
	mux.Handle("POST /api/staff/bookings/{id}/extend", staff(s.extendBooking))
	mux.Handle("POST /api/staff/tables/{id}/walk-in", staff(s.walkIn))
	mux.Handle("POST /api/staff/customers/{id}/student", staff(s.markStudent))
	mux.Handle("DELETE /api/staff/customers/{id}/student", staff(s.clearStudent))
	mux.Handle("PUT /api/admin/users/{id}/role", admin(s.setRole))
	mux.Handle("GET /api/admin/tables", admin(s.allTables))
	mux.Handle("POST /api/admin/tables", admin(s.saveTable))
	mux.Handle("PUT /api/admin/tables/{id}", admin(s.saveTable))
	mux.Handle("PUT /api/admin/hours", admin(s.setHours))
	mux.Handle("POST /api/admin/closures", admin(s.addClosure))
	mux.Handle("DELETE /api/admin/closures/{id}", admin(s.removeClosure))
	mux.Handle("GET /api/admin/report", admin(s.report))
}

// clientIP is the address the request came from.
func (s *server) clientIP(r *http.Request) string {
	if s.TrustProxy {
		// The proxy appends the address it saw as the last entry; earlier
		// entries came from the client and could be made up.
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
