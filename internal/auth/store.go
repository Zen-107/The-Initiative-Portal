// Package auth handles accounts: signing up, checking passwords, and the
// login sessions behind the session cookie.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Role values match the user_role enum in Postgres.
type Role string

const (
	RoleCustomer Role = "customer"
	RoleStaff    Role = "staff"
	RoleAdmin    Role = "admin"
)

// IsStaff reports whether the role may see and manage every booking.
func (r Role) IsStaff() bool { return r == RoleStaff || r == RoleAdmin }

// SessionLength is how long a login lasts before the customer signs in again.
const SessionLength = 14 * 24 * time.Hour

var (
	ErrEmailTaken     = errors.New("an account with this email already exists")
	ErrBadCredentials = errors.New("email or password is incorrect")
	ErrNoSession      = errors.New("not logged in")
)

// ValidationError explains which field of a sign-up was not accepted.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

type User struct {
	ID            int64     `json:"id"`
	Email         string    `json:"email"`
	DisplayName   string    `json:"displayName"`
	Phone         string    `json:"phone,omitempty"`
	Role          Role      `json:"role"`
	EmailVerified bool      `json:"emailVerified"`
	CreatedAt     time.Time `json:"createdAt"`
	// StudentUntil is when the student price stops applying; nil if the
	// account never verified a university email.
	StudentEmail string     `json:"studentEmail,omitempty"`
	StudentUntil *time.Time `json:"studentUntil,omitempty"`
}

// IsStudent reports whether the account may claim the student price now.
func (u User) IsStudent() bool {
	return u.StudentUntil != nil && time.Now().Before(*u.StudentUntil)
}

// userColumns and fields go together: every query that returns a User
// selects these columns, from users aliased as u, and scans them with fields.
const userColumns = `u.id, u.email::text, u.display_name, COALESCE(u.phone, ''), u.role::text,
	u.email_verified_at IS NOT NULL, u.created_at, COALESCE(u.student_email::text, ''), u.student_verified_until`

func (u *User) fields() []any {
	return []any{&u.ID, &u.Email, &u.DisplayName, &u.Phone, &u.Role, &u.EmailVerified, &u.CreatedAt,
		&u.StudentEmail, &u.StudentUntil}
}

type Store struct {
	pool *pgxpool.Pool
	// dummyHash is checked when a login names an email that has no account,
	// so a wrong email takes as long to reject as a wrong password and the
	// response time does not reveal which emails are registered.
	dummyHash string
}

func NewStore(pool *pgxpool.Pool) (*Store, error) {
	h, err := HashPassword("not a real password")
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, dummyHash: h}, nil
}

type Signup struct {
	Email       string
	Password    string
	DisplayName string
	Phone       string
}

func (s Signup) check() (Signup, error) {
	s.Email = strings.TrimSpace(s.Email)
	s.DisplayName = strings.TrimSpace(s.DisplayName)
	s.Phone = strings.TrimSpace(s.Phone)

	addr, err := mail.ParseAddress(s.Email)
	if err != nil || addr.Address != s.Email || len(s.Email) > 254 {
		return s, &ValidationError{"email is not a valid address"}
	}
	if n := utf8.RuneCountInString(s.Password); n < 8 {
		return s, &ValidationError{"password must be at least 8 characters"}
	}
	if len(s.Password) > 256 {
		return s, &ValidationError{"password must be at most 256 bytes"}
	}
	if n := utf8.RuneCountInString(s.DisplayName); n < 1 || n > 100 {
		return s, &ValidationError{"display name must be 1 to 100 characters"}
	}
	if len(s.Phone) > 30 {
		return s, &ValidationError{"phone is too long"}
	}
	return s, nil
}

// Register creates a customer account. Staff and admin roles are given by
// an admin, never chosen at sign-up.
func (st *Store) Register(ctx context.Context, in Signup) (User, error) {
	in, err := in.check()
	if err != nil {
		return User{}, err
	}
	hash, err := HashPassword(in.Password)
	if err != nil {
		return User{}, err
	}

	var u User
	err = st.pool.QueryRow(ctx, `
		INSERT INTO users AS u (email, password_hash, display_name, phone)
		VALUES ($1, $2, $3, NULLIF($4, ''))
		RETURNING `+userColumns,
		in.Email, hash, in.DisplayName, in.Phone,
	).Scan(u.fields()...)

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation on email
		return User{}, ErrEmailTaken
	}
	if err != nil {
		return User{}, fmt.Errorf("insert user: %w", err)
	}
	return u, nil
}

// Login checks an email and password. Every kind of failure returns the
// same ErrBadCredentials so the caller cannot tell which part was wrong.
func (st *Store) Login(ctx context.Context, email, password string) (User, error) {
	var u User
	var hash string
	err := st.pool.QueryRow(ctx, `
		SELECT `+userColumns+`, u.password_hash
		FROM users u
		WHERE u.email = $1 AND u.deleted_at IS NULL`,
		strings.TrimSpace(email),
	).Scan(append(u.fields(), &hash)...)
	if errors.Is(err, pgx.ErrNoRows) {
		CheckPassword(password, st.dummyHash)
		return User{}, ErrBadCredentials
	}
	if err != nil {
		return User{}, fmt.Errorf("read user: %w", err)
	}

	ok, err := CheckPassword(password, hash)
	if err != nil {
		return User{}, fmt.Errorf("user %d: %w", u.ID, err)
	}
	if !ok {
		return User{}, ErrBadCredentials
	}
	return u, nil
}

// hashToken is what the sessions table stores. SHA-256 is enough here
// (unlike for passwords) because the token is 32 random bytes, far too many
// to guess.
func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// NewSession starts a login and returns the token for the cookie. Only its
// hash is saved, so someone reading the database cannot log in as anyone.
func (st *Store) NewSession(ctx context.Context, userID int64, userAgent, ip string) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := time.Now().Add(SessionLength)

	var addr *netip.Addr
	if a, err := netip.ParseAddr(ip); err == nil {
		addr = &a
	}
	_, err := st.pool.Exec(ctx, `
		INSERT INTO sessions (user_id, token_hash, user_agent, ip, expires_at)
		VALUES ($1, $2, $3, $4, $5)`,
		userID, hashToken(token), userAgent, addr, expires,
	)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("insert session: %w", err)
	}
	return token, expires, nil
}

// UserBySession returns who owns a live session token.
func (st *Store) UserBySession(ctx context.Context, token string) (User, error) {
	var u User
	err := st.pool.QueryRow(ctx, `
		SELECT `+userColumns+`
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1
		  AND s.revoked_at IS NULL
		  AND s.expires_at > now()
		  AND u.deleted_at IS NULL`,
		hashToken(token),
	).Scan(u.fields()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNoSession
	}
	if err != nil {
		return User{}, fmt.Errorf("read session: %w", err)
	}
	return u, nil
}

// EndSession logs a token out. The row is kept, marked revoked, as a record.
func (st *Store) EndSession(ctx context.Context, token string) error {
	_, err := st.pool.Exec(ctx, `
		UPDATE sessions SET revoked_at = now()
		WHERE token_hash = $1 AND revoked_at IS NULL`,
		hashToken(token),
	)
	return err
}
