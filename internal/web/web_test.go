package web

import (
	"finance/internal/store"
	"html/template"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"finance/internal/audit"
	"finance/internal/ezb"
	"finance/internal/i18n"
)

func testPages() map[string]data {
	return map[string]data{
		"setup":      {"Title": "setup.title", "MinLen": 12, "Error": "bad token", "ErrField": "token"},
		"setup_totp": {"Title": "setup.totp.title", "QR": template.URL("data:image/png;base64,AAAA"), "Secret": "ABC", "Token": "t", "NoLang": true},
		"setup_done": {"Title": "setup.done.title", "Codes": []string{"aaaa-bbbb-cccc-dddd"}, "NoLang": true},
		"login":      {"Title": "login.title", "NotSetUp": false, "Error": "wrong", "ErrField": "password"},
		"login_2fa":  {"Title": "twofa.title", "Error": "wrong", "Remember": true},
		"home": {"Title": "home.title", "Authed": true, "Empty": false, "Greeting": "home.hello.morning", "Today": "Lunes 14 de diciembre",
			"Available": amountHTML("CLP", 1284500, 0, false), "Liquid": []liquidRow{{Name: "Banco Uno", Amount: amountHTML("CLP", 1284500, 0, false)}},
			"Spent": amountHTML("CLP", 642310, 0, false), "Compare": "x", "ThisLine": template.HTMLAttr(`d="M0 1 L1 2"`), "LastLine": template.HTMLAttr(`d="M0 1"`),
			"ThisName": "Diciembre", "LastName": "Noviembre",
			"Recent": []txRow{{ID: 1, Kind: "expense", Title: "Lider", Initial: "L", Color: 2, Meta: "Food · Banco Uno", Amount: amountHTML("CLP", -18950, 0, true)}}},
		"accounts": {"Title": "acc.title", "Authed": true, "Period": "3m", "Periods": periods, "NetWorth": amountHTML("CLP", 1, 0, false),
			"Change": "+$1 (0,1%) in the last 3 months", "Trend": "up", "Line": template.HTMLAttr(`d="M0 1 L1 2"`), "Area": template.HTMLAttr(`d="M0 1 Z"`),
			"Groups": []accountGroup{{Title: "acc.group.cards", Total: amountHTML("CLP", -1, 0, false), Rows: []accountListRow{{ID: 3, Name: "Tarjeta Visa", Meta: "Credit card", Amount: amountHTML("CLP", -350000, 0, false), Sub: "Includes US$1,00"}}}}},
		"account": {"Title": "acc.detail", "Authed": true, "Name": "Credit card", "IsCard": true, "Total": amountHTML("CLP", 5, 0, false), "TotalNote": "n",
			"Tabs": []partTab{{ID: 1, Label: "Credit card CLP · CLP", Selected: true}, {ID: 2, Label: "Credit card USD · USD"}}, "ParentID": int64(9),
			"Balance": amountHTML("USD", 2499, 2, false), "BalanceBase": "Booked at $23.678", "Kind": "Credit card",
			"AddHref": "/transactions/new?account=1", "PayHref": "/transactions/new?kind=transfer", "PayLabel": "Pay US$24,99",
			"ListHref": "/transactions?account=1", "More": false,
			"Groups": []txGroup{{Label: "Today", Total: amountHTML("CLP", -1, 0, true), Rows: []txRow{{ID: 1, Kind: "transfer", Icon: "swap", Title: "x", Meta: "a → b", Amount: amountHTML("CLP", 1, 0, false)}}}}},
		"import": {"Title": "imp.title", "Authed": true, "Error": "bad file"},
		"import_preview": {"Title": "imp.preview", "Authed": true, "Token": "t", "FileName": "f.csv", "From": "01-11-2024", "To": "14-12-2026",
			"Plan":     &ezb.Plan{New: 643, ByType: map[string]int{"Expense": 549}, ForeignCodes: []string{"USD"}},
			"Accounts": []importAccountRow{{Key: "acct_0", Name: "Banco Uno", Currency: "CLP", Rows: 120, Balance: "$1", Choice: "new:checking"}},
			"Options":  []importOption{{Value: "new:checking", Label: "New: checking", Group: "new"}, {Value: "acct:1", Label: "Checking · CLP", Group: "existing"}},
			"Foreign":  "USD", "Years": "2026", "Unknown": ""},
		"import_done": {"Title": "imp.done", "Authed": true, "Token": "t", "AllOK": false, "HasErrors": true,
			"Res":      &ezb.Result{Imported: 641, Errors: []ezb.RowError{{Line: 4, Err: "missing rate"}}, RateNote: "offline"},
			"Balances": []balanceRow{{Name: "Banco Uno", File: "$1", Ledger: "$2", Diff: "$1"}}},
		"settings": {"Title": "settings.title", "Authed": true, "CodesLeft": 9, "Audit": []audit.Entry{
			{At: time.Date(2026, 11, 11, 9, 30, 0, 0, time.UTC), Event: "login.success", IP: "1.2.3.4", Detail: `{"method":"totp"}`},
		}},
		"styleguide": {"Title": "sg.title", "Authed": true, "Tokens": tokenNames, "Missing": i18n.Missing()},
		"transactions": {"Title": "tx.title", "Authed": true, "MonthName": "November 2026", "Month": "2026-11", "Prev": "2026-10", "Next": "2026-12",
			"Query": "", "AccountID": int64(0), "Searching": false, "Toast": "Saved", "Undo": "abc",
			"Spent": amountHTML("CLP", 1, 0, false), "Earned": amountHTML("CLP", 1, 0, true), "Net": amountHTML("CLP", 0, 0, false),
			"Groups": []txGroup{{Label: "Today", Rows: []txRow{{ID: 1, Kind: "expense", Icon: "arrow-up", Title: "Lider", Category: "Groceries",
				Account: "Checking", Amount: amountHTML("CLP", -18950, 0, true), Estimated: true, Pending: true}}}}},
		"owed": {"Title": "owed.title", "Authed": true, "Total": amountHTML("CLP", 30000, 0, false), "Summary": "3 people",
			"People": []owedPersonRow{{ID: 1, Name: "Ana", Initial: "A", Color: 1, Meta: "1 item", Old: true, Amount: amountHTML("CLP", 10000, 0, false)}},
			"Recent": []paymentRow{{What: "Ana paid $10.000", Meta: "9 Nov", Amount: amountHTML("CLP", 10000, 0, true)}, {What: "x", Meta: "y", Forgiven: true, Amount: "$1"}},
			"Toast":  "Payment recorded"},
		"owed_person": {"Title": "owed.person", "Authed": true, "Contact": store.Contact{ID: 1, Name: "Ana"}, "Initial": "A", "Color": 1,
			"Total": amountHTML("CLP", 10000, 0, false), "Open": true, "Error": "nothing left",
			"Items":   []openItemRow{{ShareID: 1, ExpenseTxID: 2, Title: "Liguria", Meta: "8 Nov", Left: amountHTML("CLP", 5000, 0, false), LeftPlain: "$5.000", Paid: 5000, Expected: 10000}},
			"History": []paymentRow{{What: "$5.000 · Liguria", Meta: "9 Nov", Amount: amountHTML("CLP", 5000, 0, true)}}},
		"owed_pay": {"Title": "owed.pay.title", "Authed": true, "Contact": store.Contact{ID: 1, Name: "Ana"}, "F": payForm{Mode: "link"}, "Open": true,
			"TotalPlain": "$10.000", "Error": "pick one",
			"Incoming": []incomingRow{{ID: 3, Title: "Ana", Meta: "12 Nov · Checking", Amount: amountHTML("CLP", 10000, 0, true), Match: true, Checked: true}}},
		"tx_form": {"Title": "tx.new.expense", "Authed": true, "F": txForm{Kind: "expense", Date: "2026-11-14", Split: true, SplitMode: "custom", People: []splitPerson{newSplitPerson("Ana", "10.000")}},
			"Errs": map[string]string{"amount": "bad amount"}, "Preview": "{}", "OpenDetails": false,
			"Templates": []formTemplate{{Kind: "expense"}}, "Contacts": []store.Contact{{ID: 1, Name: "Ana"}}},
		"tx_detail": {"Title": "tx.detail", "Authed": true, "ID": int64(1), "Month": "2026-11", "Date": "14-11-2026", "Status": "Pending",
			"Description": "", "Notes": "", "Row": txRow{Title: "Lider", Category: "Groceries", Amount: amountHTML("CLP", -18950, 0, true)},
			"Legs":      []txLegRow{{Account: "Checking", Amount: amountHTML("CLP", -18950, 0, false)}},
			"Split":     []splitRow{{ContactID: 1, Name: "Ana", Initial: "A", Status: "Pending", Badge: "badge-warning", Amount: amountHTML("CLP", 10000, 0, false)}},
			"SplitBack": "$0 of $10.000 back", "SplitPay": "/owed/1/pay", "PaymentOf": "Payment from Ana", "PaymentHref": "/owed/1", "Error": "repaid"},
	}
}

