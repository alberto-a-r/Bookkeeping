package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"finance/internal/dbtest"
	"finance/internal/i18n"
	"finance/internal/ledger"
	"finance/internal/store"
)

func post(t *testing.T, h http.HandlerFunc, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: langCookie, Value: "en"})
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func get(t *testing.T, h http.HandlerFunc, target string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.AddCookie(&http.Cookie{Name: langCookie, Value: "en"})
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

// The daily-use flow against a real database: add an expense, an income, a
// foreign purchase with a manual rate and a transfer; list, delete, undo, export.
func TestTransactionsFlow(t *testing.T) {
	pool := dbtest.Pool(t)
	ctx := context.Background()
	st := store.New(pool)
	_, s, err := New(Config{}, pool, st)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2026, 11, 14, 15, 0, 0, 0, time.UTC) }
	id := func(name string) string {
		a, err := st.AccountByName(ctx, name)
		if err != nil {
			t.Fatalf("account %q: %v", name, err)
		}
		return strconv.FormatInt(a.ID, 10)
	}
	usd, _ := st.CommodityByCode(ctx, "USD")
	clp, _ := st.CommodityByCode(ctx, "CLP")
	usdID, clpID := strconv.FormatInt(usd.ID, 10), strconv.FormatInt(clp.ID, 10)

	// The empty form renders with today's date in Chile.
	if w := get(t, s.txNew, "/transactions/new"); w.Code != 200 || !strings.Contains(w.Body.String(), `value="2026-11-14"`) {
		t.Fatalf("new form: %d", w.Code)
	}

	// A bad amount comes back with the error next to the field and the input kept.
	w := post(t, s.txCreate, "/transactions", url.Values{"kind": {"expense"}, "amount": {"abc"}, "currency": {clpID},
		"account": {id("Checking")}, "cat_expense": {id("Groceries")}, "date": {"2026-11-14"}, "payee": {"Lider"}})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "Type an amount above zero") || !strings.Contains(w.Body.String(), `value="Lider"`) {
		t.Fatalf("bad amount: %d", w.Code)
	}

	// Expense, saved as a template.
	w = post(t, s.txCreate, "/transactions", url.Values{"kind": {"expense"}, "amount": {"18.950"}, "currency": {clpID},
		"account": {id("Checking")}, "cat_expense": {id("Groceries")}, "date": {"2026-11-14"}, "payee": {"Lider"},
		"save_template": {"on"}})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "toast=saved.expense") {
		t.Fatalf("expense: %d %s", w.Code, w.Body.String())
	}
	templates, _ := st.Templates(ctx)
	if len(templates) != 1 || templates[0].Name != "Lider" {
		t.Fatalf("templates = %+v", templates)
	}

	// Income.
	w = post(t, s.txCreate, "/transactions", url.Values{"kind": {"income"}, "amount": {"1.850.000"}, "currency": {clpID},
		"account": {id("Checking")}, "cat_income": {id("Salary")}, "date": {"2026-11-13"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("income: %d %s", w.Code, w.Body.String())
	}

	// USD purchase with no rate yet: asks for one, then accepts it.
	usdForm := url.Values{"kind": {"expense"}, "amount": {"24,99"}, "currency": {usdID}, "account": {id("Credit card USD")},
		"cat_expense": {id("Other expenses")}, "date": {"2026-11-13"}, "payee": {"Amazon"}}
	w = post(t, s.txCreate, "/transactions", usdForm)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "There is no USD exchange rate") {
		t.Fatalf("missing rate: %d", w.Code)
	}
	usdForm.Set("rate", "947,5")
	if w = post(t, s.txCreate, "/transactions", usdForm); w.Code != http.StatusSeeOther {
		t.Fatalf("usd purchase: %d %s", w.Code, w.Body.String())
	}

	// Paying the USD card from checking is recorded as a card payment (no FX difference at the same rate).
	w = post(t, s.txCreate, "/transactions", url.Values{"kind": {"transfer"}, "amount": {"23.678"},
		"account": {id("Checking")}, "to_account": {id("Credit card USD")}, "to_amount": {"24,99"}, "date": {"2026-11-14"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("transfer: %d %s", w.Code, w.Body.String())
	}
	card, _ := st.AccountByName(ctx, "Credit card USD")
	if bal, carry, _ := st.AccountTotals(ctx, card.ID, ledger.Date(2026, 11, 30)); bal != 0 || carry != 0 {
		t.Errorf("card after payment = %d / %d, want 0 / 0", bal, carry)
	}
	checking, _ := st.AccountByName(ctx, "Checking")
	if bal, _, _ := st.AccountTotals(ctx, checking.ID, ledger.Date(2026, 11, 30)); bal != 1850000-18950-23678 {
		t.Errorf("checking = %d", bal)
	}

	// The list shows them grouped by day with month totals.
	body := get(t, s.transactions, "/transactions?month=2026-11&toast=saved.expense").Body.String()
	for _, want := range []string{"Today", "Yesterday", "Lider", "Amazon", "Groceries", "Expense saved", "US$</span>24", "Checking → Credit card USD"} {
		if !strings.Contains(body, want) {
			t.Errorf("list is missing %q", want)
		}
	}
	// Spent 18.950 + 23.678 = 42.628; earned 1.850.000.
	if !strings.Contains(body, "42.628") || !strings.Contains(body, "1.850.000") {
		t.Error("list totals are wrong")
	}
	if b := get(t, s.transactions, "/transactions?q=amaz").Body.String(); !strings.Contains(b, "Amazon") || strings.Contains(b, "Lider") {
		t.Error("search should find Amazon only")
	}
	if b := get(t, s.home, "/").Body.String(); !strings.Contains(b, "Latest transactions") || !strings.Contains(b, "Lider") {
		t.Error("home should list the latest transactions")
	}

	// Detail, delete and undo.
	views, _ := st.ListTransactions(ctx, store.TxFilter{Query: "Lider"})
	if len(views) != 1 {
		t.Fatalf("found %d Lider transactions", len(views))
	}
	txID := strconv.FormatInt(views[0].ID, 10)
	r := httptest.NewRequest(http.MethodGet, "/transactions/"+txID, nil)
	r.SetPathValue("id", txID)
	rec := httptest.NewRecorder()
	s.txDetail(rec, r)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Lider") {
		t.Fatalf("detail: %d", rec.Code)
	}
	r = httptest.NewRequest(http.MethodPost, "/transactions/"+txID+"/delete", nil)
	r.SetPathValue("id", txID)
	rec = httptest.NewRecorder()
	s.txDelete(rec, r)
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || loc.Query().Get("toast") != "deleted" || loc.Query().Get("undo") == "" {
		t.Fatalf("delete: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if views, _ := st.ListTransactions(ctx, store.TxFilter{Query: "Lider"}); len(views) != 0 {
		t.Error("transaction still there after delete")
	}
	token := loc.Query().Get("undo")
	if w = post(t, s.txUndo, "/transactions/undo", url.Values{"token": {token}}); !strings.Contains(w.Header().Get("Location"), "toast=restored") {
		t.Fatalf("undo: %s", w.Header().Get("Location"))
	}
	if views, _ := st.ListTransactions(ctx, store.TxFilter{Query: "Lider"}); len(views) != 1 {
		t.Error("undo did not bring the transaction back")
	}
	if w = post(t, s.txUndo, "/transactions/undo", url.Values{"token": {token}}); strings.Contains(w.Header().Get("Location"), "restored") {
		t.Error("an undo token worked twice")
	}

	// Export: header + one row per posting (2 + 2 + 2 + 2 postings).
	csvBody := get(t, s.exportCSV, "/export/transactions.csv").Body.String()
	lines := strings.Split(strings.TrimSpace(csvBody), "\n")
	if len(lines) != 9 || !strings.HasPrefix(lines[0], "transaction_id,date,payee") {
		t.Errorf("export has %d lines:\n%s", len(lines), csvBody)
	}
	if !strings.Contains(csvBody, "-24.99,USD,-23678") {
		t.Errorf("export should carry the USD posting with a dot decimal:\n%s", csvBody)
	}
}

func TestDescribe(t *testing.T) {
	base := ledger.Commodity{ID: 1, Code: "CLP"}
	l := i18n.For("en")
	orig := int64(-8200)
	expense := describe(store.TxView{ID: 1, Payee: "Airbnb", Status: ledger.StatusPending, Legs: []store.Leg{
		{AccountName: "Debit", AccountType: ledger.Asset, Amount: -84200, BaseAmount: -84200, Code: "CLP", Original: &orig, OriginalCode: "EUR", OriginalDecim: 2, IsEstimated: true},
		{AccountName: "Travel", AccountType: ledger.Expense, Amount: 84200, BaseAmount: 84200, Code: "CLP"},
	}}, base, l)
	if expense.Kind != "expense" || expense.Category != "Travel" || expense.Account != "Debit" || expense.SubAmount != "−€82,00" || !expense.Estimated || !expense.Pending {
		t.Errorf("expense row = %+v", expense)
	}
	if !strings.Contains(string(expense.Amount), "−$</span>84.200") {
		t.Errorf("expense amount = %s", expense.Amount)
	}
	income := describe(store.TxView{ID: 2, Description: "November", Status: ledger.StatusCleared, Legs: []store.Leg{
		{AccountName: "Checking", AccountType: ledger.Asset, Amount: 1850000, BaseAmount: 1850000, Code: "CLP"},
		{AccountName: "Salary", AccountType: ledger.Income, Amount: -1850000, BaseAmount: -1850000, Code: "CLP"},
	}}, base, l)
	if income.Kind != "income" || income.Title != "November" || !strings.Contains(string(income.Amount), "amt-income") || income.Pending {
		t.Errorf("income row = %+v", income)
	}
}

func TestDescribeReimbursements(t *testing.T) {
	base := ledger.Commodity{ID: 1, Code: "CLP"}
	l := i18n.For("en")
	owed := store.Leg{AccountName: "Reimbursements owed", AccountType: ledger.Asset, AccountKind: "receivable", Code: "CLP"}
	leg := func(name string, typ ledger.AccountType, amount int64) store.Leg {
		return store.Leg{AccountName: name, AccountType: typ, Amount: amount, BaseAmount: amount, Code: "CLP"}
	}
	o := func(amount int64) store.Leg { x := owed; x.Amount, x.BaseAmount = amount, amount; return x }

	split := describe(store.TxView{Payee: "Liguria", Legs: []store.Leg{leg("Card", ledger.Liability, -40000), leg("Restaurants", ledger.Expense, 10000), o(30000)}}, base, l)
	if split.Kind != "expense" || !split.Split || split.Signed != -10000 || split.Category != "Restaurants" {
		t.Errorf("split = %+v", split)
	}
	repay := describe(store.TxView{Payee: "Ana", Legs: []store.Leg{o(-10000), leg("Checking", ledger.Asset, 10000)}}, base, l)
	if repay.Kind != "repayment" || repay.Signed != 0 || repay.Category != "Repayment" {
		t.Errorf("repayment = %+v", repay)
	}
	forgiven := describe(store.TxView{Payee: "Sofía", Legs: []store.Leg{o(-5000), leg("Restaurants", ledger.Expense, 5000)}}, base, l)
	if forgiven.Kind != "expense" || forgiven.Signed != -5000 || forgiven.Account != "Forgiven" {
		t.Errorf("forgiven = %+v", forgiven)
	}
}
