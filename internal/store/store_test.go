package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"finance/internal/db"
	"finance/internal/dbtest"
	"finance/internal/ledger"
)

func TestPostgresLedger(t *testing.T) {
	pool := dbtest.Pool(t)
	ctx := context.Background()
	s := New(pool)

	// Migrating twice is a no-op.
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

	base, err := s.BaseCommodity(ctx)
	if err != nil || base.Code != "CLP" {
		t.Fatalf("base = %+v, %v", base, err)
	}
	usd, _ := s.CommodityByCode(ctx, "USD")
	acct := func(name string) ledger.Account {
		a, err := s.AccountByName(ctx, name)
		if err != nil {
			t.Fatalf("account %q: %v", name, err)
		}
		return a
	}
	checking, cardUSD, groceries, fx, card := acct("Checking"), acct("Credit card USD"), acct("Groceries"), acct("FX costs"), acct("Credit card")

	fri := ledger.Date(2026, time.November, 6)
	mon := ledger.Date(2026, time.November, 9)
	if err := s.SetPrice(ctx, usd.ID, base.ID, fri, "950", "manual"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPrice(ctx, usd.ID, base.ID, mon, "947.5", "manual"); err != nil {
		t.Fatal(err)
	}

	// Weekend lookup falls back to Friday.
	if v, ok, _ := s.LatestPrice(ctx, usd.ID, base.ID, ledger.Date(2026, time.November, 8)); !ok || v.RatString() != "950" {
		t.Errorf("Sunday price = %v, %v; want 950", v, ok)
	}

	svc := ledger.NewService(s, s, base, nil)
	if _, err := svc.Purchase(ctx, ledger.PurchaseRequest{Date: fri, PayingAccountID: cardUSD.ID, CategoryAccountID: groceries.ID, Amount: 3000}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Purchase(ctx, ledger.PurchaseRequest{Date: mon, PayingAccountID: cardUSD.ID, CategoryAccountID: groceries.ID, Amount: 2000}); err != nil {
		t.Fatal(err)
	}
	if bal, carry, _ := s.AccountTotals(ctx, cardUSD.ID, mon); bal != -5000 || carry != -47450 {
		t.Fatalf("card USD = %d / %d, want -5000 / -47450", bal, carry)
	}
	pay, err := svc.CardPayment(ctx, ledger.CardPaymentRequest{
		Date: mon, CheckingAccountID: checking.ID, CardPartAccountID: cardUSD.ID, FXAccountID: fx.ID, Paid: 5000, BasePaid: 48000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if bal, carry, _ := s.AccountTotals(ctx, cardUSD.ID, mon); bal != 0 || carry != 0 {
		t.Errorf("after payment card USD = %d / %d, want 0 / 0", bal, carry)
	}
	if bal, _, _ := s.AccountTotals(ctx, fx.ID, mon); bal != 550 {
		t.Errorf("FX costs = %d, want 550", bal)
	}

	// Update and delete go through the same path.
	pay.Description = "Card payment November"
	if err := svc.Update(ctx, pay); err != nil {
		t.Errorf("update: %v", err)
	}
	if err := svc.Delete(ctx, pay.ID); err != nil {
		t.Errorf("delete: %v", err)
	}
	if err := svc.Delete(ctx, pay.ID); err != ledger.ErrNotFound {
		t.Errorf("second delete: err = %v, want ErrNotFound", err)
	}

	// The database itself refuses an unbalanced transaction, bypassing the service.
	_, err = s.InsertTransaction(ctx, &ledger.Transaction{Date: mon, Status: ledger.StatusPending, Postings: []ledger.Posting{
		{AccountID: checking.ID, Amount: -100, BaseAmount: -100},
		{AccountID: groceries.ID, Amount: 90, BaseAmount: 90},
	}})
	if err == nil || !strings.Contains(err.Error(), "unbalanced") {
		t.Errorf("unbalanced insert: err = %v, want unbalanced", err)
	}
	// ...and a posting to a placeholder.
	_, err = s.InsertTransaction(ctx, &ledger.Transaction{Date: mon, Status: ledger.StatusPending, Postings: []ledger.Posting{
		{AccountID: card.ID, Amount: -100, BaseAmount: -100},
		{AccountID: groceries.ID, Amount: 100, BaseAmount: 100},
	}})
	if err == nil || !strings.Contains(err.Error(), "placeholder") {
		t.Errorf("placeholder insert: err = %v, want placeholder", err)
	}

	tree, err := s.AccountTree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range tree {
		if r.Name == "Expenses" && r.Carrying != 47450 {
			t.Errorf("Expenses rollup = %d, want 47450", r.Carrying)
		}
	}
}
