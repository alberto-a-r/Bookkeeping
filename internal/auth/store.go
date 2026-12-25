package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNoUser = errors.New("auth: no user set up")

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

type User struct {
	PasswordHash  string
	TOTPSecret    string
	TOTPConfirmed bool
	TOTPLastStep  int64
}

func (s *Store) User(ctx context.Context) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `SELECT password_hash, totp_secret, totp_confirmed, totp_last_step FROM app_user WHERE id = 1`).
		Scan(&u.PasswordHash, &u.TOTPSecret, &u.TOTPConfirmed, &u.TOTPLastStep)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNoUser
	}
	return u, err
}

// StartSetup stores the password and an unconfirmed TOTP secret. It may be
// repeated until setup is confirmed, and never overwrites a confirmed user.
func (s *Store) StartSetup(ctx context.Context, passwordHash, totpSecret string) error {
	tag, err := s.pool.Exec(ctx, `INSERT INTO app_user (id, password_hash, totp_secret) VALUES (1, $1, $2)
		ON CONFLICT (id) DO UPDATE SET password_hash = EXCLUDED.password_hash, totp_secret = EXCLUDED.totp_secret
		WHERE app_user.totp_confirmed = false`, passwordHash, totpSecret)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("auth: already set up")
	}
	return nil
}

// ConfirmSetup marks TOTP confirmed at step and replaces the recovery codes.
func (s *Store) ConfirmSetup(ctx context.Context, step int64, codeHashes []string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE app_user SET totp_confirmed = true, totp_last_step = $1 WHERE id = 1 AND NOT totp_confirmed`, step)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errors.New("auth: already set up")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM recovery_code`); err != nil {
			return err
		}
		for _, h := range codeHashes {
			if _, err := tx.Exec(ctx, `INSERT INTO recovery_code (code_hash) VALUES ($1)`, h); err != nil {
				return err
			}
		}
		return nil
	})
}

// ResetLogin removes the user, the recovery codes and every session, so
// /setup can run again. Ledger data is not touched. It reports whether a
// user existed.
func (s *Store) ResetLogin(ctx context.Context) (bool, error) {
	var existed bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, q := range []string{`DELETE FROM session`, `DELETE FROM recovery_code`} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `DELETE FROM app_user`)
		existed = tag.RowsAffected() > 0
		return err
	})
	return existed, err
}

// UseTOTPStep records step as used; false if it (or a later one) already was.
func (s *Store) UseTOTPStep(ctx context.Context, step int64) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE app_user SET totp_last_step = $1 WHERE id = 1 AND totp_last_step < $1`, step)
	return tag.RowsAffected() == 1, err
}

// UseRecoveryCode spends a recovery code; false if unknown or already used.
func (s *Store) UseRecoveryCode(ctx context.Context, code string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE recovery_code SET used_at = now() WHERE code_hash = $1 AND used_at IS NULL`, HashRecoveryCode(code))
	return tag.RowsAffected() == 1, err
}

func (s *Store) RecoveryCodesLeft(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM recovery_code WHERE used_at IS NULL`).Scan(&n)
	return n, err
}

type Session struct {
	ID        int64
	MFAPassed bool
	Trusted   bool
	ExpiresAt time.Time
}

// CreateSession stores a new session and returns its cookie token.
func (s *Store) CreateSession(ctx context.Context, mfaPassed, trusted bool, ttl time.Duration, userAgent, ip string) (string, error) {
	token, hash, err := NewToken()
	if err != nil {
		return "", err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO session (token_hash, mfa_passed, trusted, user_agent, ip, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + $6 * interval '1 second')`,
		hash, mfaPassed, trusted, userAgent, ip, int64(ttl/time.Second))
	return token, err
}

// SessionByToken returns the live session for a cookie token.
func (s *Store) SessionByToken(ctx context.Context, token string) (*Session, error) {
	var ses Session
	err := s.pool.QueryRow(ctx, `UPDATE session SET last_seen_at = now()
		WHERE token_hash = $1 AND expires_at > now()
		RETURNING id, mfa_passed, trusted, expires_at`, HashToken(token)).
		Scan(&ses.ID, &ses.MFAPassed, &ses.Trusted, &ses.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &ses, err
}

func (s *Store) DeleteSession(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM session WHERE id = $1`, id)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM session WHERE expires_at <= now()`)
	return tag.RowsAffected(), err
}
