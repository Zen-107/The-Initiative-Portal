package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Purpose says what a code proves. The values match the email_code_purpose enum.
type Purpose string

const (
	PurposeVerifyEmail   Purpose = "verify_email"
	PurposeVerifyStudent Purpose = "verify_student"
	PurposeResetPassword Purpose = "reset_password"
)

// Rules for email codes.
const (
	CodeLifetime    = 10 * time.Minute
	CodeMaxAttempts = 5                // wrong guesses allowed per code: 5 in 1,000,000 is a 1 in 200,000 chance
	CodeCooldown    = 60 * time.Second // wait between two codes for the same user
	CodesPerHour    = 5                // so the site cannot be used to flood someone's inbox
)

var (
	ErrCodeWrong        = errors.New("the code is not correct")
	ErrCodeExpired      = errors.New("the code has expired or was never sent; ask for a new one")
	ErrCodeTooManyTries = errors.New("too many wrong codes; ask for a new one")
)

// TooSoonError means a new code was asked for too quickly. Wait says how long until it is allowed.
type TooSoonError struct{ Wait time.Duration }

func (e *TooSoonError) Error() string {
	return fmt.Sprintf("please wait %d seconds before asking for another code", int(e.Wait.Seconds()+0.999))
}

// newCode returns six random digits, leading zeros kept, e.g. "042917".
func newCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// hashCode is what the table stores. With only a million possible codes a
// stolen hash can be reversed quickly, so the real protection is that a code
// dies after 10 minutes and 5 guesses; hashing just keeps codes out of plain
// sight for anyone reading the table.
func hashCode(code string) []byte {
	sum := sha256.Sum256([]byte(code))
	return sum[:]
}

// codeWait says how long userID must wait before another code for purpose
// may be sent: zero when one may be sent now. It applies both limits, one
// code a minute and CodesPerHour an hour.
func codeWait(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, userID int64, purpose Purpose) (time.Duration, error) {
	var last, oldest time.Time
	var lastHour int
	err := q.QueryRow(ctx, `
		SELECT COALESCE(max(created_at), 'epoch'), COALESCE(min(created_at), 'epoch'), count(*)
		FROM email_codes
		WHERE user_id = $1 AND purpose = $2 AND created_at > now() - interval '1 hour'`,
		userID, purpose,
	).Scan(&last, &oldest, &lastHour)
	if err != nil {
		return 0, fmt.Errorf("count codes: %w", err)
	}
	wait := CodeCooldown - time.Since(last)
	if lastHour >= CodesPerHour {
		wait = max(wait, time.Until(oldest.Add(time.Hour)))
	}
	return max(wait, 0), nil
}

// CodeWait is codeWait for pages that show a countdown on the resend button.
func (st *Store) CodeWait(ctx context.Context, userID int64, purpose Purpose) (time.Duration, error) {
	return codeWait(ctx, st.pool, userID, purpose)
}

// IssueCode makes a new code for userID and returns it, ready to email to
// the address given. Only the newest code for a purpose can be used, so
// asking again replaces the earlier one.
func (st *Store) IssueCode(ctx context.Context, userID int64, purpose Purpose, email string) (string, error) {
	tx, err := st.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) // does nothing once Commit has succeeded

	// Lock the user's row so two "resend" clicks at the same moment are
	// checked one after the other and cannot both slip past the limits.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		return "", fmt.Errorf("lock user %d: %w", userID, err)
	}

	wait, err := codeWait(ctx, tx, userID, purpose)
	if err != nil {
		return "", err
	}
	if wait > 0 {
		return "", &TooSoonError{Wait: wait}
	}

	code, err := newCode()
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO email_codes (user_id, purpose, email, code_hash, expires_at)
		VALUES ($1, $2, $3, $4, now() + make_interval(secs => $5))`,
		userID, purpose, strings.TrimSpace(email), hashCode(code), CodeLifetime.Seconds(),
	)
	if err != nil {
		return "", fmt.Errorf("insert code: %w", err)
	}
	return code, tx.Commit(ctx)
}

// useCode checks code against the newest unused code for userID and
// purpose, inside tx, and returns the address the code was sent to. A wrong
// guess is counted even though the caller's work fails, so it is saved on
// its own before returning.
func useCode(ctx context.Context, tx pgx.Tx, userID int64, purpose Purpose, code string) (string, error) {
	var id int64
	var hash []byte
	var attempts int
	var expires time.Time
	var email string
	// FOR UPDATE: two guesses sent at once wait for each other, so both
	// cannot read attempts = 4 and each get a fifth try.
	err := tx.QueryRow(ctx, `
		SELECT id, code_hash, attempts, expires_at, email::text
		FROM email_codes
		WHERE user_id = $1 AND purpose = $2 AND used_at IS NULL
		ORDER BY created_at DESC
		LIMIT 1
		FOR UPDATE`,
		userID, purpose,
	).Scan(&id, &hash, &attempts, &expires, &email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrCodeExpired
	}
	if err != nil {
		return "", fmt.Errorf("read code: %w", err)
	}
	if !time.Now().Before(expires) {
		return "", ErrCodeExpired
	}
	if attempts >= CodeMaxAttempts {
		return "", ErrCodeTooManyTries
	}

	if subtle.ConstantTimeCompare(hashCode(strings.TrimSpace(code)), hash) != 1 {
		if _, err := tx.Exec(ctx, `UPDATE email_codes SET attempts = attempts + 1 WHERE id = $1`, id); err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return "", ErrCodeWrong
	}

	_, err = tx.Exec(ctx, `UPDATE email_codes SET used_at = now() WHERE id = $1`, id)
	return email, err
}

// VerifyEmail marks the user's email as verified when code is right.
func (st *Store) VerifyEmail(ctx context.Context, userID int64, code string) (User, error) {
	tx, err := st.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)

	if _, err := useCode(ctx, tx, userID, PurposeVerifyEmail, code); err != nil {
		return User{}, err
	}
	var u User
	err = tx.QueryRow(ctx, `
		UPDATE users AS u SET email_verified_at = COALESCE(email_verified_at, now()), updated_at = now()
		WHERE id = $1
		RETURNING `+userColumns,
		userID,
	).Scan(u.fields()...)
	if err != nil {
		return User{}, fmt.Errorf("mark email verified: %w", err)
	}
	return u, tx.Commit(ctx)
}
