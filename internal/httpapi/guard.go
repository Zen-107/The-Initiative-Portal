package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
)

// guard slows down password guessing and bots. Each limiter counts on its
// own, and an attempt is refused when any of them is full:
//
//   - pair:  wrong passwords for one email from one address. Stops someone
//     at one computer guessing one account.
//   - email: wrong passwords for one email from any address. Stops a bot
//     that changes address on every try to guess one account.
//   - ip:    wrong passwords from one address for any email. Stops a bot
//     that tries a leaked password list against many accounts.
//   - signup, forgot: every sign-up or "forgot password" request from one
//     address, wrong or not, so a bot cannot make thousands of accounts or
//     flood people's inboxes with codes.
//
// The email limit lets a stranger lock a real customer out for 15 minutes
// by typing wrong passwords on purpose. That is the usual trade-off: the
// customer can still get in at once through "forgot password", which does
// not go through this limit.
type guard struct {
	pair, email, ip *auth.Limiter
	signup, forgot  *auth.Limiter
}

func newGuard() *guard {
	return &guard{
		pair:   auth.NewLimiter(5, 15*time.Minute),
		email:  auth.NewLimiter(10, 15*time.Minute),
		ip:     auth.NewLimiter(30, 15*time.Minute),
		signup: auth.NewLimiter(5, time.Hour),
		forgot: auth.NewLimiter(5, 15*time.Minute),
	}
}

func normEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// loginWait is how long this email and address must wait before trying a
// password again, or 0.
func (g *guard) loginWait(email, ip string) time.Duration {
	var longest time.Duration
	for _, c := range []struct {
		l   *auth.Limiter
		key string
	}{{g.pair, email + "|" + ip}, {g.email, email}, {g.ip, ip}} {
		if blocked, wait := c.l.Blocked(c.key); blocked && wait > longest {
			longest = wait
		}
	}
	return longest
}

func (g *guard) loginFailed(email, ip string) {
	g.pair.Fail(email + "|" + ip)
	g.email.Fail(email)
	g.ip.Fail(ip)
}

// loginOK forgets this pair's mistakes. The address and email counts stay,
// so a bot that knows one real password cannot use it to reset its count.
func (g *guard) loginOK(email, ip string) { g.pair.Reset(email + "|" + ip) }

// take counts one attempt against l and says whether it is refused.
func take(l *auth.Limiter, key string) error {
	if blocked, wait := l.Blocked(key); blocked {
		return &LimitError{Wait: wait}
	}
	l.Fail(key)
	return nil
}

// LimitError means too many attempts came from one place; try again after Wait.
type LimitError struct{ Wait time.Duration }

func (e *LimitError) Error() string {
	return "too many attempts, please try again later"
}

// Minutes is the wait rounded up, for messages.
func (e *LimitError) Minutes() int { return int(e.Wait.Minutes()) + 1 }

// errBot means the hidden honeypot field was filled in. People never see
// that field, so only a bot that fills every box sends it. The message is
// plain on purpose: it tells a bot nothing about why.
var errBot = errors.New("the form could not be accepted, please try again")

// honeypot is the name of the hidden field on the sign-up, login and
// forgot password forms. It sounds like a real field so bots fill it.
const honeypot = "website"

func isBot(r *http.Request) bool { return r.PostFormValue(honeypot) != "" }

// securityHeaders asks the browser for the usual protections:
//   - nosniff: never guess a file's type, so an uploaded text file cannot
//     run as a script.
//   - frame-ancestors 'none' and X-Frame-Options: no other site may show
//     these pages inside a frame, which stops "clickjacking" (an invisible
//     page over a fake button).
//   - Referrer-Policy: other sites see only our domain, never full links.
//   - Content-Security-Policy: scripts only from this site and the pinned
//     htmx file, fonts only from Google Fonts. If someone ever slips HTML
//     into a page, the browser still refuses to run their script.
func securityHeaders(next http.Handler) http.Handler {
	csp := strings.Join([]string{
		"default-src 'self'",
		"script-src 'self' https://unpkg.com",
		"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com",
		"font-src 'self' https://fonts.gstatic.com",
		"img-src 'self' data:",
		"connect-src 'self'",
		"form-action 'self'",
		"frame-ancestors 'none'",
		"base-uri 'self'",
		"object-src 'none'",
	}, "; ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Content-Security-Policy", csp)
		// No form on this site needs more than a few kilobytes. Without a
		// cap, Go reads up to 10 MB of form data per request, which lets a
		// bot tie up memory cheaply.
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		next.ServeHTTP(w, r)
	})
}

func retryAfter(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
}
