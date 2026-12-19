package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A wrong password on the login page says so in Thai. It used to say
// "the system is broken", which sent customers to call the shop.
func TestLoginPageWrongPassword(t *testing.T) {
	open, _ := newServer(t)
	c := open()
	code, _, body := c.form("/login", url.Values{"email": {"customer@portal.test"}, "password": {"not-my-password"}})
	if code != 422 || !strings.Contains(body, "อีเมลหรือรหัสผ่านไม่ถูกต้อง") || strings.Contains(body, "ระบบขัดข้อง") {
		t.Errorf("wrong password page: %d, want the Thai wrong password message", code)
	}
}

// A bot that changes its address on every try still cannot keep guessing
// one account: after 10 wrong passwords from anywhere, that email waits.
func TestGuardEmailFromManyAddresses(t *testing.T) {
	g := newGuard()
	for i := 0; i < 10; i++ {
		if g.loginWait("a@x.test", fmt.Sprint("10.0.0.", i)) > 0 {
			t.Fatalf("blocked after %d tries", i)
		}
		g.loginFailed("a@x.test", fmt.Sprint("10.0.0.", i))
	}
	if g.loginWait("a@x.test", "10.0.0.99") == 0 {
		t.Error("a new address could keep guessing the same email")
	}
	if g.loginWait("b@x.test", "10.0.0.99") != 0 {
		t.Error("another email is blocked too")
	}
}

// One address trying a password list against many accounts is stopped
// after 30 wrong passwords, even though each email failed only once.
func TestLoginLimitAcrossEmails(t *testing.T) {
	open, _ := newServer(t)
	c := open()
	for i := 0; i < 30; i++ {
		c.must(401, "POST", "/api/auth/login", fmt.Sprintf(`{"email":"guess%d@example.com","password":"password123"}`, i))
	}
	if got, _ := c.do("POST", "/api/auth/login", `{"email":"customer@portal.test","password":"customer-dev-pass"}`); got != http.StatusTooManyRequests {
		t.Errorf("after 30 wrong emails from one address: got %d, want 429", got)
	}
}

func TestSignupAndForgotLimits(t *testing.T) {
	open, _ := newServer(t)
	c := open()
	for i := 0; i < 5; i++ {
		c.must(201, "POST", "/api/auth/register", fmt.Sprintf(`{"email":"new%d@example.com","password":"board-games","displayName":"x"}`, i))
	}
	c.must(429, "POST", "/api/auth/register", `{"email":"new9@example.com","password":"board-games","displayName":"x"}`)

	for i := 0; i < 5; i++ {
		c.must(202, "POST", "/api/auth/password/forgot", `{"email":"customer@portal.test"}`)
	}
	c.must(429, "POST", "/api/auth/password/forgot", `{"email":"customer@portal.test"}`)
}

// The hidden field is filled only by bots; a person never sees it.
func TestHoneypot(t *testing.T) {
	open, _ := newServer(t)
	c := open()
	code, _, body := c.form("/register", url.Values{"email": {"bot@example.com"}, "password": {"board-games"}, "name": {"bot"}, "website": {"http://spam.example"}})
	if code != 422 || !strings.Contains(body, "ส่งฟอร์มไม่สำเร็จ") {
		t.Errorf("bot sign-up: %d", code)
	}
	code, _, _ = c.form("/login", url.Values{"email": {"customer@portal.test"}, "password": {"customer-dev-pass"}, "website": {"x"}})
	if code != 422 {
		t.Errorf("bot login with the right password: %d, want refused", code)
	}
	// The same forms without the field work for people.
	if code, _, _ := c.form("/login", url.Values{"email": {"customer@portal.test"}, "password": {"customer-dev-pass"}}); code != 303 {
		t.Errorf("person login: %d", code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	open, _ := newServer(t)
	c := open()
	resp, err := c.http.Get(c.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy"} {
		if resp.Header.Get(h) == "" {
			t.Errorf("missing %s", h)
		}
	}
}
