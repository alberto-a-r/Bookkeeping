package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	"finance/internal/audit"
	"finance/internal/auth"
)

type sessionKey struct{}

func (s *Server) cookieName() string {
	if s.cfg.CookieSecure {
		return "__Host-session" // browser enforces Secure, Path=/ and no Domain
	}
	return "session"
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: token, Path: "/", MaxAge: int(ttl / time.Second),
		HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) currentSession(r *http.Request) (*auth.Session, error) {
	c, err := r.Cookie(s.cookieName())
	if err != nil || c.Value == "" {
		return nil, nil
	}
	return s.auth.SessionByToken(r.Context(), c.Value)
}

func (s *Server) requireAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ses, err := s.currentSession(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if ses == nil || !ses.MFAPassed {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, ses)))
	})
}

// lockedOut reports whether this client must wait. Failures are counted per
// IP address, so a stranger guessing passwords locks out only themselves. A
// much higher limit across all addresses stops guessing spread over many.
func (s *Server) lockedOut(ctx context.Context, ip string) (bool, error) {
	since := s.now().Add(-lockoutWindow)
	n, err := s.audit.CountSinceIP(ctx, since, ip, audit.LoginFailed, audit.LoginTOTPFailed)
	if err != nil || n >= lockoutLimit {
		return n >= lockoutLimit, err
	}
	n, err = s.audit.CountSince(ctx, since, audit.LoginFailed, audit.LoginTOTPFailed)
	return n >= globalLockoutLimit, err
}

// --- first-run setup --------------------------------------------------------

func (s *Server) setupEnabled() bool { return len(s.cfg.SetupToken) >= 24 }

func (s *Server) setupTokenOK(r *http.Request) bool {
	return s.setupEnabled() &&
		subtle.ConstantTimeCompare([]byte(r.PostFormValue("token")), []byte(s.cfg.SetupToken)) == 1
}

// setupDone reports whether the user exists and confirmed TOTP.
func (s *Server) setupDone(ctx context.Context) (bool, error) {
	u, err := s.auth.User(ctx)
	if errors.Is(err, auth.ErrNoUser) {
		return false, nil
	}
	return err == nil && u.TOTPConfirmed, err
}

