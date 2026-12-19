package httpapi

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
)

// Staff work in the back office: they log in to it, see the shop only as a
// preview, and cannot book tables for themselves.
func TestStaffBackOffice(t *testing.T) {
	open, _ := newServer(t)
	staff, cust := open(), open()

	code, loc, _ := staff.form("/login", url.Values{"email": {"staff@portal.test"}, "password": {"staff-dev-pass"}, "next": {"/book"}})
	if code != 303 || loc != "/admin" {
		t.Fatalf("staff login went to %d %s, want /admin", code, loc)
	}
	board := staff.must(200, "GET", "/admin", "")
	if !strings.Contains(board, "ภาพรวมวันนี้") || !strings.Contains(board, "bo-side") || strings.Contains(board, "การจองของฉัน") {
		t.Error("board is not drawn in the back-office layout")
	}
	if home := staff.must(200, "GET", "/", ""); !strings.Contains(home, "กลับไปหลังร้าน") {
		t.Error("staff on the home page should see the preview bar")
	}
	if code, loc, _ := staff.form("/book", url.Values{"table": {"1"}, "date": {day}, "start": {"18:00"}, "hours": {"2"}, "party": {"2"}}); code != 422 {
		t.Errorf("staff booking: %d %s, want 422", code, loc)
	}

	code, loc, _ = cust.form("/login", url.Values{"email": {"customer@portal.test"}, "password": {"customer-dev-pass"}, "next": {"/book"}})
	if code != 303 || loc != "/book" {
		t.Errorf("customer login went to %d %s, want /book", code, loc)
	}
	if home := cust.must(200, "GET", "/", ""); strings.Contains(home, "กลับไปหลังร้าน") {
		t.Error("customers must not see the preview bar")
	}
}

// Right after a code is sent, "send a new code" is switched off and counts
// down, instead of failing only after it is pressed.
func TestVerifyCountdown(t *testing.T) {
	open, _ := newServer(t)
	c := open()
	if code, loc, _ := c.form("/register", url.Values{"email": {"new@example.com"}, "password": {"long-enough-pass"}, "name": {"ทดสอบ"}}); code != 303 {
		t.Fatalf("register: %d %s", code, loc)
	}
	page := c.must(200, "GET", "/verify", "")
	if !strings.Contains(page, "ส่งรหัสใหม่ได้ในอีก") || !strings.Contains(page, "disabled") {
		t.Error("resend button should be off and show the seconds left")
	}
}

// withDeposit turns the deposit on for one test, as if the shop asked for
// pct percent up front, and turns it back off when the test ends.
func withDeposit(t *testing.T, pct int) {
	old := booking.DepositPercent
	booking.DepositPercent = pct
	t.Cleanup(func() { booking.DepositPercent = old })
}

// With no deposit the customer pays at the counter: staff press one button
// that takes the cash still owed and marks the booking finished.
func TestPayAtCounterAndSettle(t *testing.T) {
	open, _ := newServer(t)
	cust, staff := open(), open()
	cust.must(200, "POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`)
	staff.must(200, "POST", "/api/auth/login", `{"email":"staff@portal.test","password":"staff-dev-pass"}`)

	var b booking.Booking
	json.Unmarshal([]byte(cust.must(201, "POST", "/api/tables/1/bookings", `{"partySize":2,`+evening+`}`)), &b)
	if b.Status != booking.StatusConfirmed || b.DepositAmount != 0 {
		t.Fatalf("booking should be confirmed with no deposit: %+v", b)
	}
	staff.must(200, "POST", fmt.Sprintf("/api/admin/bookings/%d/status", b.ID), `{"status":"checked_in"}`)
	code, loc, _ := staff.form(fmt.Sprintf("/admin/bookings/%d/settle", b.ID), url.Values{"from": {"board"}})
	if code != 303 || !strings.HasPrefix(loc, "/admin") {
		t.Fatalf("settle: %d %s", code, loc)
	}
	var got struct {
		Booking booking.Booking `json:"booking"`
	}
	json.Unmarshal([]byte(cust.must(200, "GET", fmt.Sprintf("/api/bookings/%d", b.ID), "")), &got)
	if got.Booking.Status != booking.StatusCompleted || got.Booking.PaidAmount != b.TotalAmount {
		t.Errorf("after settle: %+v, want completed and paid %d", got.Booking, b.TotalAmount)
	}
}
