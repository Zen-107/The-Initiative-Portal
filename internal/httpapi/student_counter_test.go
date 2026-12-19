package httpapi

import (
	"net/url"
	"strings"
	"testing"
)

// Staff confirm a student card at the counter; customers cannot do it themselves.
func TestStaffConfirmsStudentAtCounter(t *testing.T) {
	open, _ := newServer(t)
	c, staff := open(), open()
	c.must(200, "POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`)
	staff.must(200, "POST", "/api/auth/login", `{"email":"staff@portal.test","password":"staff-dev-pass"}`)

	me := c.must(200, "GET", "/api/auth/me", "")
	if strings.Contains(me, "studentUntil") {
		t.Fatal("customer starts as a student")
	}
	id := strings.SplitN(strings.SplitN(me, `"id":`, 2)[1], ",", 2)[0]

	c.must(403, "POST", "/api/staff/customers/"+id+"/student", "")

	page := staff.must(200, "GET", "/admin/customers?q=customer", "")
	if !strings.Contains(page, "ยืนยันนักศึกษาหน้าร้าน") {
		t.Fatal("staff page has no confirm button")
	}
	if code, loc, _ := staff.form("/admin/customers/"+id+"/student", url.Values{"do": {"confirm"}, "q": {"customer"}}); code != 303 || !strings.Contains(loc, "studentok") {
		t.Fatalf("confirm: %d %s", code, loc)
	}
	if !strings.Contains(c.must(200, "GET", "/api/auth/me", ""), "studentUntil") {
		t.Error("customer is not a student after staff confirmed")
	}
	if !strings.Contains(staff.must(200, "GET", "/admin/audit", ""), "ยืนยันนักศึกษาหน้าร้าน") {
		t.Error("audit log does not show the counter confirmation")
	}

	staff.must(200, "DELETE", "/api/staff/customers/"+id+"/student", "")
	if strings.Contains(c.must(200, "GET", "/api/auth/me", ""), `"studentUntil":"2`) {
		t.Error("student price still on after staff cleared it")
	}
}
