package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/database/dbtest"
)

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Errorf("unexpected format %q", h)
	}
	if ok, err := CheckPassword("correct horse", h); !ok || err != nil {
		t.Errorf("right password rejected: %v %v", ok, err)
	}
	if ok, _ := CheckPassword("correct horsE", h); ok {
		t.Error("wrong password accepted")
	}
	h2, _ := HashPassword("correct horse")
	if h == h2 {
		t.Error("two hashes of one password are equal; the salt is not random")
	}
	if _, err := CheckPassword("x", "$2a$10$notargon"); err == nil {
		t.Error("expected an error for a hash in another format")
	}
}

func TestLimiter(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	l := NewLimiter(3, 10*time.Minute)
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if blocked, _ := l.Blocked("a"); blocked {
			t.Fatalf("blocked after %d failures, limit is 3", i)
		}
		l.Fail("a")
	}
	blocked, wait := l.Blocked("a")
	if !blocked || wait != 10*time.Minute {
		t.Fatalf("got blocked=%v wait=%v, want blocked for 10m", blocked, wait)
	}
	if blocked, _ := l.Blocked("b"); blocked {
		t.Error("another key is blocked too")
	}

	now = now.Add(10 * time.Minute)
	if blocked, _ := l.Blocked("a"); blocked {
		t.Error("still blocked after the window ended")
	}

	l.Fail("c")
	l.Fail("c")
	l.Reset("c")
	l.Fail("c")
	l.Fail("c")
	if blocked, _ := l.Blocked("c"); blocked {
		t.Error("Reset did not clear earlier failures")
	}
}

func TestSignupRules(t *testing.T) {
	good := Signup{Email: "a@b.co", Password: "12345678", DisplayName: "A"}
	cases := []struct {
		name string
		edit func(*Signup)
		ok   bool
	}{
		{"valid", func(*Signup) {}, true},
		{"spaces trimmed", func(s *Signup) { s.Email = "  a@b.co " }, true},
		{"thai password counts characters, not bytes", func(s *Signup) { s.Password = "รหัสผ่านยาว" }, true},
		{"not an email", func(s *Signup) { s.Email = "ab.co" }, false},
		{"email with a display name", func(s *Signup) { s.Email = "Bob <a@b.co>" }, false},
		{"short password", func(s *Signup) { s.Password = "1234567" }, false},
		{"no name", func(s *Signup) { s.DisplayName = "  " }, false},
	}
	for _, c := range cases {
		in := good
		c.edit(&in)
		_, err := in.check()
		if (err == nil) != c.ok {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
}

func TestStore(t *testing.T) {
	st, err := NewStore(dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	u, err := st.Register(ctx, Signup{Email: "Ploy@Example.com", Password: "board-games", DisplayName: "พลอย"})
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != RoleCustomer {
		t.Errorf("new account has role %q, want customer", u.Role)
	}

	// citext makes the email unique regardless of letter case.
	if _, err := st.Register(ctx, Signup{Email: "ploy@example.com", Password: "board-games", DisplayName: "x"}); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("duplicate email: got %v, want ErrEmailTaken", err)
	}

	if _, err := st.Login(ctx, "PLOY@example.com", "board-games"); err != nil {
		t.Errorf("login with other letter case: %v", err)
	}
	if _, err := st.Login(ctx, "ploy@example.com", "wrong-pass"); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("wrong password: got %v", err)
	}
	if _, err := st.Login(ctx, "nobody@example.com", "board-games"); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("unknown email: got %v", err)
	}

	token, _, err := st.NewSession(ctx, u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.UserBySession(ctx, token)
	if err != nil || got.ID != u.ID {
		t.Fatalf("session lookup: %+v %v", got, err)
	}
	if err := st.EndSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Errorf("after logout: got %v, want ErrNoSession", err)
	}

	// The seed's accounts can log in with the passwords in README.md.
	for email, pass := range map[string]string{
		"admin@portal.test":    "admin-dev-pass",
		"staff@portal.test":    "staff-dev-pass",
		"customer@portal.test": "customer-dev-pass",
	} {
		if _, err := st.Login(ctx, email, pass); err != nil {
			t.Errorf("seed account %s: %v", email, err)
		}
	}
}

func TestEmailCodes(t *testing.T) {
	pool := dbtest.New(t)
	st, err := NewStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	u, err := st.Register(ctx, Signup{Email: "ploy@example.com", Password: "board-games", DisplayName: "พลอย"})
	if err != nil {
		t.Fatal(err)
	}
	if u.EmailVerified {
		t.Fatal("a new account must start unverified")
	}

	code, err := st.IssueCode(ctx, u.ID, PurposeVerifyEmail, u.Email)
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
		t.Fatalf("code %q is not 6 digits", code)
	}

	// Asking again within a minute is refused.
	var soon *TooSoonError
	if _, err := st.IssueCode(ctx, u.ID, PurposeVerifyEmail, u.Email); !errors.As(err, &soon) || soon.Wait <= 0 {
		t.Errorf("second code at once: got %v, want TooSoonError", err)
	}

	if _, err := st.VerifyEmail(ctx, u.ID, wrongCode(code)); !errors.Is(err, ErrCodeWrong) {
		t.Errorf("wrong code: got %v", err)
	}
	got, err := st.VerifyEmail(ctx, u.ID, code)
	if err != nil || !got.EmailVerified {
		t.Fatalf("right code: %+v %v", got, err)
	}
	if _, err := st.VerifyEmail(ctx, u.ID, code); !errors.Is(err, ErrCodeExpired) {
		t.Errorf("same code twice: got %v, want ErrCodeExpired", err)
	}

	// A code that has run out of time is refused even when right.
	v, _ := st.Register(ctx, Signup{Email: "late@example.com", Password: "board-games", DisplayName: "late"})
	code, _ = st.IssueCode(ctx, v.ID, PurposeVerifyEmail, v.Email)
	pool.Exec(ctx, `UPDATE email_codes SET expires_at = now() - interval '1 second' WHERE user_id = $1`, v.ID)
	if _, err := st.VerifyEmail(ctx, v.ID, code); !errors.Is(err, ErrCodeExpired) {
		t.Errorf("expired code: got %v", err)
	}

	// After 5 wrong guesses even the right code is refused.
	w, _ := st.Register(ctx, Signup{Email: "guess@example.com", Password: "board-games", DisplayName: "guess"})
	code, _ = st.IssueCode(ctx, w.ID, PurposeVerifyEmail, w.Email)
	for i := 0; i < CodeMaxAttempts; i++ {
		if _, err := st.VerifyEmail(ctx, w.ID, wrongCode(code)); !errors.Is(err, ErrCodeWrong) {
			t.Fatalf("guess %d: got %v", i+1, err)
		}
	}
	if _, err := st.VerifyEmail(ctx, w.ID, code); !errors.Is(err, ErrCodeTooManyTries) {
		t.Errorf("right code after 5 wrong: got %v, want ErrCodeTooManyTries", err)
	}
}

// wrongCode returns a 6-digit code that differs from code.
func wrongCode(code string) string {
	if code == "000000" {
		return "000001"
	}
	return "000000"
}
