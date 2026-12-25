package ezb

import (
	"context"
	"strings"
	"testing"
	"time"

	"finance/internal/dbtest"
	"finance/internal/events"
	"finance/internal/ledger"
	"finance/internal/store"
)

const sample = "\xef\xbb\xbfTime,Timezone,Type,Category,Sub Category,Account,Account Currency,Amount,Account2,Account2 Currency,Account2 Amount,Geographic Location,Tags,Description\n" +
	"2026-12-14 13:36:55,-03:00,Expense,Food & Drink,Food,Banco Uno,CLP,5000.00,,,,,,Café\n" +
	"2026-12-14 13:36:55,-03:00,Expense,Food & Drink,Food,Banco Uno,CLP,5000.00,,,,,,Café\n" +
	"2026-12-10 00:00:00,-03:00,Expense,Entertainment,Sports & Fitness,Tarjeta Visa,CLP,30000.00,,,,,Want,Gimnasio\n" +
	"2026-12-04 00:00:00,-03:00,Expense,Entertainment,Subscriptions,Cuenta Dólares,USD,9.22,,,,,,Música\n" +
	"2026-12-02 00:00:00,-03:00,Income,Miscellaneous,Other Income,Banco Uno,CLP,150000.00,,,,,,Sueldo\n" +
	"2026-11-27 10:48:43,-03:00,Transfer,General Transfer,Credit Card Repayment,Banco Uno,CLP,20000.00,Tarjeta Visa,CLP,20000.00,,,\n" +
	"2026-01-08 09:02:08,-03:00,Balance Modification,,,Cuenta Dólares,USD,20.00,,,,,,\n" +
	"2025-11-22 18:14:38,-03:00,Balance Modification,,,Banco Uno,CLP,1000000.00,,,,,,\n" +
	"2025-11-22 18:15:28,-03:00,Balance Modification,,,Dep\xf3sito a plazo Banco Sur,CLP,1500000.00,,,,,,\n"

func TestParse(t *testing.T) {
	rows, err := Parse(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 9 {
		t.Fatalf("got %d rows", len(rows))
	}
	if rows[0].Type != TypeBalance || rows[0].Date.Format(time.DateOnly) != "2025-11-22" || rows[1].Account != "Banco Uno" {
		t.Errorf("first row should be the oldest in file order: %+v", rows[0])
	}
	if rows[0].Account != "Depósito a plazo Banco Sur" {
		t.Errorf("Windows-1252 field not decoded: %q", rows[0].Account)
	}
	if rows[len(rows)-1].Description != "Café" || rows[len(rows)-1].Hash == rows[len(rows)-2].Hash {
		t.Error("two identical rows must keep different fingerprints")
	}
	again, _ := Parse(strings.NewReader(sample))
	if again[3].Hash != rows[3].Hash {
		t.Error("fingerprints must be stable across reads")
	}
	if _, err := Parse(strings.NewReader("a,b\n1,2\n")); err == nil {
		t.Error("a CSV that is not an export should be refused")
	}
	if _, err := Parse(strings.NewReader(strings.Replace(sample, "5000.00", "abc", 1))); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("bad amount should name its line, got %v", err)
	}
}

func TestGuessKind(t *testing.T) {
	cases := map[string]string{"Banco Uno": "checking", "Tarjeta Visa": "credit_card", "Billetera": "cash", "Fondo mutuo": "fund",
		"Depósito a plazo Banco Sur": "deposit", "Cuenta de ahorro": "savings", "Cuenta Vista": "checking"}
	for name, want := range cases {
		if got := GuessKind(name); got != want {
			t.Errorf("GuessKind(%q) = %s, want %s", name, got, want)
		}
	}
}