func renderPage(t *testing.T, s *Server, name, lang string, d data) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: langCookie, Value: lang})
	w := httptest.NewRecorder()
	s.render(w, r, http.StatusOK, name, d)
	if w.Code != http.StatusOK {
		t.Fatalf("%s (%s): status %d: %s", name, lang, w.Code, w.Body.String())
	}
	return w.Body.String()
}

// Every page renders in both languages, with no untranslated key left
// showing and no inline style (the Content-Security-Policy would drop it).
func TestPagesRender(t *testing.T) {
	_, s, err := New(Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pages := testPages()
	if len(s.pages) != len(pages) {
		t.Errorf("parsed %d pages, tested %d", len(s.pages), len(pages))
	}
	rawKey := regexp.MustCompile(`>\s*[a-z]+(\.[a-z0-9]+)+\s*<`)
	for _, lang := range i18n.Langs {
		for name := range pages {
			body := renderPage(t, s, name, lang, testPages()[name])
			if strings.Contains(body, ` style="`) {
				t.Errorf("%s: inline style attribute", name)
			}
			if !strings.Contains(body, `<html lang="`+lang+`">`) {
				t.Errorf("%s: html lang is not %s", name, lang)
			}
			for _, m := range rawKey.FindAllString(body, -1) {
				if !strings.Contains(m, "login.success") && !strings.Contains(m, "missing") {
					t.Errorf("%s (%s): looks like an untranslated key: %s", name, lang, m)
				}
			}
		}
	}
	if body := renderPage(t, s, "setup_totp", "en", testPages()["setup_totp"]); !strings.Contains(body, `src="data:image/png;base64,AAAA"`) {
		t.Error("QR data URL was not kept intact")
	}
	if body := renderPage(t, s, "settings", "es", testPages()["settings"]); !strings.Contains(body, "11-11-2026 09:30") || !strings.Contains(body, "Registro de auditoría") {
		t.Error("settings: want day-month-year dates and Spanish text")
	}
	if body := renderPage(t, s, "login", "en", testPages()["login"]); !strings.Contains(body, "Welcome back") || !strings.Contains(body, `aria-invalid="true"`) {
		t.Error("login: want English text and the field marked invalid")
	}
	if body := renderPage(t, s, "login_2fa", "en", testPages()["login_2fa"]); strings.Count(body, `name="d"`) != 6 || !strings.Contains(body, "?recovery=1") {
		t.Error("login_2fa: want six digit boxes and a link to the recovery-code form")
	}
	if body := renderPage(t, s, "login_2fa", "en", data{"Title": "twofa.title", "Recovery": true}); strings.Contains(body, `name="d"`) || !strings.Contains(body, `name="code"`) {
		t.Error("login_2fa recovery: want one recovery-code field")
	}
}

func TestAmountHTML(t *testing.T) {
	cases := []struct {
		got  template.HTML
		want string
	}{
		{amountHTML("CLP", 18950, 0, false), `<span class="amt"><span class="amt-sym">$</span>18.950</span>`},
		{amountHTML("CLP", -18950, 0, false), `<span class="amt"><span class="amt-sym">−$</span>18.950</span>`},
		{amountHTML("USD", -2499, 2, false), `<span class="amt"><span class="amt-sym">−US$</span>24<span class="amt-dec">,99</span></span>`},
		{amountHTML("CLP", 1850000, 0, true), `<span class="amt amt-income"><span class="amt-sym">+$</span>1.850.000</span>`},
		{amountHTML("<b>", 5, 0, false), `<span class="amt"><span class="amt-sym">&lt;b&gt; </span>5</span>`},
	}
	for _, c := range cases {
		if string(c.got) != c.want {
			t.Errorf("got  %s\nwant %s", c.got, c.want)
		}
	}
}

func TestLanguage(t *testing.T) {
	h, s, err := New(Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// First visit follows the browser.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "en-GB,en;q=0.9")
	if got := s.loc(r).Lang; got != "en" {
		t.Errorf("browser language: got %s, want en", got)
	}
	// Choosing a language saves it and returns to the same page.
	req := httptest.NewRequest(http.MethodPost, "/lang", strings.NewReader("lang=es&next=/settings"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings" {
		t.Errorf("POST /lang: %d → %q", w.Code, w.Header().Get("Location"))
	}
	if c := w.Result().Cookies(); len(c) != 1 || c[0].Name != langCookie || c[0].Value != "es" {
		t.Errorf("language cookie not set: %v", c)
	}
	r.AddCookie(&http.Cookie{Name: langCookie, Value: "es"})
	if got := s.loc(r).Lang; got != "es" {
		t.Errorf("saved choice: got %s, want es", got)
	}
	// Redirects never leave the site.
	for _, bad := range []string{"//evil.example", "https://evil.example", "/\\evil", ""} {
		if got := localPath(bad); got != "/" {
			t.Errorf("localPath(%q) = %q, want /", bad, got)
		}
	}
}

func TestCrossSitePostRejected(t *testing.T) {
	h, _, err := New(Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("password=x"))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("cross-site POST: status %d, want 403", w.Code)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("missing CSP header, got %q", csp)
	}
}
