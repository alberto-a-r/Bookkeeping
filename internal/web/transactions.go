package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the container image has no timezone database

	"finance/internal/events"
	"finance/internal/i18n"
	"finance/internal/ledger"
	"finance/internal/money"
	"finance/internal/store"
)

var santiago = func() *time.Location {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		panic(err)
	}
	return loc
}()

// today is the current calendar date in Chile, as the ledger stores dates.
func (s *Server) today() time.Time {
	n := s.now().In(santiago)
	return ledger.Date(n.Year(), n.Month(), n.Day())
}

// ledgerService builds the core service on first use (it needs the base
// currency from the database).
func (s *Server) ledgerService(ctx context.Context) (*ledger.Service, error) {
	s.svcMu.Lock()
	defer s.svcMu.Unlock()
	if s.svc != nil {
		return s.svc, nil
	}
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		return nil, err
	}
	s.svc = ledger.NewService(s.store, s.store, base, events.NewBus())
	return s.svc, nil
}

// --- list ------------------------------------------------------------------------

type txRow struct {
	ID        int64
	Initial   string // avatar letter
	Color     int    // avatar color, 0–7, stable per category
	Meta      string // second line: category · account
	Signed    int64  // base-currency effect on spending: income +, expense −, transfers 0
	Kind      string // expense, income, transfer, other
	Icon      string
	Title     string
	Category  string
	Account   string
	Amount    template.HTML
	SubAmount string
	Estimated bool
	Pending   bool
}

type txGroup struct {
	Label string
	Total template.HTML // net of the day's income and expenses; empty when only transfers
	Rows  []txRow
}

// colorOf picks one of 8 avatar colors from a name, the same every time.
func colorOf(name string) int {
	h := 0
	for _, r := range name {
		h = h*31 + int(r)
	}
	if h < 0 {
		h = -h
	}
	return h % 8
}

// describe turns a transaction's legs into one list row.
func describe(v store.TxView, base ledger.Commodity, l i18n.Localizer) txRow {
	row := txRow{ID: v.ID, Pending: v.Status == ledger.StatusPending}
	var real, cats []store.Leg
	for _, leg := range v.Legs {
		if leg.AccountType.IsCategory() {
			cats = append(cats, leg)
		} else {
			real = append(real, leg)
		}
		row.Estimated = row.Estimated || leg.IsEstimated
	}
	sub := func(leg store.Leg) string {
		switch {
		case leg.Original != nil:
			return plainAmount(leg.OriginalCode, *leg.Original, leg.OriginalDecim)
		case leg.Code != base.Code:
			return plainAmount(base.Code, leg.BaseAmount, base.Decimals)
		}
		return ""
	}
	switch {
	case len(real) == 1 && len(cats) >= 1:
		r := real[0]
		row.Kind, row.Icon = "expense", "arrow-up"
		if r.Amount > 0 {
			row.Kind, row.Icon = "income", "arrow-down"
		}
		row.Category = cats[0].AccountName
		if len(cats) > 1 {
			row.Category += fmt.Sprintf(" +%d", len(cats)-1)
		}
		row.Account = r.AccountName
		row.Amount = amountHTML(r.Code, r.Amount, r.Decimals, true)
		row.SubAmount = sub(r)
		row.Signed = r.BaseAmount
	case len(real) == 2:
		from, to := real[0], real[1]
		if from.Amount > 0 {
			from, to = to, from
		}
		row.Kind, row.Icon = "transfer", "swap"
		row.Category = l.T("tx.kind.transfer")
		row.Account = from.AccountName + " → " + to.AccountName
		row.Amount = amountHTML(to.Code, to.Amount, to.Decimals, false)
		if from.Code != to.Code {
			row.SubAmount = plainAmount(from.Code, -from.Amount, from.Decimals)
		}
	default:
		row.Kind, row.Icon = "other", "wallet"
		var total int64
		var names []string
		for _, leg := range v.Legs {
			if leg.BaseAmount > 0 {
				total += leg.BaseAmount
			}
			names = append(names, leg.AccountName)
		}
		row.Account = strings.Join(names, ", ")
		row.Amount = amountHTML(base.Code, total, base.Decimals, false)
	}
	row.Meta = row.Category
	if row.Kind == "transfer" {
		row.Meta = row.Account
	} else if row.Account != "" {
		if row.Meta != "" {
			row.Meta += " · "
		}
		row.Meta += row.Account
	}
	row.Color = colorOf(row.Category)
	switch {
	case v.Payee != "":
		row.Title = v.Payee
	case v.Description != "":
		row.Title = v.Description
	case row.Category != "":
		row.Title = row.Category
	default:
		row.Title = row.Account
	}
	for _, r := range row.Title {
		row.Initial = strings.ToUpper(string(r))
		break
	}
	return row
}

