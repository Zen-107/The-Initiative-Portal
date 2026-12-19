package auth

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Zen-107/The-Initiative-Portal/internal/audit"
)

// StudentValidFor is how long a verified university email gives the
// student price before the customer has to verify again.
const StudentValidFor = 365 * 24 * time.Hour

var (
	ErrNoAccount          = errors.New("no account with this email")
	ErrNotUniversityEmail = errors.New("a student email must be a university address ending in .ac.th")
	ErrStudentEmailTaken  = errors.New("this university email already gives another account the student price")
	ErrOwnRole            = errors.New("you cannot change your own role")
	ErrUserNotFound       = errors.New("user not found")
)

// userByEmail returns the live account with this email.
func (st *Store) userByEmail(ctx context.Context, email string) (User, error) {
	var u User
	err := st.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users u WHERE u.email = $1 AND u.deleted_at IS NULL`,
		strings.TrimSpace(email)).Scan(u.fields()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNoAccount
	}
	return u, err
}

// StartPasswordReset makes a reset code for the account with this email.
// The caller emails it, and must answer the same way when ErrNoAccount comes
// back, so the form does not reveal which emails have accounts.
func (st *Store) StartPasswordReset(ctx context.Context, email string) (User, string, error) {
	u, err := st.userByEmail(ctx, email)
	if err != nil {
		return User{}, "", err
	}
	code, err := st.IssueCode(ctx, u.ID, PurposeResetPassword, u.Email)
	return u, code, err
}

// ResetPassword sets a new password when the emailed code is right, logs
// the account out everywhere, and counts the email as verified, since
// receiving the code proves the address works.
func (st *Store) ResetPassword(ctx context.Context, email, code, newPassword string) (User, error) {
	if _, err := (Signup{Email: "x@example.com", Password: newPassword, DisplayName: "x"}).check(); err != nil {
		return User{}, err
	}
	u, err := st.userByEmail(ctx, email)
	if errors.Is(err, ErrNoAccount) {
		return User{}, ErrCodeExpired // same answer as a wrong code
	}
	if err != nil {
		return User{}, err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return User{}, err
	}

	tx, err := st.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := useCode(ctx, tx, u.ID, PurposeResetPassword, code); err != nil {
		return User{}, err
	}
	err = tx.QueryRow(ctx, `
		UPDATE users AS u
		SET password_hash = $2, email_verified_at = COALESCE(email_verified_at, now()), updated_at = now()
		WHERE id = $1
		RETURNING `+userColumns,
		u.ID, hash,
	).Scan(u.fields()...)
	if err != nil {
		return User{}, fmt.Errorf("set password: %w", err)
	}
	// Whoever knew the old password is logged out too.
	if _, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, u.ID); err != nil {
		return User{}, err
	}
	if err := audit.Write(ctx, tx, u.ID, "user.reset_password", "user", u.ID, nil, nil); err != nil {
		return User{}, err
	}
	return u, tx.Commit(ctx)
}

// StartStudentVerification checks the university address and makes a code
// to send to it.
func (st *Store) StartStudentVerification(ctx context.Context, userID int64, studentEmail string) (string, error) {
	studentEmail = strings.ToLower(strings.TrimSpace(studentEmail))
	addr, err := mail.ParseAddress(studentEmail)
	if err != nil || addr.Address != studentEmail || !strings.HasSuffix(studentEmail, ".ac.th") {
		return "", ErrNotUniversityEmail
	}
	var taken bool
	err = st.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE student_email = $1 AND id <> $2)`,
		studentEmail, userID).Scan(&taken)
	if err != nil {
		return "", err
	}
	if taken {
		return "", ErrStudentEmailTaken
	}
	return st.IssueCode(ctx, userID, PurposeVerifyStudent, studentEmail)
}

// VerifyStudent gives the account the student price for StudentValidFor
// when the code sent to the university address is right.
func (st *Store) VerifyStudent(ctx context.Context, userID int64, code string) (User, error) {
	tx, err := st.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)

	email, err := useCode(ctx, tx, userID, PurposeVerifyStudent, code)
	if err != nil {
		return User{}, err
	}
	var u User
	err = tx.QueryRow(ctx, `
		UPDATE users AS u
		SET student_email = $2, student_verified_until = now() + make_interval(secs => $3), updated_at = now()
		WHERE id = $1
		RETURNING `+userColumns,
		userID, email, StudentValidFor.Seconds(),
	).Scan(u.fields()...)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // another account verified it first
		return User{}, ErrStudentEmailTaken
	}
	if err != nil {
		return User{}, fmt.Errorf("mark student: %w", err)
	}
	if err := audit.Write(ctx, tx, userID, "user.verify_student", "user", userID, nil, map[string]any{"studentEmail": email}); err != nil {
		return User{}, err
	}
	return u, tx.Commit(ctx)
}

