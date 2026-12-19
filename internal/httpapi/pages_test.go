package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// form posts a browser form and does not follow the redirect, so the test
// can see where it leads.
func (c *client) form(path string, values url.Values) (int, string, string) {
	c.t.Helper()
	req, _ := http.NewRequest("POST", c.base+path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	noFollow := *c.http
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noFollow.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, resp.Header.Get("Location"), b.String()
}

// Every page draws for the people who may see it, so a template mistake
// fails here rather than in front of a customer.
func TestPagesRender(t *testing.T) {
	open, _ := newServer(t)
	anon, admin := open(), open()
	admin.must(200, "POST", "/api/auth/login", `{"email":"admin@portal.test","password":"admin-dev-pass"}`)

	for _, p := range []string{"/", "/games", "/games?players=4&level=2", "/book", "/book?date=" + day + "&start=18:00&hours=2&party=3&students=0", "/login", "/register", "/forgot"} {
		text := anon.must(200, "GET", p, "")
		// One night theme only, and no inline scripts: the CSP refuses them.
		if !strings.Contains(text, "/static/site.js") || strings.Contains(text, "data-theme") ||
			strings.Contains(text, "onclick=") || strings.Contains(text, "onsubmit=") || strings.Contains(text, "onchange=") {
			t.Errorf("%s: layout is not the night-only, script-free one", p)
		}
	}
	if code, _ := anon.do("GET", "/static/site.js", ""); code != 200 {
		t.Errorf("js: %d", code)
	}
	if code, _ := anon.do("GET", "/static/site.css", ""); code != 200 {
		t.Errorf("css: %d", code)
	}
	// Logged-out visitors are sent to the login page.
	if code, loc, _ := anon.form("/book", url.Values{}); code != 303 || !strings.HasPrefix(loc, "/login") {
		t.Errorf("anonymous booking: %d %s", code, loc)
	}

	for _, p := range []string{"/bookings", "/account", "/admin", "/admin/day?date=" + day, "/admin/day", "/admin/refunds", "/admin/audit",
		"/admin/users", "/admin/shop", "/admin/report", "/admin/games", "/admin/customers", "/book?date=" + day + "&start=18:00&hours=2&party=3&students=1"} {
		admin.must(200, "GET", p, "")
	}
}

var bookingLink = regexp.MustCompile(`^/bookings/(\d+)`)

func TestBookAndPayThroughPages(t *testing.T) {
	withDeposit(t, 20)
	open, _ := newServer(t)
	c, staff := open(), open()
	c.must(200, "POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`)
	staff.must(200, "POST", "/api/auth/login", `{"email":"staff@portal.test","password":"staff-dev-pass"}`)

	results := c.must(200, "GET", "/book?date="+day+"&start=18:00&hours=2&party=3&students=0", "")
	if !strings.Contains(results, "จองโต๊ะ A1") {
		t.Fatalf("A1 should be offered")
	}
	code, loc, body := c.form("/book", url.Values{"table": {"1"}, "date": {day}, "start": {"18:00"}, "hours": {"2"}, "party": {"3"}, "students": {"0"}})
	m := bookingLink.FindStringSubmatch(loc)
	if code != 303 || m == nil {
		t.Fatalf("book: %d %s %s", code, loc, body)
	}
	page := c.must(200, "GET", loc, "")
	if !strings.Contains(page, "รอจ่ายมัดจำ") {
		t.Errorf("booking page: status missing")
	}

	// The same table again shows a Thai error, not English.
	code, _, body = c.form("/book", url.Values{"table": {"1"}, "date": {day}, "start": {"19:00"}, "hours": {"2"}, "party": {"3"}})
	if code != 422 || !strings.Contains(body, "มีคนจองโต๊ะนี้ในช่วงเวลานี้ไปแล้ว") {
		t.Errorf("double booking: %d", code)
	}

	code, _, _ = c.form("/bookings/"+m[1]+"/pay", url.Values{"key": {"6f1c2b9e-3d4a-4f5b-8c7d-0e1f2a3b4c5d"}})
	if code != 303 {
		t.Fatalf("pay: %d", code)
	}
	page = c.must(200, "GET", "/bookings/"+m[1], "")
	pid := regexp.MustCompile(`/payments/(\d+)/simulate`).FindStringSubmatch(page)
	if pid == nil {
		t.Fatal("no simulate button")
	}
	if code, loc, _ := c.form("/payments/"+pid[1]+"/simulate", nil); code != 303 || !strings.Contains(loc, "paid") {
		t.Fatalf("simulate: %d %s", code, loc)
	}
	if page := c.must(200, "GET", "/bookings/"+m[1], ""); !strings.Contains(page, "ยืนยันแล้ว") {
		t.Error("not confirmed after paying")
	}

	// Staff check the customer in from the day page.
	code, _, _ = staff.form(fmt.Sprintf("/admin/bookings/%s/status", m[1]), url.Values{"status": {"checked_in"}, "date": {day}})
	if code != 303 {
		t.Errorf("check in: %d", code)
	}
	if page := staff.must(200, "GET", "/admin/day?date="+day, ""); !strings.Contains(page, "ลูกค้ากลับแล้ว") {
		t.Error("day page should offer to complete")
	}

	// Customers cannot open the back office.
	if code, _ := c.do("GET", "/admin", ""); code != 403 {
		t.Errorf("customer on /admin: %d", code)
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{"/book": "/book", "//evil.example": "/", "https://evil.example": "/", "/\\evil": "/", "": "/"} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBaht(t *testing.T) {
	for in, want := range map[int64]string{0: "0 บาท", 6000: "60 บาท", 123456: "1,234.56 บาท", 100000000: "1,000,000 บาท", -500: "-5 บาท"} {
		if got := baht(in); got != want {
			t.Errorf("baht(%d) = %q, want %q", in, got, want)
		}
	}
}
