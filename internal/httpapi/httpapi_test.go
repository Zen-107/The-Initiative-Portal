package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/database/dbtest"
	"github.com/Zen-107/The-Initiative-Portal/internal/payment"
)

// inbox stands in for the mail server and keeps every message sent.
type inbox struct {
	mu   sync.Mutex
	sent map[string][]string // address: subjects, oldest first
}

func (in *inbox) Send(_ context.Context, to, subject, _ string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.sent[to] = append(in.sent[to], subject)
	return nil
}

var sixDigits = regexp.MustCompile(`\d{6}`)

// code returns the code in the newest email sent to an address.
func (in *inbox) code(t *testing.T, to string) string {
	t.Helper()
	in.mu.Lock()
	defer in.mu.Unlock()
	list := in.sent[to]
	if len(list) == 0 {
		t.Fatalf("no email sent to %s", to)
	}
	return sixDigits.FindString(list[len(list)-1])
}

// client is one browser: it keeps its own cookies.
type client struct {
	t    *testing.T
	base string
	http *http.Client
}

func newServer(t *testing.T) (func() *client, *inbox) {
	pool := dbtest.New(t)
	mails := &inbox{sent: map[string][]string{}}
	users, err := auth.NewStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(Config{
		Bookings: booking.NewPostgresStore(pool),
		Users:    users,
		Payments: payment.NewService(pool, payment.Demo{Secret: []byte("test-secret")}),
		Mailer:   mails,
	}))
	t.Cleanup(srv.Close)
	return func() *client {
		jar, _ := cookiejar.New(nil)
		return &client{t: t, base: srv.URL, http: &http.Client{Jar: jar}}
	}, mails
}

// do sends a request and returns the status and the body as text.
func (c *client) do(method, path, body string, headers ...string) (int, string) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (c *client) must(want int, method, path, body string) string {
	c.t.Helper()
	got, text := c.do(method, path, body)
	if got != want {
		c.t.Fatalf("%s %s: got %d %s, want %d", method, path, got, text, want)
	}
	return text
}

// day is one week from today in Bangkok, so bookings are always in the future.
var day = time.Now().In(booking.Bangkok).AddDate(0, 0, 7).Format("2006-01-02")

var evening = `"start":"` + day + `T18:00:00+07:00","end":"` + day + `T21:00:00+07:00"`

func TestBookingNeedsLoginAndHidesNames(t *testing.T) {
	open, mails := newServer(t)
	ploy, anon, staff := open(), open(), open()

	anon.must(401, "POST", "/api/tables/1/bookings", `{"partySize":2,`+evening+`}`)
	anon.must(401, "GET", "/api/auth/me", "")

	ploy.must(201, "POST", "/api/auth/register", `{"email":"ploy@example.com","password":"board-games","displayName":"พลอย"}`)
	me := ploy.must(200, "GET", "/api/auth/me", "")
	if !strings.Contains(me, `"role":"customer"`) || !strings.Contains(me, `"emailVerified":false`) {
		t.Errorf("me: %s", me)
	}

	// No booking until the emailed code is entered.
	ploy.must(403, "POST", "/api/tables/1/bookings", `{"partySize":2,`+evening+`}`)
	ploy.must(200, "POST", "/api/auth/verify-email", `{"code":"`+mails.code(t, "ploy@example.com")+`"}`)

	var b booking.Booking
	json.Unmarshal([]byte(ploy.must(201, "POST", "/api/tables/1/bookings", `{"partySize":2,`+evening+`}`)), &b)
	if b.UserID == 0 || b.Name != "พลอย" {
		t.Errorf("booking not tied to the account: %+v", b)
	}

	// A customer may not book under someone else's name.
	ploy.must(403, "POST", "/api/tables/2/bookings", `{"name":"someone","partySize":2,`+evening+`}`)

	// Anyone can see the table is taken, but not by whom.
	public := anon.must(200, "GET", "/api/tables/1/bookings", "")
	if strings.Contains(public, "พลอย") || !strings.Contains(public, `"start"`) {
		t.Errorf("public list should show times only: %s", public)
	}

	// Staff see everything and can book for a walk-in customer.
	staff.must(200, "POST", "/api/auth/login", `{"email":"staff@portal.test","password":"staff-dev-pass"}`)
	if full := staff.must(200, "GET", "/api/tables/1/bookings", ""); !strings.Contains(full, "พลอย") {
		t.Errorf("staff list should show names: %s", full)
	}
	var walkIn booking.Booking
	json.Unmarshal([]byte(staff.must(201, "POST", "/api/tables/2/bookings", `{"name":"ลูกค้าโทรมา","partySize":2,`+evening+`}`)), &walkIn)
	if walkIn.UserID != 0 || walkIn.Name != "ลูกค้าโทรมา" {
		t.Errorf("walk-in booking: %+v", walkIn)
	}

	var mine []booking.Booking
	json.Unmarshal([]byte(ploy.must(200, "GET", "/api/bookings/mine", "")), &mine)
	if len(mine) != 1 || mine[0].ID != b.ID {
		t.Errorf("my bookings: %+v", mine)
	}

	ploy.must(204, "POST", "/api/auth/logout", "")
	ploy.must(401, "GET", "/api/auth/me", "")
}

