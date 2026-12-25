// Command app runs the finance app: `app` (or `app serve`) migrates the
// database and serves HTTP; `app migrate` only migrates; `app unlock` lifts a
// login lockout; `app reset-login` removes the login so /setup can run again.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"finance/internal/audit"
	"finance/internal/auth"
	"finance/internal/db"
	"finance/internal/store"
	"finance/internal/web"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve", "migrate", "reset-login", "unlock":
	default:
		return fmt.Errorf("unknown command %q (use serve, migrate, reset-login or unlock)", cmd)
	}

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("DATABASE_URL: %w", err)
	}
	poolCfg.MaxConns = 5 // one user; keeps the managed database's connection count low
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		return fmt.Errorf("connecting to database: %w", err)
	}

	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	switch cmd {
	case "migrate":
		return nil
	case "unlock":
		return unlock(ctx, pool)
	case "reset-login":
		return resetLogin(ctx, pool)
	}

	cfg := web.Config{
		CookieSecure: envBool("COOKIE_SECURE", true),
		SetupToken:   os.Getenv("SETUP_TOKEN"),
		TrustProxy:   envBool("TRUST_PROXY", false),
	}
	if cfg.SetupToken != "" && len(cfg.SetupToken) < 24 {
		slog.Warn("SETUP_TOKEN is shorter than 24 characters; /setup stays disabled")
	}
	handler, srv, err := web.New(cfg, pool, store.New(pool))
	if err != nil {
		return err
	}
	go srv.CleanupLoop(ctx)

	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		port := os.Getenv("PORT")
		if port == "" {
			port = "8080"
		}
		addr = ":" + port
	}
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second, // statement uploads come later
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", addr, "cookie_secure", cfg.CookieSecure)
		errc <- httpSrv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutCtx, cancel2 := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel2()
	return httpSrv.Shutdown(shutCtx)
}

// unlock lifts a login lockout. Anyone who can run this already has the
// server and the database, so it asks for nothing more.
func unlock(ctx context.Context, pool *pgxpool.Pool) error {
	log := audit.New(pool)
	n, err := log.ClearFailures(ctx, time.Now().Add(-time.Hour))
	if err != nil {
		return err
	}
	log.Record(ctx, audit.LockoutCleared, "", map[string]any{"via": "command", "entries": n})
	fmt.Printf("Lockout lifted (%d failed attempts relabelled).\n", n)
	return nil
}

// resetLogin removes the password, authenticator link, recovery codes and
// sessions so /setup can run again. Ledger data is untouched.
func resetLogin(ctx context.Context, pool *pgxpool.Pool) error {
	existed, err := auth.NewStore(pool).ResetLogin(ctx)
	if err != nil {
		return err
	}
	audit.New(pool).Record(ctx, audit.SetupReset, "", map[string]any{"via": "command", "had_user": existed})
	if err := unlock(ctx, pool); err != nil {
		return err
	}
	fmt.Println("Login removed. Set SETUP_TOKEN (24+ characters), start the app and open /setup.")
	return nil
}

func envBool(name string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}
