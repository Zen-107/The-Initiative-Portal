package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
)

const sessionCookie = "portal_session"

type ctxKey struct{}

// userFrom returns the logged-in user that loadUser found, if any.
func userFrom(ctx context.Context) (auth.User, bool) {
	u, ok := ctx.Value(ctxKey{}).(auth.User)
	return u, ok
}

// loadUser runs before every handler. When the request carries a valid
// session cookie it puts the user into the request context; otherwise the
// request carries on as anonymous.
func (s *server) loadUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err == nil && c.Value != "" {
			u, err := s.Users.UserBySession(r.Context(), c.Value)
			switch {
			case err == nil:
				r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, u))
			case errors.Is(err, auth.ErrNoSession):
				s.clearCookie(w) // expired or logged out elsewhere
			default:
				log.Printf("load session: %v", err)
			}
		}
		next.ServeHTTP(w, r)
	})
}

type userHandler func(http.ResponseWriter, *http.Request, auth.User)

// requireLogin answers 401 unless loadUser found a user.
func (s *server) requireLogin(h userHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := userFrom(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, "please log in first")
			return
		}
		h(w, r, u)
	})
}

// requireRole answers 401 when logged out and 403 when the role is not one of roles.
func (s *server) requireRole(roles ...auth.Role) func(userHandler) http.Handler {
	return func(h userHandler) http.Handler {
		return s.requireLogin(func(w http.ResponseWriter, r *http.Request, u auth.User) {
			if !slices.Contains(roles, u.Role) {
				writeError(w, http.StatusForbidden, "your account is not allowed to do this")
				return
			}
			h(w, r, u)
		})
	}
}

func (s *server) setCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,                 // page scripts cannot read it, so an XSS bug cannot steal it
		SameSite: http.SameSiteLaxMode, // not sent on POSTs that start on other sites
		Secure:   s.SecureCookies,
	})
}

func (s *server) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.SecureCookies,
	})
}

func (s *server) startSession(w http.ResponseWriter, r *http.Request, u auth.User) error {
	token, expires, err := s.Users.NewSession(r.Context(), u.ID, r.UserAgent(), s.clientIP(r))
	if err != nil {
		return err
	}
	s.setCookie(w, token, expires)
	return nil
}

// sendCode emails a 6-digit code. The code is in the subject too, so it
// shows in the phone's notification without opening the mail.
func (s *server) sendCode(ctx context.Context, to, name, code string, purpose auth.Purpose) error {
	what := map[auth.Purpose]string{
		auth.PurposeVerifyEmail:   "ยืนยันอีเมล",
		auth.PurposeVerifyStudent: "ยืนยันสถานะนักศึกษา",
		auth.PurposeResetPassword: "ตั้งรหัสผ่านใหม่",
	}[purpose]
	subject := "รหัส" + what + " " + code
	body := "สวัสดีคุณ " + name + "\n\n" +
		"รหัส" + what + "ของคุณคือ " + code + "\n\n" +
		"นำรหัสนี้ไปกรอกในหน้าเว็บ รหัสใช้ได้ " + strconv.Itoa(int(auth.CodeLifetime.Minutes())) +
		" นาที และใช้ได้ครั้งเดียว\n\n" +
		"ถ้าคุณไม่ได้ขอรหัสนี้ ไม่ต้องทำอะไร ไม่มีใครทำรายการนี้ได้ถ้าไม่มีรหัส\n\n" +
		"The Initiative Portal"
	return s.Mailer.Send(ctx, to, subject, body)
}

func (s *server) sendVerifyCode(ctx context.Context, u auth.User) error {
	code, err := s.Users.IssueCode(ctx, u.ID, auth.PurposeVerifyEmail, u.Email)
	if err != nil {
		return err
	}
	return s.sendCode(ctx, u.Email, u.DisplayName, code, auth.PurposeVerifyEmail)
}

// signUp creates the account, logs it in and emails the code. Pages and API share it.
func (s *server) signUp(w http.ResponseWriter, r *http.Request, in auth.Signup) (auth.User, error) {
	if err := take(s.guard.signup, s.clientIP(r)); err != nil {
		return auth.User{}, err
	}
	u, err := s.Users.Register(r.Context(), in)
	if err != nil {
		return auth.User{}, err
	}
	if err := s.startSession(w, r, u); err != nil {
		return auth.User{}, err
	}
	// The account exists either way; the customer can ask for a new code.
	if err := s.sendVerifyCode(r.Context(), u); err != nil {
		log.Printf("send verification code to user %d: %v", u.ID, err)
	}
	return u, nil
}

// logIn checks the password under the login limit. wait is how long to
// wait when there were too many wrong passwords.
func (s *server) logIn(w http.ResponseWriter, r *http.Request, email, password string) (u auth.User, wait time.Duration, err error) {
	e, ip := normEmail(email), s.clientIP(r)
	if wait := s.guard.loginWait(e, ip); wait > 0 {
		return auth.User{}, wait, nil
	}
	u, err = s.Users.Login(r.Context(), email, password)
	if errors.Is(err, auth.ErrBadCredentials) {
		s.guard.loginFailed(e, ip)
		return auth.User{}, 0, err
	}
	if err != nil {
		return auth.User{}, 0, err
	}
	s.guard.loginOK(e, ip)
	return u, 0, s.startSession(w, r, u)
}