func dayLabel(d, today time.Time, l i18n.Localizer) string {
	switch {
	case d.Equal(today):
		return l.T("date.today")
	case d.Equal(today.AddDate(0, 0, -1)):
		return l.T("date.yesterday")
	}
	label := fmt.Sprintf("%s %d %s", l.T("date.wd."+strconv.Itoa(int(d.Weekday()))), d.Day(), l.T("date.mon."+strconv.Itoa(int(d.Month()))))
	if d.Year() != today.Year() {
		label += " " + strconv.Itoa(d.Year())
	}
	return label
}

func groupRows(views []store.TxView, base ledger.Commodity, today time.Time, l i18n.Localizer) []txGroup {
	var groups []txGroup
	var last time.Time
	for _, v := range views {
		if len(groups) == 0 || !v.Date.Equal(last) {
			groups = append(groups, txGroup{Label: dayLabel(v.Date, today, l)})
			last = v.Date
		}
		g := &groups[len(groups)-1]
		g.Rows = append(g.Rows, describe(v, base, l))
	}
	for i := range groups {
		var total int64
		any := false
		for _, r := range groups[i].Rows {
			if r.Kind == "expense" || r.Kind == "income" {
				total += r.Signed
				any = true
			}
		}
		if any {
			groups[i].Total = amountHTML(base.Code, total, base.Decimals, true)
		}
	}
	return groups
}

// toasts maps the ?toast= value to its translation key; anything else is ignored.
var toasts = map[string]string{
	"saved.expense": "toast.saved.expense", "saved.income": "toast.saved.income", "saved.transfer": "toast.saved.transfer",
	"deleted": "toast.deleted", "restored": "toast.restored",
}

func (s *Server) transactions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.loc(r)
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	today := s.today()
	month := ledger.Date(today.Year(), today.Month(), 1)
	if m, err := time.Parse("2006-01", r.URL.Query().Get("month")); err == nil {
		month = m
	}
	end := month.AddDate(0, 1, -1)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	accountID, _ := strconv.ParseInt(r.URL.Query().Get("account"), 10, 64)

	filter := store.TxFilter{From: month, To: end, AccountID: accountID, Query: q}
	if q != "" {
		filter.From, filter.To = time.Time{}, time.Time{} // a search looks at every month
	}
	views, err := s.store.ListTransactions(ctx, filter)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	spent, earned, err := s.store.MonthTotals(ctx, month, end)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	accounts, err := s.store.PickAccounts(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var realAccounts []store.PickAccount
	for _, a := range accounts {
		if !a.Type.IsCategory() && a.Type != ledger.Equity {
			realAccounts = append(realAccounts, a)
		}
	}
	d := data{
		"Title": "tx.title", "Authed": true,
		"Groups":    groupRows(views, base, today, l),
		"MonthName": l.T("date.month."+strconv.Itoa(int(month.Month()))) + " " + strconv.Itoa(month.Year()),
		"Month":     month.Format("2006-01"),
		"Prev":      month.AddDate(0, -1, 0).Format("2006-01"),
		"Next":      month.AddDate(0, 1, 0).Format("2006-01"),
		"Query":     q, "AccountID": accountID, "Accounts": realAccounts, "Searching": q != "",
		"Spent":  amountHTML(base.Code, spent, base.Decimals, false),
		"Earned": amountHTML(base.Code, earned, base.Decimals, true),
		"Net":    amountHTML(base.Code, earned-spent, base.Decimals, false),
	}
	if key, ok := toasts[r.URL.Query().Get("toast")]; ok {
		d["Toast"] = l.T(key)
		d["Undo"] = r.URL.Query().Get("undo")
	}
	s.render(w, r, http.StatusOK, "transactions", d)
}

// --- add form ----------------------------------------------------------------------