func (s *Server) setupForm(w http.ResponseWriter, r *http.Request) {
	done, err := s.setupDone(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if done || !s.setupEnabled() {
		http.NotFound(w, r)
		return
	}
	s.render(w, r, http.StatusOK, "setup", data{"Title": "setup.title", "MinLen": auth.MinPasswordLength})
}

func (s *Server) setupStart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	done, err := s.setupDone(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if done || !s.setupEnabled() {
		http.NotFound(w, r)
		return
	}
	retry := func(field, msg string) {
		s.render(w, r, http.StatusUnprocessableEntity, "setup", data{"Title": "setup.title", "MinLen": auth.MinPasswordLength, "Error": msg, "ErrField": field})
	}
	if locked, err := s.lockedOut(ctx, s.clientIP(r)); err != nil {
		s.fail(w, r, err)
		return
	} else if locked {
		retry("", s.loc(r).T("err.locked"))
		return
	}
	if !s.setupTokenOK(r) {
		s.audit.Record(ctx, audit.LoginFailed, s.clientIP(r), map[string]any{"stage": "setup"})
		retry("token", s.loc(r).T("err.token"))
		return
	}
	pw := r.PostFormValue("password")
	if len([]rune(pw)) < auth.MinPasswordLength {
		retry("password", s.loc(r).T("err.password.short", auth.MinPasswordLength))
		return
	}
	if pw != r.PostFormValue("confirm") {
		retry("confirm", s.loc(r).T("err.password.mismatch"))
		return
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	key, err := auth.NewTOTPKey()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.auth.StartSetup(ctx, hash, key.Secret()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.audit.Record(ctx, audit.SetupStarted, s.clientIP(r), nil)
	s.renderSetupTOTP(w, r, key.Secret(), "")
}

func (s *Server) renderSetupTOTP(w http.ResponseWriter, r *http.Request, secret, errMsg string) {
	key, err := auth.TOTPKeyFromSecret(secret)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	qr, err := auth.QRCodePNG(key)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusUnprocessableEntity
	}
	s.render(w, r, status, "setup_totp", data{
		"Title": "setup.totp.title", "Error": errMsg, "Token": r.PostFormValue("token"), "NoLang": true,
		"QR":     template.URL("data:image/png;base64," + qr),
		"Secret": secret,
	})
}

func (s *Server) setupConfirm(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u, err := s.auth.User(ctx)
	if errors.Is(err, auth.ErrNoUser) || (err == nil && u.TOTPConfirmed) || !s.setupEnabled() {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.setupTokenOK(r) {
		http.NotFound(w, r)
		return
	}
	step, ok := auth.CheckTOTP(u.TOTPSecret, r.PostFormValue("code"), s.now(), 0)
	if !ok {
		s.renderSetupTOTP(w, r, u.TOTPSecret, s.loc(r).T("err.code.setup"))
		return
	}
	codes, err := auth.NewRecoveryCodes(10)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	hashes := make([]string, len(codes))
	for i, c := range codes {
		hashes[i] = auth.HashRecoveryCode(c)
	}
	if err := s.auth.ConfirmSetup(ctx, step, hashes); err != nil {
		s.fail(w, r, err)
		return
	}
	s.audit.Record(ctx, audit.SetupCompleted, s.clientIP(r), nil)
	s.render(w, r, http.StatusOK, "setup_done", data{"Title": "setup.done.title", "Codes": codes, "NoLang": true})
}

// --- login ------------------------------------------------------------------

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	ses, err := s.currentSession(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if ses != nil && ses.MFAPassed {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	done, err := s.setupDone(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "login", data{"Title": "login.title", "NotSetUp": !done})
}

func (s *Server) loginPassword(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ip := s.clientIP(r)
	retry := func(status int, msg string) {
		s.render(w, r, status, "login", data{"Title": "login.title", "Error": msg, "ErrField": "password"})
	}
	if locked, err := s.lockedOut(ctx, s.clientIP(r)); err != nil {
		s.fail(w, r, err)
		return
	} else if locked {
		s.audit.Record(ctx, audit.LoginLocked, ip, nil)
		retry(http.StatusTooManyRequests, s.loc(r).T("err.locked"))
		return
	}
	u, err := s.auth.User(ctx)
	if errors.Is(err, auth.ErrNoUser) || (err == nil && !u.TOTPConfirmed) {
		retry(http.StatusUnauthorized, s.loc(r).T("err.notsetup"))
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ok, err := auth.VerifyPassword(r.PostFormValue("password"), u.PasswordHash)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		s.audit.Record(ctx, audit.LoginFailed, ip, nil)
		retry(http.StatusUnauthorized, s.loc(r).T("err.password.wrong"))
		return
	}
	// "Trust this device" is asked on the code step, after the password.
	token, err := s.auth.CreateSession(ctx, false, false, pendingTTL, r.UserAgent(), ip)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.setSessionCookie(w, token, pendingTTL)
	http.Redirect(w, r, "/login/2fa", http.StatusSeeOther)
}

func (s *Server) pendingSession(w http.ResponseWriter, r *http.Request) (*auth.Session, bool) {
	ses, err := s.currentSession(r)
	if err != nil {
		s.fail(w, r, err)
		return nil, false
	}
	if ses == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return nil, false
	}
	if ses.MFAPassed {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return nil, false
	}
	return ses, true
}

func (s *Server) loginTOTPForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.pendingSession(w, r); ok {
		s.render(w, r, http.StatusOK, "login_2fa", data{"Title": "twofa.title", "Recovery": r.URL.Query().Get("recovery") == "1"})
	}
}

func (s *Server) loginTOTP(w http.ResponseWriter, r *http.Request) {
	ses, ok := s.pendingSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	ip := s.clientIP(r)
	retry := func(status int, msg string) {
		s.render(w, r, status, "login_2fa", data{"Title": "twofa.title", "Error": msg,
			"Recovery": r.PostFormValue("recovery") == "1", "Remember": r.PostFormValue("remember") == "on"})
	}
	if locked, err := s.lockedOut(ctx, s.clientIP(r)); err != nil {
		s.fail(w, r, err)
		return
	} else if locked {
		s.audit.Record(ctx, audit.LoginLocked, ip, nil)
		retry(http.StatusTooManyRequests, s.loc(r).T("err.locked"))
		return
	}
	u, err := s.auth.User(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// The app code arrives as six one-digit boxes named d; a recovery code as code.
	code := strings.TrimSpace(r.PostFormValue("code"))
	if code == "" {
		code = strings.Join(strings.Fields(strings.Join(r.PostForm["d"], "")), "")
	}
	method := "totp"
	passed := false
	if isDigits(code) {
		if step, match := auth.CheckTOTP(u.TOTPSecret, code, s.now(), u.TOTPLastStep); match {
			passed, err = s.auth.UseTOTPStep(ctx, step)
		}
	} else {
		method = "recovery"
		passed, err = s.auth.UseRecoveryCode(ctx, code)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !passed {
		s.audit.Record(ctx, audit.LoginTOTPFailed, ip, map[string]any{"method": method})
		retry(http.StatusUnauthorized, s.loc(r).T("err.code.wrong"))
		return
	}
	// Rotate: the half-finished session is replaced by a new token.
	if err := s.auth.DeleteSession(ctx, ses.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	trusted := r.PostFormValue("remember") == "on"
	ttl := sessionTTL
	if trusted {
		ttl = trustedTTL
	}
	token, err := s.auth.CreateSession(ctx, true, trusted, ttl, r.UserAgent(), ip)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.setSessionCookie(w, token, ttl)
	s.audit.Record(ctx, audit.LoginSuccess, ip, map[string]any{"method": method, "trusted": trusted})
	if method == "recovery" {
		left, _ := s.auth.RecoveryCodesLeft(ctx)
		s.audit.Record(ctx, audit.RecoveryUsed, ip, map[string]any{"left": left})
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if ses, ok := r.Context().Value(sessionKey{}).(*auth.Session); ok {
		if err := s.auth.DeleteSession(r.Context(), ses.ID); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.clearSessionCookie(w)
	s.audit.Record(r.Context(), audit.Logout, s.clientIP(r), nil)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
