package reimb

import (
	"context"
	"errors"
	"testing"
	"time"

	"finance/internal/dbtest"
	"finance/internal/events"
	"finance/internal/ledger"
	"finance/internal/store"
)

type fixture struct {
	ctx                                 context.Context
	st                                  *store.Store
	svc                                 *ledger.Service
	r                                   *Service
	checking, card, eatingOut, otherInc int64
	owed                                int64
}

func setup(t *testing.T) fixture {
	t.Helper()
	pool := dbtest.Pool(t)
	ctx := context.Background()
	st := store.New(pool)
	base, err := st.BaseCommodity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	svc := ledger.NewService(st, st, base, events.NewBus())
	f := fixture{ctx: ctx, st: st, svc: svc, r: New(st, svc)}
	for name, dst := range map[string]*int64{"Checking": &f.checking, "Credit card CLP": &f.card, "Restaurants": &f.eatingOut, "Other income": &f.otherInc} {
		a, err := st.AccountByName(ctx, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		*dst = a.ID
	}
	if f.owed, err = f.r.AccountID(ctx); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) balance(t *testing.T, id int64) int64 {
	t.Helper()
	b, _, err := f.st.AccountTotals(f.ctx, id, ledger.Date(2030, 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f fixture) person(t *testing.T, name string) int64 {
	t.Helper()
	id, err := f.st.ContactID(f.ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Code != code {
		t.Errorf("want error %q, got %v", code, err)
	}
}

func TestLunchForFour(t *testing.T) {
	f := setup(t)
	nov8 := ledger.Date(2026, time.November, 8)

	// Lunch for four, 40.000 on the card; three friends owe 10.000 each.
	lunch, err := f.r.SplitPurchase(f.ctx, ledger.PurchaseRequest{
		Date: nov8, PayingAccountID: f.card, CategoryAccountID: f.eatingOut, Amount: 40000, Description: "Lunch",
	}, []Share{{Name: "Ana", Amount: 10000}, {Name: " diego ", Amount: 10000}, {Name: "Sofía", Amount: 10000}})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.balance(t, f.eatingOut); got != 10000 {
		t.Errorf("spending = %d, want only your share 10000", got)
	}
	if got := f.balance(t, f.owed); got != 30000 {
		t.Errorf("owed = %d, want 30000", got)
	}
	people, err := f.st.OwedByPerson(f.ctx)
	if err != nil || len(people) != 3 || people[0].Open != 10000 || !people[0].Oldest.Equal(nov8) {
		t.Fatalf("owed by person = %+v, %v", people, err)
	}
	if f.person(t, "DIEGO") != f.person(t, "Diego") {
		t.Error("names should match without regard to case or spacing")
	}

	ana, diego, sofia := f.person(t, "Ana"), f.person(t, "Diego"), f.person(t, "Sofía")

	// Ana pays back in full into checking.
	if _, err := f.r.RecordRepayment(f.ctx, Repayment{ContactID: ana, AccountID: f.checking, Amount: 10000, Date: nov8.AddDate(0, 0, 1)}); err != nil {
		t.Fatal(err)
	}
	// Paying more than is owed, or someone who owes nothing, is refused.
	_, err = f.r.RecordRepayment(f.ctx, Repayment{ContactID: diego, AccountID: f.checking, Amount: 10001, Date: nov8})
	wantCode(t, err, "toomuch")
	_, err = f.r.RecordRepayment(f.ctx, Repayment{ContactID: ana, AccountID: f.checking, Amount: 1, Date: nov8})
	wantCode(t, err, "nothingowed")

	// Sofía pays 5.000 and the rest is forgiven: it becomes your spending.
	if _, err := f.r.RecordRepayment(f.ctx, Repayment{ContactID: sofia, AccountID: f.checking, Amount: 5000, Date: nov8}); err != nil {
		t.Fatal(err)
	}
	open, _ := f.st.Shares(f.ctx, store.ShareFilter{ContactID: sofia, OpenOnly: true})
	if len(open) != 1 || open[0].Status() != "partial" || open[0].Remaining() != 5000 {
		t.Fatalf("Sofía's share = %+v", open)
	}
	if _, err := f.r.Forgive(f.ctx, open[0].ID, nov8.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	if got := f.balance(t, f.eatingOut); got != 15000 {
		t.Errorf("spending after forgiving = %d, want 15000", got)
	}
	_, err = f.r.Forgive(f.ctx, open[0].ID, nov8)
	wantCode(t, err, "settled")

	// Diego's transfer was already recorded as income; link it.
	income, err := f.svc.Income(f.ctx, ledger.PurchaseRequest{Date: nov8.AddDate(0, 0, 3), PayingAccountID: f.checking, CategoryAccountID: f.otherInc, Amount: 10000})
	if err != nil {
		t.Fatal(err)
	}
	cands, err := f.st.UnlinkedIncome(f.ctx, nov8, 10)
	if err != nil || len(cands) != 1 || cands[0] != income.ID {
		t.Fatalf("unlinked income = %v, %v", cands, err)
	}
	if err := f.r.LinkIncome(f.ctx, income.ID, diego, nil); err != nil {
		t.Fatal(err)
	}
	wantCode(t, f.r.LinkIncome(f.ctx, income.ID, diego, nil), "linked")
	if got := f.balance(t, f.otherInc); got != 0 {
		t.Errorf("income after linking = %d, want 0", got)
	}

	// Everything is settled: nothing owed, and the account agrees.
	if got := f.balance(t, f.owed); got != 0 {
		t.Errorf("owed account = %d, want 0", got)
	}
	if people, _ := f.st.OwedByPerson(f.ctx); len(people) != 0 {
		t.Errorf("still owed: %+v", people)
	}
	shares, _ := f.st.Shares(f.ctx, store.ShareFilter{ExpenseTxID: lunch.ID})
	status := map[string]string{}
	for _, sh := range shares {
		status[sh.Name] = sh.Status()
	}
	if status["Ana"] != "settled" || status["diego"] != "settled" || status["Sofía"] != "forgiven" {
		t.Errorf("statuses = %v", status)
	}
}

func TestAllocationAndCleanup(t *testing.T) {
	f := setup(t)
	d1, d2 := ledger.Date(2026, time.November, 8), ledger.Date(2026, time.November, 20)
	split := func(date time.Time, desc string, amount int64) *ledger.Transaction {
		tx, err := f.r.SplitPurchase(f.ctx, ledger.PurchaseRequest{Date: date, PayingAccountID: f.card, CategoryAccountID: f.eatingOut, Amount: amount, Description: desc},
			[]Share{{Name: "Ana", Amount: amount / 2}})
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	split(d2, "Dinner", 30000) // Ana owes 15.000, newer
	first := split(d1, "Lunch", 20000)
	ana := f.person(t, "Ana")

	// 20.000 settles the oldest (10.000) first, then 10.000 of the dinner.
	if _, err := f.r.RecordRepayment(f.ctx, Repayment{ContactID: ana, AccountID: f.checking, Amount: 20000, Date: d2}); err != nil {
		t.Fatal(err)
	}
	open, _ := f.st.Shares(f.ctx, store.ShareFilter{ContactID: ana, OpenOnly: true})
	if len(open) != 1 || open[0].Title != "Dinner" || open[0].Remaining() != 5000 {
		t.Fatalf("open after oldest-first = %+v", open)
	}

	// Given allocations must add up and fit.
	_, err := f.r.RecordRepayment(f.ctx, Repayment{ContactID: ana, AccountID: f.checking, Amount: 5000, Date: d2,
		Allocations: []store.Allocation{{ShareID: open[0].ID, Amount: 4000}}})
	wantCode(t, err, "allocsum")

	// Splits need people with amounts.
	_, err = f.r.SplitPurchase(f.ctx, ledger.PurchaseRequest{Date: d1, PayingAccountID: f.card, CategoryAccountID: f.eatingOut, Amount: 1000}, nil)
	wantCode(t, err, "nopeople")
	_, err = f.r.SplitPurchase(f.ctx, ledger.PurchaseRequest{Date: d1, PayingAccountID: f.card, CategoryAccountID: f.eatingOut, Amount: 1000},
		[]Share{{Name: "Ana", Amount: 100}, {Name: "ana", Amount: 100}})
	wantCode(t, err, "twice")

	// Deleting a shared expense removes its shares.
	if has, _ := f.st.HasRepayments(f.ctx, first.ID); !has {
		t.Error("the lunch has a repayment")
	}
	if err := f.svc.Delete(f.ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	all, _ := f.st.Shares(f.ctx, store.ShareFilter{ContactID: ana})
	if len(all) != 1 || all[0].Title != "Dinner" {
		t.Errorf("shares after deleting the lunch = %+v", all)
	}
}