func (s *server) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"displayName"`
		Phone       string `json:"phone"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u, err := s.signUp(w, r, auth.Signup{Email: req.Email, Password: req.Password, DisplayName: req.DisplayName, Phone: req.Phone})
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, u)
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u, wait, err := s.logIn(w, r, req.Email, req.Password)
	switch {
	case wait > 0:
		retryAfter(w, wait)
		writeError(w, http.StatusTooManyRequests, "too many wrong passwords, try again later")
	case errors.Is(err, auth.ErrBadCredentials):
		writeError(w, http.StatusUnauthorized, err.Error())
	case err != nil:
		fail(w, r, err)
	default:
		writeJSON(w, http.StatusOK, u)
	}
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		if err := s.Users.EndSession(r.Context(), c.Value); err != nil {
			log.Printf("logout: %v", err)
		}
	}
	s.clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) me(w http.ResponseWriter, r *http.Request, u auth.User) {
	writeJSON(w, http.StatusOK, u)
}

func (s *server) verifyEmail(w http.ResponseWriter, r *http.Request, u auth.User) {
	var req struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if u.EmailVerified {
		writeJSON(w, http.StatusOK, u)
		return
	}
	verified, err := s.Users.VerifyEmail(r.Context(), u.ID, req.Code)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, verified)
}

func (s *server) resendVerifyEmail(w http.ResponseWriter, r *http.Request, u auth.User) {
	if u.EmailVerified {
		writeError(w, http.StatusConflict, "this email is already verified")
		return
	}
	if err := s.sendVerifyCode(r.Context(), u); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// requestReset emails a reset code if the account exists. It never says
// whether it does, so the form cannot be used to find out who has an
// account. A code asked for too soon is quietly not sent, for the same reason.
func (s *server) requestReset(ctx context.Context, email string) {
	u, code, err := s.Users.StartPasswordReset(ctx, email)
	if err != nil {
		var tooSoon *auth.TooSoonError
		if !errors.Is(err, auth.ErrNoAccount) && !errors.As(err, &tooSoon) {
			log.Printf("password reset: %v", err)
		}
		return
	}
	if err := s.sendCode(ctx, u.Email, u.DisplayName, code, auth.PurposeResetPassword); err != nil {
		log.Printf("send reset code to user %d: %v", u.ID, err)
	}
}

func (s *server) forgotPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := take(s.guard.forgot, s.clientIP(r)); err != nil {
		fail(w, r, err)
		return
	}
	s.requestReset(r.Context(), req.Email)
	writeJSON(w, http.StatusAccepted, map[string]string{
		"message": "if an account uses this email, a code is on its way",
	})
}

// resetPassword sets the new password and logs the person in.
func (s *server) resetPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Code     string `json:"code"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u, err := s.Users.ResetPassword(r.Context(), req.Email, req.Code, req.Password)
	if err == nil {
		err = s.startSession(w, r, u)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *server) startStudentFor(ctx context.Context, u auth.User, studentEmail string) error {
	code, err := s.Users.StartStudentVerification(ctx, u.ID, studentEmail)
	if err != nil {
		return err
	}
	return s.sendCode(ctx, strings.ToLower(strings.TrimSpace(studentEmail)), u.DisplayName, code, auth.PurposeVerifyStudent)
}

func (s *server) startStudent(w http.ResponseWriter, r *http.Request, u auth.User) {
	var req struct {
		StudentEmail string `json:"studentEmail"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.startStudentFor(r.Context(), u, req.StudentEmail); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *server) verifyStudent(w http.ResponseWriter, r *http.Request, u auth.User) {
	var req struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	got, err := s.Users.VerifyStudent(r.Context(), u.ID, req.Code)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, got)
}

func (s *server) listUsers(w http.ResponseWriter, r *http.Request, _ auth.User) {
	list, err := s.Users.ListUsers(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) setRole(w http.ResponseWriter, r *http.Request, admin auth.User) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	var req struct {
		Role auth.Role `json:"role"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u, err := s.Users.SetRole(r.Context(), admin.ID, int64(id), req.Role)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// markStudent gives a customer the student price for a year after staff
// have seen their student card in the shop.
func (s *server) markStudent(w http.ResponseWriter, r *http.Request, staff auth.User) {
	s.changeStudent(w, r, staff, s.Users.MarkStudentAtCounter)
}

// clearStudent takes the student price away now, to undo a mistake.
func (s *server) clearStudent(w http.ResponseWriter, r *http.Request, staff auth.User) {
	s.changeStudent(w, r, staff, s.Users.ClearStudent)
}

func (s *server) changeStudent(w http.ResponseWriter, r *http.Request, staff auth.User,
	change func(ctx context.Context, actorID, userID int64) (auth.User, error)) {
	id, ok := pathID(r)
	if !ok {
		badID(w)
		return
	}
	u, err := change(r.Context(), staff.ID, int64(id))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}
