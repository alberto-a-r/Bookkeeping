// Package audit records security-relevant events: logins, failures, script
// versions and settings changes. Entries are shown in Settings.
package audit

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Event names.
const (
	LoginFailed     = "login.failed"
	LoginTOTPFailed = "login.2fa_failed"
	LoginSuccess    = "login.success"
	LoginLocked     = "login.locked"
	Logout          = "logout"
	SetupStarted    = "setup.started"
	SetupCompleted  = "setup.completed"
	RecoveryUsed    = "recovery_code.used"
	SetupReset      = "setup.reset"
	ImportCommitted = "import.committed"
	LockoutCleared  = "lockout.cleared"
)

type Log struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Log { return &Log{pool: pool} }

// Record writes an entry. Failures are logged, never returned: the action
// being audited must not fail because the audit write did.
func (l *Log) Record(ctx context.Context, event, ip string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	b, _ := json.Marshal(detail)
	if _, err := l.pool.Exec(ctx, `INSERT INTO audit_log (event, ip, detail) VALUES ($1, $2, $3)`, event, ip, b); err != nil {
		slog.Error("audit write failed", "event", event, "err", err)
	}
}

// CountSince counts entries of the given events at or after since.
func (l *Log) CountSince(ctx context.Context, since time.Time, events ...string) (int, error) {
	var n int
	err := l.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = ANY($1) AND at >= $2`, events, since).Scan(&n)
	return n, err
}

// CountSinceIP is CountSince limited to one client address.
func (l *Log) CountSinceIP(ctx context.Context, since time.Time, ip string, events ...string) (int, error) {
	var n int
	err := l.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = ANY($1) AND at >= $2 AND ip = $3`, events, since, ip).Scan(&n)
	return n, err
}

// ClearFailures lifts any login lockout. Failed attempts since `since` are
// relabelled with a ".cleared" suffix rather than deleted, so the log keeps
// them. It returns how many entries were relabelled.
func (l *Log) ClearFailures(ctx context.Context, since time.Time) (int64, error) {
	tag, err := l.pool.Exec(ctx, `UPDATE audit_log SET event = event || '.cleared'
		WHERE event = ANY($1) AND at >= $2`, []string{LoginFailed, LoginTOTPFailed}, since)
	return tag.RowsAffected(), err
}

type Entry struct {
	At     time.Time
	Event  string
	IP     string
	Detail string
}

func (l *Log) Recent(ctx context.Context, limit int) ([]Entry, error) {
	rows, err := l.pool.Query(ctx, `SELECT at, event, ip, detail::text FROM audit_log ORDER BY at DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.At, &e.Event, &e.IP, &e.Detail); err != nil {
			return nil, err
		}
		if e.Detail == "{}" {
			e.Detail = ""
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