// ListUsers returns up to 100 accounts whose email or name contains query,
// newest first. An empty query lists the newest accounts.
func (st *Store) ListUsers(ctx context.Context, query string) ([]User, error) {
	rows, err := st.pool.Query(ctx, `
		SELECT `+userColumns+`
		FROM users u
		WHERE u.deleted_at IS NULL
		  AND ($1 = '' OR u.email::text ILIKE '%' || $1 || '%' OR u.display_name ILIKE '%' || $1 || '%')
		ORDER BY u.created_at DESC
		LIMIT 100`,
		strings.TrimSpace(query))
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (User, error) {
		var u User
		err := row.Scan(u.fields()...)
		return u, err
	})
	if list == nil {
		list = []User{}
	}
	return list, err
}

// SetRole changes another account's role and records who did it. An admin
// cannot change their own role, so the last admin cannot lock everyone out
// by accident.
func (st *Store) SetRole(ctx context.Context, actorID, userID int64, role Role) (User, error) {
	if role != RoleCustomer && role != RoleStaff && role != RoleAdmin {
		return User{}, &ValidationError{"role must be customer, staff or admin"}
	}
	if actorID == userID {
		return User{}, ErrOwnRole
	}
	tx, err := st.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)

	var before Role
	err = tx.QueryRow(ctx, `SELECT role::text FROM users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, userID).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	if err != nil {
		return User{}, err
	}
	var u User
	err = tx.QueryRow(ctx, `
		UPDATE users AS u SET role = $2, updated_at = now() WHERE id = $1
		RETURNING `+userColumns, userID, role).Scan(u.fields()...)
	if err != nil {
		return User{}, fmt.Errorf("set role: %w", err)
	}
	// A new role should apply now, not when old sessions expire.
	if _, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, userID); err != nil {
		return User{}, err
	}
	if err := audit.Write(ctx, tx, actorID, "user.set_role", "user", userID,
		map[string]any{"role": before}, map[string]any{"role": role}); err != nil {
		return User{}, err
	}
	return u, tx.Commit(ctx)
}

// MarkStudentAtCounter gives the account the student price for
// StudentValidFor after staff have looked at the student card in the shop.
// It records which staff member did it, since no email proves it.
func (st *Store) MarkStudentAtCounter(ctx context.Context, actorID, userID int64) (User, error) {
	return st.setStudentUntil(ctx, actorID, userID, "user.verify_student_counter",
		`now() + make_interval(secs => `+fmt.Sprint(int64(StudentValidFor.Seconds()))+`)`)
}

// ClearStudent ends the student price now, for when staff confirmed the
// wrong account or the card turned out not to be valid.
func (st *Store) ClearStudent(ctx context.Context, actorID, userID int64) (User, error) {
	return st.setStudentUntil(ctx, actorID, userID, "user.clear_student", `NULL`)
}

// setStudentUntil sets student_verified_until to the SQL expression until.
// until is one of the two constants above, never text from a request.
func (st *Store) setStudentUntil(ctx context.Context, actorID, userID int64, action, until string) (User, error) {
	tx, err := st.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)

	var before *time.Time
	err = tx.QueryRow(ctx, `SELECT student_verified_until FROM users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, userID).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	if err != nil {
		return User{}, err
	}
	var u User
	err = tx.QueryRow(ctx, `
		UPDATE users AS u SET student_verified_until = `+until+`, updated_at = now() WHERE id = $1
		RETURNING `+userColumns, userID).Scan(u.fields()...)
	if err != nil {
		return User{}, fmt.Errorf("set student: %w", err)
	}
	if err := audit.Write(ctx, tx, actorID, action, "user", userID,
		map[string]any{"studentUntil": before}, map[string]any{"studentUntil": u.StudentUntil}); err != nil {
		return User{}, err
	}
	return u, tx.Commit(ctx)
}