func TestLoginLimit(t *testing.T) {
	open, _ := newServer(t)
	c := open()
	wrong := `{"email":"customer@portal.test","password":"wrong-password"}`
	for i := 0; i < 5; i++ {
		c.must(401, "POST", "/api/auth/login", wrong)
	}
	// Even the right password is refused until the window ends.
	got, _ := c.do("POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`)
	if got != http.StatusTooManyRequests {
		t.Errorf("6th attempt: got %d, want 429", got)
	}
}

func TestRegisterErrors(t *testing.T) {
	open, _ := newServer(t)
	c := open()
	c.must(400, "POST", "/api/auth/register", `{"email":"not-an-email","password":"board-games","displayName":"x"}`)
	c.must(400, "POST", "/api/auth/register", `{"email":"a@example.com","password":"short","displayName":"x"}`)
	c.must(400, "POST", "/api/auth/register", `{"email":"a@example.com","password":"board-games","displayName":"x","role":"admin"}`)
	c.must(409, "POST", "/api/auth/register", `{"email":"Customer@Portal.test","password":"board-games","displayName":"x"}`)
}

// A form on another website must not be able to post with the customer's cookie.
func TestCrossSiteBlocked(t *testing.T) {
	open, _ := newServer(t)
	c := open()
	c.must(200, "POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`)
	got, _ := c.do("POST", "/api/tables/1/bookings", `{"partySize":2,`+evening+`}`,
		"Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example")
	if got != http.StatusForbidden {
		t.Errorf("cross-site POST: got %d, want 403", got)
	}
}

func TestVerifyEmailErrors(t *testing.T) {
	open, mails := newServer(t)
	c := open()
	c.must(201, "POST", "/api/auth/register", `{"email":"ploy@example.com","password":"board-games","displayName":"พลอย"}`)
	code := mails.code(t, "ploy@example.com")

	// A new code within the first minute is refused, with the wait in Retry-After.
	if got, _ := c.do("POST", "/api/auth/verify-email/resend", ""); got != http.StatusTooManyRequests {
		t.Errorf("resend at once: got %d, want 429", got)
	}

	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	c.must(400, "POST", "/api/auth/verify-email", `{"code":"`+wrong+`"}`)
	c.must(200, "POST", "/api/auth/verify-email", `{"code":"`+code+`"}`)
	c.must(409, "POST", "/api/auth/verify-email/resend", "")

	// Not logged in: nothing to verify.
	open().must(401, "POST", "/api/auth/verify-email", `{"code":"`+code+`"}`)
}