type formTemplate struct {
	store.Template
	Kind string
}

// txForm holds what was typed, so a rejected form comes back filled in.
type txForm struct {
	Kind, Amount, Date, Payee, Description, Notes, Rate, ToAmount, TemplateName string
	CurrencyID, AccountID, ExpenseCatID, IncomeCatID, ToAccountID, TemplateID   int64
	SaveTemplate                                                                bool
}

func (s *Server) txFormData(ctx context.Context, f txForm, errs map[string]string) (data, error) {
	accounts, err := s.store.PickAccounts(ctx)
	if err != nil {
		return nil, err
	}
	var real, expense, income []store.PickAccount
	byID := map[int64]store.PickAccount{}
	for _, a := range accounts {
		byID[a.ID] = a
		switch a.Type {
		case ledger.Expense:
			expense = append(expense, a)
		case ledger.Income:
			income = append(income, a)
		case ledger.Asset, ledger.Liability:
			real = append(real, a)
		}
	}
	currencies, err := s.store.Currencies(ctx)
	if err != nil {
		return nil, err
	}
	payees, err := s.store.PayeeNames(ctx)
	if err != nil {
		return nil, err
	}
	stored, err := s.store.Templates(ctx)
	if err != nil {
		return nil, err
	}
	var templates []formTemplate
	for _, t := range stored {
		other, ok := byID[t.OtherID]
		if _, ok2 := byID[t.AccountID]; !ok || !ok2 {
			continue // an account was archived
		}
		kind := "transfer"
		switch other.Type {
		case ledger.Expense:
			kind = "expense"
		case ledger.Income:
			kind = "income"
		}
		templates = append(templates, formTemplate{Template: t, Kind: kind})
	}
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		return nil, err
	}
	// Latest rates to the base currency, for the "≈" preview only.
	rates := map[string]string{}
	decimals := map[string]int{}
	for _, c := range currencies {
		decimals[c.Code] = c.Decimals
		if c.ID == base.ID {
			rates[c.Code] = "1"
			continue
		}
		if v, ok, err := s.store.LatestPrice(ctx, c.ID, base.ID, s.today()); err == nil && ok {
			rates[c.Code] = v.FloatString(6)
		}
	}
	preview, _ := json.Marshal(map[string]any{"base": base.Code, "rates": rates, "decimals": decimals})

	if f.Kind == "" {
		f.Kind = "expense"
	}
	if f.Date == "" {
		f.Date = s.today().Format(time.DateOnly)
	}
	if f.AccountID == 0 && len(real) > 0 {
		f.AccountID = real[0].ID
	}
	if f.CurrencyID == 0 {
		f.CurrencyID = byID[f.AccountID].CommodityID
	}
	return data{
		"Title": "tx.new." + f.Kind, "Authed": true, "F": f, "Errs": errs,
		"Accounts": real, "ExpenseCats": expense, "IncomeCats": income, "Currencies": currencies,
		"Payees": payees, "Templates": templates, "Preview": string(preview),
		"OpenDetails": errs["rate"] != "" || f.Description != "" || f.Notes != "" || f.SaveTemplate,
	}, nil
}

func (s *Server) txNew(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := txForm{Kind: q.Get("kind"), Amount: q.Get("amount"), ToAmount: q.Get("to_amount")}
	if f.Kind != "income" && f.Kind != "transfer" {
		f.Kind = "expense"
	}
	f.AccountID, _ = strconv.ParseInt(q.Get("account"), 10, 64)
	f.ToAccountID, _ = strconv.ParseInt(q.Get("to_account"), 10, 64)
	d, err := s.txFormData(r.Context(), f, nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "tx_form", d)
}

var rateRE = regexp.MustCompile(`^\d+([.,]\d+)?$`)

func formInt(r *http.Request, name string) int64 {
	n, _ := strconv.ParseInt(r.PostFormValue(name), 10, 64)
	return n
}