func TestApply(t *testing.T) {
	pool := dbtest.Pool(t)
	ctx := context.Background()
	st := store.New(pool)
	base, _ := st.BaseCommodity(ctx)
	svc := ledger.NewService(st, st, base, events.NewBus())
	rows, err := Parse(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := MakePlan(ctx, st, rows)
	if err != nil {
		t.Fatal(err)
	}
	if plan.New != 9 || len(plan.Accounts) != 4 || plan.Categories != 4 || len(plan.ForeignYears) != 1 {
		t.Fatalf("plan = new %d, accounts %d, categories %d, years %v", plan.New, len(plan.Accounts), plan.Categories, plan.ForeignYears)
	}
	fetched := 0
	source := func(_ context.Context, code string, year int) (map[time.Time]string, error) {
		fetched++
		return map[time.Time]string{ledger.Date(year, 1, 2): "900", ledger.Date(year, 12, 3): "950.5"}, nil
	}
	res, err := Apply(ctx, st, svc, plan, Options{HideUnused: true}, source)
	if err != nil {
		t.Fatal(err)
	}
	if res.Imported != 9 || len(res.Errors) != 0 || res.CreatedAccounts != 4 || fetched != 1 {
		t.Fatalf("result = %+v", res)
	}
	for _, b := range res.Balances {
		if !b.OK() {
			t.Errorf("%s: ledger %d, file %d", b.Name, b.Ledger, b.File)
		}
	}
	card, _ := st.AccountByName(ctx, "Tarjeta Visa")
	if card.Type != ledger.Liability || card.Kind != "credit_card" {
		t.Errorf("card account = %+v", card)
	}
	usd, _ := st.AccountByName(ctx, "Cuenta Dólares")
	// +20.00 on Jan 8 at 900, −9.22 on Dec 4 at 950.5 → 10.78 USD, carried at 18000 − 8764.
	if bal, carry, _ := st.AccountTotals(ctx, usd.ID, ledger.Date(2027, 1, 1)); bal != 1078 || carry != 18000-8764 {
		t.Errorf("USD account = %d / %d", bal, carry)
	}
	food, err := st.AccountByName(ctx, "Food")
	if err != nil || food.Type != ledger.Expense {
		t.Errorf("category leaf: %+v %v", food, err)
	}
	groceries, _ := st.AccountByName(ctx, "Groceries")
	if !groceries.Archived {
		t.Error("an unused example category should be hidden")
	}
	fx, _ := st.AccountByName(ctx, "FX costs")
	if fx.Archived {
		t.Error("FX costs is used by a setting and must stay")
	}

	// Importing the same file again changes nothing.
	plan2, _ := MakePlan(ctx, st, rows)
	if plan2.New != 0 || plan2.AlreadyDone != 9 {
		t.Fatalf("second plan: new %d, done %d", plan2.New, plan2.AlreadyDone)
	}
	for _, a := range plan2.Accounts {
		if a.Default.ExistingID == 0 {
			t.Errorf("%s should map to the account created before", a.Name)
		}
	}
	res2, err := Apply(ctx, st, svc, plan2, Options{}, nil)
	if err != nil || res2.Imported != 0 || res2.Skipped != 9 || res2.CreatedAccounts != 0 {
		t.Fatalf("second import = %+v, %v", res2, err)
	}
}

func TestApplyManualRate(t *testing.T) {
	pool := dbtest.Pool(t)
	ctx := context.Background()
	st := store.New(pool)
	base, _ := st.BaseCommodity(ctx)
	svc := ledger.NewService(st, st, base, nil)
	rows, _ := Parse(strings.NewReader(sample))
	plan, _ := MakePlan(ctx, st, rows)
	failing := func(context.Context, string, int) (map[time.Time]string, error) {
		return nil, context.DeadlineExceeded
	}
	// No rates at all: the two USD rows fail and are reported; the rest import.
	res, err := Apply(ctx, st, svc, plan, Options{}, failing)
	if err != nil {
		t.Fatal(err)
	}
	if res.Imported != 7 || len(res.Errors) != 2 || res.RateNote == "" {
		t.Fatalf("without rates = %+v", res)
	}
	// With a manual rate the missing rows go in on the next run.
	plan, _ = MakePlan(ctx, st, rows)
	res, err = Apply(ctx, st, svc, plan, Options{ManualRates: map[string]string{"USD": "1000"}}, failing)
	if err != nil || res.Imported != 2 || len(res.Errors) != 0 {
		t.Fatalf("with manual rate = %+v, %v", res, err)
	}
}
