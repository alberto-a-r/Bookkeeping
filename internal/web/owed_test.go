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
	"finance/internal/ledger"
	"finance/internal/store"
)

// call runs a handler with path values, as the router would.
func call(t *testing.T, h http.HandlerFunc, method, target string, form url.Values, vals map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if form != nil {
		r = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	for k, v := range vals {
		r.SetPathValue(k, v)
	}
	r.AddCookie(&http.Cookie{Name: langCookie, Value: "en"})
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestOwedFlow(t *testing.T) {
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
	clp, _ := st.CommodityByCode(ctx, "CLP")
	usd, _ := st.CommodityByCode(ctx, "USD")
	lunch := url.Values{"kind": {"expense"}, "amount": {"40.000"}, "currency": {strconv.FormatInt(clp.ID, 10)},
		"account": {id("Credit card CLP")}, "cat_expense": {id("Restaurants")}, "date": {"2026-11-08"}, "payee": {"Liguria"},
		"split": {"on"}, "split_mode": {"equal"}, "person": {"Ana", "Diego", "Sofía"}, "share": {"", "", ""}}

	// The form shows the split card.
	if body := get(t, s.txNew, "/transactions/new").Body.String(); !strings.Contains(body, "Split with others") {
		t.Fatal("split card missing from the form")
	}

	// Mistakes come back on the split card, with the people kept.
	bad := url.Values{}
	for k, v := range lunch {
		bad[k] = v
	}
	bad.Set("split_mode", "custom")
	bad["share"] = []string{"30.000", "20.000", ""}
	w := post(t, s.txCreate, "/transactions", bad)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "Each person needs an amount") || !strings.Contains(w.Body.String(), `value="Diego"`) {
		t.Fatalf("bad split: %d", w.Code)
	}
	bad["share"] = []string{"30.000", "20.000", "1"}
	if w = post(t, s.txCreate, "/transactions", bad); !strings.Contains(w.Body.String(), "more than the expense") {
		t.Fatalf("too much owed: %d", w.Code)
	}
	bad.Set("currency", strconv.FormatInt(usd.ID, 10))
	if w = post(t, s.txCreate, "/transactions", bad); !strings.Contains(w.Body.String(), "Only expenses in CLP can be split") {
		t.Fatalf("foreign split: %d", w.Code)
	}

	// Lunch for four, split equally.
	w = post(t, s.txCreate, "/transactions", lunch)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "toast=saved.split") {
		t.Fatalf("split: %d %s", w.Code, w.Body.String())
	}
	people, _ := st.OwedByPerson(ctx)
	if len(people) != 3 || people[0].Open != 10000 {
		t.Fatalf("owed = %+v", people)
	}
	var ana, sofia store.PersonOwed
	for _, p := range people {
		switch p.Name {
		case "Ana":
			ana = p
		case "Sofía":
			sofia = p
		}
	}
	anaID, sofiaID := strconv.FormatInt(ana.ContactID, 10), strconv.FormatInt(sofia.ContactID, 10)

	body := get(t, s.owed, "/owed").Body.String()
	for _, want := range []string{"Owed to me", "Ana", "Diego", "Sofía", "3 people"} {
		if !strings.Contains(body, want) {
			t.Errorf("owed page lacks %q", want)
		}
	}
	if body := get(t, s.home, "/").Body.String(); !strings.Contains(body, "3 people") {
		t.Error("home lacks the owed card")
	}

	// The expense detail lists who shares it.
	shares, _ := st.Shares(ctx, store.ShareFilter{ContactID: ana.ContactID})
	expense := strconv.FormatInt(shares[0].ExpenseTxID, 10)
	body = call(t, s.txDetail, "GET", "/transactions/"+expense, nil, map[string]string{"id": expense}).Body.String()
	if !strings.Contains(body, "Split with") || !strings.Contains(body, "Pending") || !strings.Contains(body, "$0 of $30.000 back") {
		t.Error("detail lacks the split section")
	}

	// Ana pays back into checking.
	body = call(t, s.owedPayForm, "GET", "/owed/"+anaID+"/pay", nil, map[string]string{"id": anaID}).Body.String()
	if !strings.Contains(body, "Payment from Ana") || !strings.Contains(body, `value="10.000"`) {
		t.Fatal("payment form")
	}
	w = call(t, s.owedPay, "POST", "/owed/"+anaID+"/pay", url.Values{"mode": {"new"}, "amount": {"20.000"}, "account": {id("Checking")}, "date": {"2026-11-10"}}, map[string]string{"id": anaID})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "more than they owe") {
		t.Fatalf("overpay: %d", w.Code)
	}
	w = call(t, s.owedPay, "POST", "/owed/"+anaID+"/pay", url.Values{"mode": {"new"}, "amount": {"10.000"}, "account": {id("Checking")}, "date": {"2026-11-10"}}, map[string]string{"id": anaID})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("repay: %d %s", w.Code, w.Body.String())
	}

	// Now the lunch can't be deleted.
	w = call(t, s.txDelete, "POST", "/transactions/"+expense+"/delete", url.Values{}, map[string]string{"id": expense})
	if !strings.Contains(w.Header().Get("Location"), "err=repaid") {
		t.Fatalf("delete with repayments: %s", w.Header().Get("Location"))
	}

	// Sofía's transfer was recorded as income: link it.
	w = post(t, s.txCreate, "/transactions", url.Values{"kind": {"income"}, "amount": {"10.000"}, "currency": {strconv.FormatInt(clp.ID, 10)},
		"account": {id("Checking")}, "cat_income": {id("Other income")}, "date": {"2026-11-12"}, "payee": {"Sofía"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("income: %d", w.Code)
	}
	body = call(t, s.owedPayForm, "GET", "/owed/"+sofiaID+"/pay?mode=link", nil, map[string]string{"id": sofiaID}).Body.String()
	if !strings.Contains(body, "Same amount") || !strings.Contains(body, "checked") {
		t.Fatal("link form lacks the matching income")
	}
	income, _ := st.UnlinkedIncome(ctx, ledger.Date(2026, 11, 1), 5)
	w = call(t, s.owedPay, "POST", "/owed/"+sofiaID+"/pay", url.Values{"mode": {"link"}, "tx": {strconv.FormatInt(income[0], 10)}}, map[string]string{"id": sofiaID})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}

	// Diego's share is forgiven.
	diego, _ := st.Shares(ctx, store.ShareFilter{ExpenseTxID: shares[0].ExpenseTxID})
	for _, sh := range diego {
		if sh.Name == "Diego" {
			sid := strconv.FormatInt(sh.ID, 10)
			w = call(t, s.owedForgive, "POST", "/owed/share/"+sid+"/forgive", url.Values{}, map[string]string{"share": sid})
			if !strings.Contains(w.Header().Get("Location"), "toast=forgiven") {
				t.Fatalf("forgive: %s", w.Header().Get("Location"))
			}
		}
	}
	if total, _ := st.TotalOwed(ctx); total != 0 {
		t.Errorf("still owed %d", total)
	}
	body = call(t, s.owedPerson, "GET", "/owed/"+anaID, nil, map[string]string{"id": anaID}).Body.String()
	if !strings.Contains(body, "Owes you nothing") || !strings.Contains(body, "Liguria") {
		t.Error("person page after settling")
	}

	// Deleting a split expense nobody has paid, then undoing, keeps its shares.
	w = post(t, s.txCreate, "/transactions", lunch)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("second split: %d", w.Code)
	}
	open, _ := st.Shares(ctx, store.ShareFilter{OpenOnly: true})
	second := strconv.FormatInt(open[0].ExpenseTxID, 10)
	w = call(t, s.txDelete, "POST", "/transactions/"+second+"/delete", url.Values{}, map[string]string{"id": second})
	loc, _ := url.Parse(w.Header().Get("Location"))
	if loc.Query().Get("undo") == "" {
		t.Fatalf("delete: %s", w.Header().Get("Location"))
	}
	if total, _ := st.TotalOwed(ctx); total != 0 {
		t.Errorf("owed after delete = %d", total)
	}
	post(t, s.txUndo, "/transactions/undo", url.Values{"token": {loc.Query().Get("undo")}})
	if total, _ := st.TotalOwed(ctx); total != 30000 {
		t.Errorf("owed after undo = %d, want 30000", total)
	}
}
