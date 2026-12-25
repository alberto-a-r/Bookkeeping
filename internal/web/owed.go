package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"finance/internal/i18n"
	"finance/internal/ledger"
	"finance/internal/money"
	"finance/internal/reimb"
	"finance/internal/store"
)

func (s *Server) reimbService(ctx context.Context) (*reimb.Service, error) {
	svc, err := s.ledgerService(ctx)
	if err != nil {
		return nil, err
	}
	return reimb.New(s.store, svc), nil
}

// shortDate is "8 nov", with the year when it is not this year.
func shortDate(l i18n.Localizer, d, today time.Time) string {
	out := strconv.Itoa(d.Day()) + " " + l.T("date.mon."+strconv.Itoa(int(d.Month())))
	if d.Year() != today.Year() {
		out += " " + strconv.Itoa(d.Year())
	}
	return out
}

// reimbError turns a reimbursement mistake into a message for the user.
func reimbError(l i18n.Localizer, err error) (string, bool) {
	var re *reimb.Error
	if errors.As(err, &re) {
		return l.T("err.reimb." + re.Code), true
	}
	var ve *ledger.ValidationError
	if errors.As(err, &ve) {
		return l.T("err.tx.invalid"), true
	}
	return "", false
}

var owedToasts = map[string]string{"paid": "toast.owed.paid", "linked": "toast.owed.linked", "forgiven": "toast.owed.forgiven"}

type owedPersonRow struct {
	ID      int64
	Name    string
	Initial string
	Color   int
	Meta    string
	Old     bool
	Amount  template.HTML
}

type paymentRow struct {
	What, Meta string
	Amount     template.HTML
	Forgiven   bool
}

func (s *Server) paymentRows(l i18n.Localizer, base ledger.Commodity, pays []store.Payment, withName bool) []paymentRow {
	today := s.today()
	var out []paymentRow
	for _, p := range pays {
		row := paymentRow{Forgiven: p.Kind == "forgiven"}
		amount := plainAmount(base.Code, p.Amount, base.Decimals)
		expense := p.Title + " " + shortDate(l, p.ExpenseDate, today)
		switch {
		case withName && row.Forgiven:
			row.What = l.T("owed.pay.forgiven", p.Name)
			row.Meta = shortDate(l, p.Date, today) + " · " + l.T("owed.pay.backto", amount) + " · " + expense
		case withName:
			row.What = l.T("owed.pay.paid", p.Name, amount)
			row.Meta = shortDate(l, p.Date, today)
			if p.AccountName != "" {
				row.Meta += " · " + l.T("owed.pay.into", p.AccountName)
			}
			row.Meta += " · " + expense
		case row.Forgiven:
			row.What = l.T("owed.hist.forgiven", amount, p.Title)
			row.Meta = shortDate(l, p.Date, today)
		default:
			row.What = amount + " · " + p.Title
			row.Meta = shortDate(l, p.Date, today)
		}
		if row.Forgiven {
			row.Amount = template.HTML(template.HTMLEscapeString(amount))
		} else {
			row.Amount = amountHTML(base.Code, p.Amount, base.Decimals, true)
		}
		out = append(out, row)
	}
	return out
}

