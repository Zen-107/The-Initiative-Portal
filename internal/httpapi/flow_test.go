package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/payment"
)

func (c *client) mustKey(want int, method, path, body, key string) string {
	c.t.Helper()
	got, text := c.do(method, path, body, "Idempotency-Key", key)
	if got != want {
		c.t.Fatalf("%s %s: got %d %s, want %d", method, path, got, text, want)
	}
	return text
}

func TestForgotPassword(t *testing.T) {
	open, mails := newServer(t)
	c := open()

	// Same answer whether the account exists or not.
	c.must(202, "POST", "/api/auth/password/forgot", `{"email":"nobody@example.com"}`)
	c.must(202, "POST", "/api/auth/password/forgot", `{"email":"customer@portal.test"}`)
	code := mails.code(t, "customer@portal.test")

	c.must(400, "POST", "/api/auth/password/reset", `{"email":"customer@portal.test","code":"`+code+`","password":"short"}`)
	c.must(200, "POST", "/api/auth/password/reset", `{"email":"customer@portal.test","code":"`+code+`","password":"a-new-password"}`)
	c.must(200, "GET", "/api/auth/me", "") // logged in by the reset
	c.must(410, "POST", "/api/auth/password/reset", `{"email":"customer@portal.test","code":"`+code+`","password":"another-one-9"}`)

	other := open()
	other.must(401, "POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`)
	other.must(200, "POST", "/api/auth/login", `{"email":"customer@portal.test","password":"a-new-password"}`)
}

func TestStudentPrice(t *testing.T) {
	open, mails := newServer(t)
	c := open()
	c.must(200, "POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`)

	// Not a student yet: no student price.
	c.must(400, "POST", "/api/tables/1/bookings", `{"partySize":2,"studentCount":1,`+evening+`}`)
	c.must(400, "POST", "/api/me/student", `{"studentEmail":"me@gmail.com"}`)
	c.must(202, "POST", "/api/me/student", `{"studentEmail":"6512345@student.chula.ac.th"}`)
	me := c.must(200, "POST", "/api/me/student/verify", `{"code":"`+mails.code(t, "6512345@student.chula.ac.th")+`"}`)
	if !strings.Contains(me, `"studentEmail":"6512345@student.chula.ac.th"`) {
		t.Errorf("after verify: %s", me)
	}

	// A1: 60 baht, students 50. 1 of 2 is a student, 3 hours: (6000+5000)*3.
	var b booking.Booking
	json.Unmarshal([]byte(c.must(201, "POST", "/api/tables/1/bookings", `{"partySize":2,"studentCount":1,`+evening+`}`)), &b)
	if b.TotalAmount != 33000 || b.StudentCount != 1 {
		t.Errorf("student booking: %+v", b)
	}

	// Another account cannot use the same university email.
	d := open()
	d.must(201, "POST", "/api/auth/register", `{"email":"d@example.com","password":"board-games","displayName":"d"}`)
	d.must(409, "POST", "/api/me/student", `{"studentEmail":"6512345@student.chula.ac.th"}`)
}

func TestAdminRoles(t *testing.T) {
	open, _ := newServer(t)
	admin, staff, cust := open(), open(), open()
	admin.must(200, "POST", "/api/auth/login", `{"email":"admin@portal.test","password":"admin-dev-pass"}`)
	staff.must(200, "POST", "/api/auth/login", `{"email":"staff@portal.test","password":"staff-dev-pass"}`)
	cust.must(200, "POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`)

	cust.must(403, "GET", "/api/admin/users", "")
	staff.must(403, "GET", "/api/admin/users", "")
	staff.must(200, "GET", "/api/admin/bookings", "")
	cust.must(403, "GET", "/api/admin/bookings", "")

	var users []struct {
		ID    int64  `json:"id"`
		Email string `json:"email"`
	}
	json.Unmarshal([]byte(admin.must(200, "GET", "/api/admin/users?q=customer", "")), &users)
	if len(users) != 1 {
		t.Fatalf("search: %+v", users)
	}
	admin.must(400, "PUT", fmt.Sprintf("/api/admin/users/%d/role", users[0].ID), `{"role":"king"}`)
	admin.must(200, "PUT", fmt.Sprintf("/api/admin/users/%d/role", users[0].ID), `{"role":"staff"}`)

	// Changing the role logs the account out, so the new role applies at once.
	cust.must(401, "GET", "/api/auth/me", "")

	var me struct{ ID int64 }
	json.Unmarshal([]byte(admin.must(200, "GET", "/api/auth/me", "")), &me)
	admin.must(409, "PUT", fmt.Sprintf("/api/admin/users/%d/role", me.ID), `{"role":"customer"}`)

	if log := admin.must(200, "GET", "/api/admin/audit?entity=user", ""); !strings.Contains(log, "user.set_role") {
		t.Errorf("audit log: %s", log)
	}
}

func TestPayDepositAndCancel(t *testing.T) {
	withDeposit(t, 20)
	open, _ := newServer(t)
	cust, other, staff := open(), open(), open()
	cust.must(200, "POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`)
	staff.must(200, "POST", "/api/auth/login", `{"email":"staff@portal.test","password":"staff-dev-pass"}`)
	other.must(200, "POST", "/api/auth/login", `{"email":"admin@portal.test","password":"admin-dev-pass"}`)

	var b booking.Booking
	json.Unmarshal([]byte(cust.must(201, "POST", "/api/tables/1/bookings", `{"partySize":2,`+evening+`}`)), &b)
	path := fmt.Sprintf("/api/bookings/%d", b.ID)
	adminPath := fmt.Sprintf("/api/admin/bookings/%d", b.ID)

	cust.must(400, "POST", path+"/pay", "") // no Idempotency-Key
	key := payment.NewKey()
	var p1, p2 payment.Payment
	json.Unmarshal([]byte(cust.mustKey(200, "POST", path+"/pay", "", key)), &p1)
	json.Unmarshal([]byte(cust.mustKey(200, "POST", path+"/pay", "", key)), &p2)
	if p1.ID != p2.ID || p1.Amount != b.DepositAmount || p1.Instructions == "" {
		t.Fatalf("pressing pay twice must give one payment: %+v %+v", p1, p2)
	}

	cust.must(204, "POST", fmt.Sprintf("/api/payments/%d/simulate", p1.ID), "")
	var got struct {
		Booking  booking.Booking   `json:"booking"`
		Payments []payment.Payment `json:"payments"`
	}
	json.Unmarshal([]byte(cust.must(200, "GET", path, "")), &got)
	if got.Booking.Status != booking.StatusConfirmed || got.Booking.PaidAmount != b.DepositAmount {
		t.Fatalf("after paying: %+v", got.Booking)
	}
	// Paying again on a confirmed booking is refused.
	cust.mustKey(409, "POST", path+"/pay", "", payment.NewKey())

	// Staff: check in, take the rest in cash, complete.
	staff.must(409, "POST", adminPath+"/status", `{"status":"completed"}`)
	staff.must(200, "POST", adminPath+"/status", `{"status":"checked_in"}`)
	staff.mustKey(409, "POST", adminPath+"/cash", `{"kind":"balance","amount":999999}`, payment.NewKey())
	staff.must(409, "POST", adminPath+"/status", `{"status":"completed"}`) // still owes
	staff.mustKey(200, "POST", adminPath+"/cash",
		fmt.Sprintf(`{"kind":"balance","amount":%d}`, b.TotalAmount-b.DepositAmount), payment.NewKey())
	staff.must(200, "POST", adminPath+"/status", `{"status":"completed"}`)

	// A second booking, a week ahead: cancelling more than 24 hours before
	// gives the deposit back.
	var b2 booking.Booking
	json.Unmarshal([]byte(cust.must(201, "POST", "/api/tables/2/bookings", `{"partySize":2,`+evening+`}`)), &b2)
	path2 := fmt.Sprintf("/api/bookings/%d", b2.ID)
	var p payment.Payment
	json.Unmarshal([]byte(cust.mustKey(200, "POST", path2+"/pay", "", payment.NewKey())), &p)
	cust.must(204, "POST", fmt.Sprintf("/api/payments/%d/simulate", p.ID), "")

	cust.must(404, "GET", fmt.Sprintf("/api/bookings/%d", b2.ID+1000), "")
	other.must(200, "GET", path2, "") // admin is staff too
	var res payment.CancelResult
	json.Unmarshal([]byte(cust.must(200, "POST", path2+"/cancel", `{"reason":"ไม่ว่าง"}`)), &res)
	if res.Refunded != b2.DepositAmount {
		t.Errorf("cancel a week ahead: %+v", res)
	}
	cust.must(409, "POST", path2+"/cancel", "")
}
