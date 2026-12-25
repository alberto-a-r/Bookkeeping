// Package web serves the server-rendered UI.
package web

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"finance/internal/audit"
	"finance/internal/auth"
	"finance/internal/i18n"
	"finance/internal/ledger"
	"finance/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const (
	pendingTTL         = 10 * time.Minute    // password accepted, waiting for the TOTP code
	sessionTTL         = 12 * time.Hour      // normal session
	trustedTTL         = 90 * 24 * time.Hour // "remember this device"
	lockoutWindow      = 15 * time.Minute
	lockoutLimit       = 10  // failed passwords + codes from one IP inside the window
	globalLockoutLimit = 100 // the same, from all IPs together
)

type Config struct {
	CookieSecure bool   // false only for local http development
	SetupToken   string // enables /setup until the user exists; at least 24 characters
	TrustProxy   bool   // read the client IP from X-Forwarded-For
}

type Server struct {
	cfg   Config
	pool  *pgxpool.Pool
	auth  *auth.Store
	audit *audit.Log
	store *store.Store
	pages map[string]*template.Template
	now   func() time.Time

	svcMu   sync.Mutex
	svc     *ledger.Service
	undo    undoStore
	imports pendingImports
}

func New(cfg Config, pool *pgxpool.Pool, st *store.Store) (http.Handler, *Server, error) {
	s := &Server{
		cfg: cfg, pool: pool, auth: auth.NewStore(pool), audit: audit.New(pool), store: st,
		pages: map[string]*template.Template{}, now: time.Now,
	}
	pageFiles, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		return nil, nil, err
	}
	for _, f := range pageFiles {
		name := strings.TrimPrefix(f, "templates/")
		if name == "layout.html" {
			continue
		}
		t, err := template.New(name).Funcs(templateFuncs).ParseFS(templateFS, "templates/layout.html", f)
		if err != nil {
			return nil, nil, fmt.Errorf("template %s: %w", name, err)
		}
		s.pages[strings.TrimSuffix(name, ".html")] = t
	}

	static, _ := fs.Sub(staticFS, "static")
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /healthz", s.health)

	mux.HandleFunc("GET /setup", s.setupForm)
	mux.HandleFunc("POST /setup", s.setupStart)
	mux.HandleFunc("POST /setup/confirm", s.setupConfirm)
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.loginPassword)
	mux.HandleFunc("GET /login/2fa", s.loginTOTPForm)
	mux.HandleFunc("POST /login/2fa", s.loginTOTP)

	mux.Handle("POST /logout", s.requireAuth(s.logout))
	mux.Handle("GET /{$}", s.requireAuth(s.home))
	mux.Handle("GET /settings", s.requireAuth(s.settings))
	mux.Handle("GET /styleguide", s.requireAuth(s.styleguide))
	mux.Handle("GET /transactions", s.requireAuth(s.transactions))
	mux.Handle("GET /transactions/new", s.requireAuth(s.txNew))
	mux.Handle("POST /transactions", s.requireAuth(s.txCreate))
	mux.Handle("POST /transactions/undo", s.requireAuth(s.txUndo))
	mux.Handle("GET /transactions/{id}", s.requireAuth(s.txDetail))
	mux.Handle("POST /transactions/{id}/delete", s.requireAuth(s.txDelete))
	mux.Handle("GET /export/transactions.csv", s.requireAuth(s.exportCSV))
	mux.Handle("GET /owed", s.requireAuth(s.owed))
	mux.Handle("GET /owed/{id}", s.requireAuth(s.owedPerson))
	mux.Handle("GET /owed/{id}/pay", s.requireAuth(s.owedPayForm))
	mux.Handle("POST /owed/{id}/pay", s.requireAuth(s.owedPay))
	mux.Handle("POST /owed/share/{share}/forgive", s.requireAuth(s.owedForgive))
	mux.Handle("GET /accounts", s.requireAuth(s.accounts))
	mux.Handle("GET /accounts/{id}", s.requireAuth(s.accountDetail))
	mux.Handle("GET /import/ezbookkeeping", s.requireAuth(s.importForm))
	mux.Handle("POST /import/ezbookkeeping/preview", s.requireAuth(s.importPreview))
	mux.Handle("POST /import/ezbookkeeping/retry", s.requireAuth(s.importRetry))
	mux.Handle("POST /import/ezbookkeeping/commit", s.requireAuth(s.importCommit))
	mux.HandleFunc("POST /lang", s.setLang)

	// Go's CrossOriginProtection rejects cross-site POSTs (CSRF) using the
	// browser's Sec-Fetch-Site and Origin headers.
	return s.headers(http.NewCrossOriginProtection().Handler(mux)), s, nil
}

// CleanupLoop deletes expired sessions every hour until ctx ends.
func (s *Server) CleanupLoop(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := s.auth.DeleteExpiredSessions(ctx); err != nil && ctx.Err() == nil {
			slog.Error("session cleanup failed", "err", err)
		} else if n > 0 {
			slog.Info("expired sessions deleted", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; "+
			"frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		if s.cfg.CookieSecure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.pool.Ping(ctx); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ok")
}

type data map[string]any

// render writes a page. Title is a translation key; every page also gets
// the request's Localizer as L, its path and the navigation.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, page string, d data) {
	t, ok := s.pages[page]
	if !ok {
		http.Error(w, "unknown page", http.StatusInternalServerError)
		return
	}
	l := s.loc(r)
	d["L"] = l
	d["Path"] = r.URL.Path
	d["Nav"] = navItems(r.URL.Path)
	d["Langs"] = i18n.Langs
	var buf strings.Builder
	if err := t.ExecuteTemplate(&buf, "layout", d); err != nil {
		slog.Error("render failed", "page", page, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprint(w, buf.String())
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1]) // the hop our proxy added
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