// owed is the "Owed to me" list: who owes what, and recent repayments.
func (s *Server) owed(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.loc(r)
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	people, err := s.store.OwedByPerson(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	today := s.today()
	var rows []owedPersonRow
	var total int64
	for _, p := range people {
		total += p.Open
		meta := l.T("owed.items.one", shortDate(l, p.Oldest, today))
		if p.Items > 1 {
			meta = l.T("owed.items.many", p.Items, shortDate(l, p.Oldest, today))
		}
		rows = append(rows, owedPersonRow{ID: p.ContactID, Name: p.Name, Initial: initialOf(p.Name), Color: colorOf(p.Name),
			Meta: meta, Old: today.Sub(p.Oldest) > 30*24*time.Hour, Amount: amountHTML(base.Code, p.Open, base.Decimals, false)})
	}
	recent, err := s.store.Payments(ctx, store.PaymentFilter{Limit: 5})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	summary := l.T("owed.summary.none")
	if len(people) == 1 {
		summary = l.T("owed.summary.one", shortDate(l, people[0].Oldest, today))
	} else if len(people) > 1 {
		summary = l.T("owed.summary.many", len(people), shortDate(l, people[0].Oldest, today))
	}
	d := data{"Title": "owed.title", "Authed": true, "Total": amountHTML(base.Code, total, base.Decimals, false),
		"Summary": summary, "People": rows, "Recent": s.paymentRows(l, base, recent, true)}
	if key, ok := owedToasts[r.URL.Query().Get("toast")]; ok {
		d["Toast"] = l.T(key)
	}
	s.render(w, r, http.StatusOK, "owed", d)
}

func initialOf(name string) string {
	for _, r := range strings.ToUpper(name) {
		return string(r)
	}
	return "?"
}

type openItemRow struct {
	ShareID, ExpenseTxID int64
	Title, Meta          string
	Left                 template.HTML
	LeftPlain            string
	Paid, Expected       int64
	Date                 time.Time
}

func (s *Server) contactFromPath(w http.ResponseWriter, r *http.Request) (store.Contact, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	c, err := s.store.ContactByID(r.Context(), id)
	if errors.Is(err, ledger.ErrNotFound) {
		http.NotFound(w, r)
		return c, false
	}
	if err != nil {
		s.fail(w, r, err)
		return c, false
	}
	return c, true
}

func (s *Server) openItems(ctx context.Context, l i18n.Localizer, base ledger.Commodity, contactID int64) ([]openItemRow, int64, error) {
	open, err := s.store.Shares(ctx, store.ShareFilter{ContactID: contactID, OpenOnly: true})
	if err != nil {
		return nil, 0, err
	}
	today := s.today()
	var rows []openItemRow
	var total int64
	for _, sh := range open {
		total += sh.Remaining()
		meta := shortDate(l, sh.Date, today) + " · " + l.T("owed.item.share", plainAmount(base.Code, sh.Expected, base.Decimals))
		if paid := sh.Received + sh.Forgiven; paid > 0 {
			meta = shortDate(l, sh.Date, today) + " · " + l.T("owed.item.partial", plainAmount(base.Code, paid, base.Decimals), plainAmount(base.Code, sh.Expected, base.Decimals))
		}
		rows = append(rows, openItemRow{ShareID: sh.ID, ExpenseTxID: sh.ExpenseTxID, Title: sh.Title, Meta: meta,
			Left: amountHTML(base.Code, sh.Remaining(), base.Decimals, false), LeftPlain: plainAmount(base.Code, sh.Remaining(), base.Decimals),
			Paid: sh.Received + sh.Forgiven, Expected: sh.Expected, Date: sh.Date})
	}
	return rows, total, nil
}

// owedPerson is one person's open items and what they have paid.
func (s *Server) owedPerson(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.loc(r)
	c, ok := s.contactFromPath(w, r)
	if !ok {
		return
	}
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items, total, err := s.openItems(ctx, l, base, c.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	pays, err := s.store.Payments(ctx, store.PaymentFilter{ContactID: c.ID, Limit: 20})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	d := data{"Title": "owed.person", "Authed": true, "Contact": c, "Initial": initialOf(c.Name), "Color": colorOf(c.Name),
		"Total": amountHTML(base.Code, total, base.Decimals, false), "Open": total > 0, "Items": items,
		"History": s.paymentRows(l, base, pays, false), "Error": r.URL.Query().Get("err")}
	if msg := r.URL.Query().Get("err"); msg != "" {
		d["Error"] = l.T("err.reimb." + msg)
	}
	if key, ok := owedToasts[r.URL.Query().Get("toast")]; ok {
		d["Toast"] = l.T(key)
	}
	s.render(w, r, http.StatusOK, "owed_person", d)
}

type incomingRow struct {
	ID      int64
	Title   string
	Meta    string
	Amount  template.HTML
	Match   bool
	Checked bool
}

// payForm holds what was typed on the payment sheet.
type payForm struct {
	Mode, Amount, Date string
	AccountID, TxID    int64
}

func (s *Server) payFormData(ctx context.Context, l i18n.Localizer, c store.Contact, f payForm, errMsg string) (data, error) {
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		return nil, err
	}
	items, total, err := s.openItems(ctx, l, base, c.ID)
	if err != nil {
		return nil, err
	}
	accounts, err := s.store.PickAccounts(ctx)
	if err != nil {
		return nil, err
	}
	var real []store.PickAccount
	for _, a := range accounts {
		if (a.Type == ledger.Asset || a.Type == ledger.Liability) && a.Kind != "receivable" {
			real = append(real, a)
		}
	}
	if f.Mode != "link" {
		f.Mode = "new"
	}
	if f.Amount == "" && total > 0 {
		f.Amount = money.Format(total, base.Decimals)
	}
	if f.Date == "" {
		f.Date = s.today().Format(time.DateOnly)
	}
	if f.AccountID == 0 && len(real) > 0 {
		f.AccountID = real[0].ID
	}
	// What a payment of the open total settles, oldest first.
	type allocRow struct {
		Title, Meta, Amount string
		Left                int64
	}
	var alloc []allocRow
	today := s.today()
	for _, it := range items {
		alloc = append(alloc, allocRow{Title: it.Title, Meta: l.T("owed.alloc.settles", shortDate(l, it.Date, today)), Amount: it.LeftPlain, Left: it.Expected - it.Paid})
	}
	d := data{"Title": "owed.pay.title", "Authed": true, "Decimals": base.Decimals, "Contact": c, "F": f, "Accounts": real, "Alloc": alloc,
		"TotalPlain": plainAmount(base.Code, total, base.Decimals), "Open": total > 0, "Error": errMsg}
	if f.Mode == "link" {
		ids, err := s.store.UnlinkedIncome(ctx, today.AddDate(0, 0, -120), 20)
		if err != nil {
			return nil, err
		}
		remaining := map[int64]bool{total: true}
		for _, it := range items {
			remaining[it.Expected-it.Paid] = true
		}
		var rows []incomingRow
		for _, id := range ids {
			v, err := s.store.TransactionView(ctx, id)
			if err != nil {
				return nil, err
			}
			row := describe(*v, base, l)
			var in int64
			var acct string
			for _, leg := range v.Legs {
				if leg.AccountType == ledger.Income {
					in = -leg.BaseAmount
				} else if leg.BaseAmount > 0 {
					acct = leg.AccountName
				}
			}
			rows = append(rows, incomingRow{ID: id, Title: row.Title, Meta: shortDate(l, v.Date, today) + " · " + acct,
				Amount: amountHTML(base.Code, in, base.Decimals, true), Match: remaining[in] && in <= total, Checked: id == f.TxID})
		}
		if f.TxID == 0 {
			for i := range rows {
				if rows[i].Match {
					rows[i].Checked = true
					break
				}
			}
		}
		d["Incoming"] = rows
	}
	return d, nil
}

func (s *Server) owedPayForm(w http.ResponseWriter, r *http.Request) {
	c, ok := s.contactFromPath(w, r)
	if !ok {
		return
	}
	d, err := s.payFormData(r.Context(), s.loc(r), c, payForm{Mode: r.URL.Query().Get("mode")}, "")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "owed_pay", d)
}

