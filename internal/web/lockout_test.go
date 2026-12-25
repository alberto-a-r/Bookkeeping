package web

import (
	"context"
	"testing"
	"time"

	"finance/internal/audit"
	"finance/internal/auth"
	"finance/internal/dbtest"
	"finance/internal/store"
)

func TestLockoutIsPerIP(t *testing.T) {
	pool := dbtest.Pool(t)
	ctx := context.Background()
	_, s, err := New(Config{}, pool, store.New(pool))
	if err != nil {
		t.Fatal(err)
	}
	locked := func(ip string) bool {
		t.Helper()
		l, err := s.lockedOut(ctx, ip)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	const attacker, owner = "203.0.113.9", "198.51.100.7"

	for i := 0; i < lockoutLimit-1; i++ {
		s.audit.Record(ctx, audit.LoginFailed, attacker, nil)
	}
	if locked(attacker) {
		t.Error("locked one attempt early")
	}
	s.audit.Record(ctx, audit.LoginTOTPFailed, attacker, nil)
	if !locked(attacker) {
		t.Error("attacker not locked after the limit")
	}
	if locked(owner) {
		t.Error("owner locked out by someone else's failures")
	}

	// Spread over many addresses, the global limit still applies.
	for i := lockoutLimit; i < globalLockoutLimit; i++ {
		s.audit.Record(ctx, audit.LoginFailed, "192.0.2."+string(rune('0'+i%10)), nil)
	}
	if !locked(owner) {
		t.Error("global limit did not apply")
	}

	n, err := s.audit.ClearFailures(ctx, time.Now().Add(-time.Hour))
	if err != nil || n != globalLockoutLimit {
		t.Errorf("ClearFailures = %d, %v; want %d", n, err, globalLockoutLimit)
	}
	if locked(attacker) || locked(owner) {
		t.Error("still locked after clearing")
	}
	// The entries are kept, relabelled.
	if kept, _ := s.audit.CountSince(ctx, time.Now().Add(-time.Hour), audit.LoginFailed+".cleared", audit.LoginTOTPFailed+".cleared"); kept != globalLockoutLimit {
		t.Errorf("relabelled entries = %d, want %d", kept, globalLockoutLimit)
	}
}

func TestResetLogin(t *testing.T) {
	pool := dbtest.Pool(t)
	ctx := context.Background()
	a := auth.NewStore(pool)

	if existed, err := a.ResetLogin(ctx); err != nil || existed {
		t.Fatalf("reset with no user = %v, %v", existed, err)
	}
	if err := a.StartSetup(ctx, "hash", "SECRET"); err != nil {
		t.Fatal(err)
	}
	if err := a.ConfirmSetup(ctx, 1, []string{"h1", "h2"}); err != nil {
		t.Fatal(err)
	}
	token, err := a.CreateSession(ctx, true, false, time.Hour, "ua", "ip")
	if err != nil {
		t.Fatal(err)
	}
	if ses, _ := a.SessionByToken(ctx, token); ses == nil {
		t.Fatal("session not found before reset")
	}

	if existed, err := a.ResetLogin(ctx); err != nil || !existed {
		t.Fatalf("reset = %v, %v", existed, err)
	}
	if _, err := a.User(ctx); err != auth.ErrNoUser {
		t.Errorf("user after reset: err = %v, want ErrNoUser", err)
	}
	if ses, _ := a.SessionByToken(ctx, token); ses != nil {
		t.Error("session survived the reset")
	}
	if left, _ := a.RecoveryCodesLeft(ctx); left != 0 {
		t.Errorf("recovery codes left = %d, want 0", left)
	}
	// Setup can run again.
	if err := a.StartSetup(ctx, "hash2", "SECRET2"); err != nil {
		t.Errorf("setup after reset: %v", err)
	}
}