func (s *Server) txCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.loc(r)
	f := txForm{
		Kind: r.PostFormValue("kind"), Amount: strings.TrimSpace(r.PostFormValue("amount")), Date: r.PostFormValue("date"),
		Payee: strings.TrimSpace(r.PostFormValue("payee")), Description: strings.TrimSpace(r.PostFormValue("description")),
		Notes: strings.TrimSpace(r.PostFormValue("notes")), Rate: strings.TrimSpace(r.PostFormValue("rate")),
		ToAmount: strings.TrimSpace(r.PostFormValue("to_amount")), TemplateName: strings.TrimSpace(r.PostFormValue("template_name")),
		CurrencyID: formInt(r, "currency"), AccountID: formInt(r, "account"), ExpenseCatID: formInt(r, "cat_expense"),
		IncomeCatID: formInt(r, "cat_income"), ToAccountID: formInt(r, "to_account"), TemplateID: formInt(r, "template_id"),
		SaveTemplate: r.PostFormValue("save_template") == "on",
	}
	if f.Kind != "income" && f.Kind != "transfer" {
		f.Kind = "expense"
	}
	errs := map[string]string{}
	reject := func() {
		d, err := s.txFormData(ctx, f, errs)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.render(w, r, http.StatusUnprocessableEntity, "tx_form", d)
	}

	svc, err := s.ledgerService(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	base := svc.Base()
	accts, err := s.store.Accounts(ctx, []int64{f.AccountID, f.ToAccountID})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	account, ok := accts[f.AccountID]
	if !ok {
		errs["account"] = l.T("err.tx.account")
		reject()
		return
	}
	currency, err := s.store.Commodity(ctx, f.CurrencyID)
	if err != nil || f.Kind == "transfer" {
		// A transfer is always typed in the sending account's currency.
		if currency, err = s.store.Commodity(ctx, account.CommodityID); err != nil {
			s.fail(w, r, err)
			return
		}
		f.CurrencyID = currency.ID
	}
	amount, err := money.Parse(f.Amount, currency.Decimals)
	if err != nil || amount <= 0 {
		errs["amount"] = l.T("err.tx.amount")
	}
	date, err := time.Parse(time.DateOnly, f.Date)
	if err != nil {
		errs["date"] = l.T("err.tx.date")
	}
	other := map[string]int64{"expense": f.ExpenseCatID, "income": f.IncomeCatID, "transfer": f.ToAccountID}[f.Kind]
	if other == 0 {
		errs["other"] = l.T("err.tx.other." + f.Kind)
	}
	if f.Kind == "transfer" && other == f.AccountID {
		errs["other"] = l.T("err.tx.same")
	}
	var toAmount int64
	if f.Kind == "transfer" && f.ToAmount != "" {
		if to, ok := accts[f.ToAccountID]; ok {
			toC, err := s.store.Commodity(ctx, to.CommodityID)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if toAmount, err = money.Parse(f.ToAmount, toC.Decimals); err != nil || toAmount <= 0 {
				errs["to_amount"] = l.T("err.tx.amount")
			}
		}
	}
	if f.Rate != "" && !rateRE.MatchString(f.Rate) {
		errs["rate"] = l.T("err.tx.rate")
	}
	if f.SaveTemplate && f.TemplateName == "" {
		f.TemplateName = f.Payee
		if f.TemplateName == "" {
			errs["template_name"] = l.T("err.tx.template")
		}
	}
	if len(errs) > 0 {
		reject()
		return
	}

	if f.Rate != "" && currency.ID != base.ID {
		if err := s.store.SetPrice(ctx, currency.ID, base.ID, date, strings.ReplaceAll(f.Rate, ",", "."), "manual"); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	payeeID, err := s.store.PayeeID(ctx, f.Payee)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	switch f.Kind {
	case "transfer":
		fx, ferr := s.store.SettingInt(ctx, "fx_costs_account_id")
		if ferr != nil {
			s.fail(w, r, ferr)
			return
		}
		_, err = svc.Transfer(ctx, ledger.TransferRequest{
			Date: date, FromAccountID: f.AccountID, ToAccountID: other, Amount: amount, ToAmount: toAmount,
			FXAccountID: fx, PayeeID: payeeID, Description: f.Description, Notes: f.Notes,
		})
	default:
		req := ledger.PurchaseRequest{
			Date: date, PayingAccountID: f.AccountID, CategoryAccountID: other, Amount: amount, CurrencyID: currency.ID,
			PayeeID: payeeID, Description: f.Description, Notes: f.Notes,
		}
		if f.Kind == "income" {
			_, err = svc.Income(ctx, req)
		} else {
			_, err = svc.Purchase(ctx, req)
		}
	}
	var ve *ledger.ValidationError
	switch {
	case errors.Is(err, ledger.ErrMissingRate):
		errs["rate"] = l.T("err.tx.rate.missing", currency.Code, date.Format("02-01-2006"), base.Code)
		reject()
		return
	case errors.As(err, &ve):
		errs["form"] = l.T("err.tx.invalid")
		reject()
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}

	if f.SaveTemplate {
		if _, err := s.store.SaveTemplate(ctx, f.TemplateName, payeeID, f.AccountID, other); err != nil {
			s.fail(w, r, err)
			return
		}
	} else if f.TemplateID != 0 {
		if err := s.store.TouchTemplate(ctx, f.TemplateID); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	http.Redirect(w, r, "/transactions?month="+date.Format("2006-01")+"&toast=saved."+f.Kind, http.StatusSeeOther)
}

// --- detail, delete, undo -----------------------------------------------------------

type txLegRow struct {
	Account string
	Amount  template.HTML
	Base    string
}

func (s *Server) txDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.loc(r)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	v, err := s.store.TransactionView(ctx, id)
	if errors.Is(err, ledger.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var legs []txLegRow
	for _, leg := range v.Legs {
		row := txLegRow{Account: leg.AccountName, Amount: amountHTML(leg.Code, leg.Amount, leg.Decimals, false)}
		if leg.Code != base.Code {
			row.Base = plainAmount(base.Code, leg.BaseAmount, base.Decimals)
		}
		legs = append(legs, row)
	}
	s.render(w, r, http.StatusOK, "tx_detail", data{
		"Title": "tx.detail", "Authed": true, "Row": describe(*v, base, l), "Legs": legs,
		"Date": v.Date.Format("02-01-2006"), "Description": v.Description, "Notes": v.Notes,
		"Status": l.T("tx.status." + string(v.Status)), "ID": v.ID, "Month": v.Date.Format("2006-01"),
	})
}

// undoStore keeps just-deleted transactions for a short while so a delete
// can be undone. One user and one instance: memory is enough.
type undoStore struct {
	mu    sync.Mutex
	items map[string]undoItem
}

type undoItem struct {
	tx      *ledger.Transaction
	expires time.Time
}

func (u *undoStore) put(tx *ledger.Transaction, now time.Time) string {
	b := make([]byte, 12)
	rand.Read(b)
	token := hex.EncodeToString(b)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.items == nil {
		u.items = map[string]undoItem{}
	}
	for k, it := range u.items {
		if now.After(it.expires) {
			delete(u.items, k)
		}
	}
	u.items[token] = undoItem{tx: tx, expires: now.Add(2 * time.Minute)}
	return token
}

func (u *undoStore) take(token string, now time.Time) *ledger.Transaction {
	u.mu.Lock()
	defer u.mu.Unlock()
	it, ok := u.items[token]
	delete(u.items, token)
	if !ok || now.After(it.expires) {
		return nil
	}
	return it.tx
}

func (s *Server) txDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	tx, err := s.store.Transaction(ctx, id)
	if errors.Is(err, ledger.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	svc, err := s.ledgerService(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := svc.Delete(ctx, id); err != nil {
		s.fail(w, r, err)
		return
	}
	token := s.undo.put(tx, s.now())
	http.Redirect(w, r, "/transactions?month="+tx.Date.Format("2006-01")+"&toast=deleted&undo="+url.QueryEscape(token), http.StatusSeeOther)
}

func (s *Server) txUndo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx := s.undo.take(r.PostFormValue("token"), s.now())
	if tx == nil {
		http.Redirect(w, r, "/transactions", http.StatusSeeOther)
		return
	}
	svc, err := s.ledgerService(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tx.ID = 0
	for i := range tx.Postings {
		tx.Postings[i].ID = 0
	}
	if _, err := svc.Create(ctx, tx); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/transactions?month="+tx.Date.Format("2006-01")+"&toast=restored", http.StatusSeeOther)
}

// exportCSV downloads every transaction and posting.
func (s *Server) exportCSV(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="transactions-`+s.today().Format(time.DateOnly)+`.csv"`)
	if err := s.store.ExportCSV(r.Context(), w); err != nil {
		s.fail(w, r, err)
	}
}