func (s *Server) owedPay(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.loc(r)
	c, ok := s.contactFromPath(w, r)
	if !ok {
		return
	}
	f := payForm{Mode: r.PostFormValue("mode"), Amount: strings.TrimSpace(r.PostFormValue("amount")), Date: r.PostFormValue("date"),
		AccountID: formInt(r, "account"), TxID: formInt(r, "tx")}
	reject := func(msg string) {
		d, err := s.payFormData(ctx, l, c, f, msg)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.render(w, r, http.StatusUnprocessableEntity, "owed_pay", d)
	}
	rs, err := s.reimbService(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if f.Mode == "link" {
		if f.TxID == 0 {
			reject(l.T("err.reimb.pick"))
			return
		}
		if err := rs.LinkIncome(ctx, f.TxID, c.ID, nil); err != nil {
			if msg, ok := reimbError(l, err); ok {
				reject(msg)
				return
			}
			s.fail(w, r, err)
			return
		}
		http.Redirect(w, r, "/owed/"+strconv.FormatInt(c.ID, 10)+"?toast=linked", http.StatusSeeOther)
		return
	}
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	amount, err := money.Parse(f.Amount, base.Decimals)
	if err != nil || amount <= 0 {
		reject(l.T("err.tx.amount"))
		return
	}
	date, err := time.Parse(time.DateOnly, f.Date)
	if err != nil {
		reject(l.T("err.tx.date"))
		return
	}
	_, err = rs.RecordRepayment(ctx, reimb.Repayment{ContactID: c.ID, AccountID: f.AccountID, Amount: amount, Date: date})
	if err != nil {
		if msg, ok := reimbError(l, err); ok {
			reject(msg)
			return
		}
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/owed/"+strconv.FormatInt(c.ID, 10)+"?toast=paid", http.StatusSeeOther)
}

func (s *Server) owedForgive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, _ := strconv.ParseInt(r.PathValue("share"), 10, 64)
	shares, err := s.store.Shares(ctx, store.ShareFilter{ShareIDs: []int64{id}})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(shares) == 0 {
		http.NotFound(w, r)
		return
	}
	back := "/owed/" + strconv.FormatInt(shares[0].ContactID, 10)
	rs, err := s.reimbService(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := rs.Forgive(ctx, id, s.today()); err != nil {
		var re *reimb.Error
		if errors.As(err, &re) {
			http.Redirect(w, r, back+"?err="+re.Code, http.StatusSeeOther)
			return
		}
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, back+"?toast=forgiven", http.StatusSeeOther)
}
