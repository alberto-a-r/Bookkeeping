package web

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"finance/internal/ledger"
	"finance/internal/money"
	"finance/internal/store"
)

type accountListRow struct {
	ID     int64
	Name   string
	Meta   string
	Amount template.HTML
	Sub    string
	Href   string
}

type accountGroup struct {
	Title string // translation key
	Total template.HTML
	Rows  []accountListRow
}

// groupOf says which Accounts section a real account belongs to.
func groupOf(a store.AccountRow) string {
	switch {
	case a.Type == ledger.Liability && a.Kind == "credit_card":
		return "cards"
	case a.Type == ledger.Liability:
		return "debts"
	case a.Kind == "fund" || a.Kind == "deposit":
		return "investments"
	case a.Kind == "receivable":
		return "owed"
	}
	return "cash"
}

var periods = []string{"1m", "3m", "ytd", "1y", "all"}

func periodStart(p string, today time.Time, first time.Time) time.Time {
	switch p {
	case "1m":
		return today.AddDate(0, -1, 0)
	case "ytd":
		return ledger.Date(today.Year(), 1, 1)
	case "1y":
		return today.AddDate(-1, 0, 0)
	case "all":
		if !first.IsZero() {
			return first
		}
	}
	return today.AddDate(0, -3, 0)
}

func (s *Server) accounts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.loc(r)
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tree, err := s.store.AccountTree(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	activity, err := s.store.AccountActivity(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	byID := map[int64]store.AccountRow{}
	children := map[int64][]store.AccountRow{}
	for _, a := range tree {
		byID[a.ID] = a
		if a.ParentID != nil {
			children[*a.ParentID] = append(children[*a.ParentID], a)
		}
	}
	order := []string{"cash", "cards", "investments", "owed", "debts"}
	groups := map[string]*accountGroup{}
	totals := map[string]int64{}
	for _, k := range order {
		groups[k] = &accountGroup{Title: "acc.group." + k}
	}
	for _, a := range tree {
		if a.Type != ledger.Asset && a.Type != ledger.Liability || a.Depth == 0 {
			continue
		}
		// A placeholder whose children are card parts shows as one card.
		isCardGroup := a.IsPlaceholder && a.Kind == "credit_card" && len(children[a.ID]) > 0
		if a.IsPlaceholder && !isCardGroup {
			continue
		}
		if a.ParentID != nil {
			if p := byID[*a.ParentID]; p.IsPlaceholder && p.Kind == "credit_card" && len(children[p.ID]) > 0 {
				continue // shown through its card
			}
		}
		g := groupOf(a)
		if g == "owed" && a.Carrying == 0 {
			continue // nothing owed: no need to show it
		}
		sign := int64(1)
		if a.Type == ledger.Liability {
			sign = -1
		}
		row := accountListRow{ID: a.ID, Name: a.Name, Amount: amountHTML(base.Code, sign*a.Carrying, base.Decimals, false), Href: "/accounts/" + strconv.FormatInt(a.ID, 10)}
		if g == "owed" {
			row.Href = "/owed"
		}
		switch {
		case isCardGroup:
			for _, part := range children[a.ID] {
				if part.CommodityID != base.ID && part.Balance != 0 {
					row.Sub = l.T("acc.includes", plainAmount(part.CommodityCode, -part.Balance, part.Decimals))
				}
			}
			row.Meta = l.T("acc.kind.credit_card")
		default:
			row.Meta = l.T("acc.kind." + a.Kind)
			if a.CommodityID != base.ID {
				row.Sub = plainAmount(a.CommodityCode, sign*a.Balance, a.Decimals)
			}
		}
		if n := activity[a.ID]; n > 0 && !isCardGroup {
			row.Meta += " · " + l.T("acc.count", n)
		}
		totals[g] += a.Carrying
		groups[g].Rows = append(groups[g].Rows, row)
	}
	var out []accountGroup
	var net int64
	for _, k := range order {
		g := groups[k]
		net += totals[k]
		if len(g.Rows) == 0 {
			continue
		}
		g.Total = amountHTML(base.Code, totals[k], base.Decimals, false)
		out = append(out, *g)
	}

	// Net worth over the chosen period.
	changes, err := s.store.NetWorthChanges(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	today := s.today()
	period := r.URL.Query().Get("p")
	if !validPeriod(period) {
		period = "3m"
	}
	var first time.Time
	if len(changes) > 0 {
		first = changes[0].Date
	}
	start := periodStart(period, today, first)
	line := cumulative(changes, start, today)
	paths, area := sparkPath(340, 64, len(line), line)
	d := data{
		"Title": "acc.title", "Authed": true, "Groups": out, "Period": period, "Periods": periods,
		"NetWorth": amountHTML(base.Code, net, base.Decimals, false), "Empty": len(out) == 0,
	}
	if len(line) > 1 && len(changes) > 0 {
		from, to := line[0], line[len(line)-1]
		change := to - from
		sign := "+"
		if change < 0 {
			sign = "−"
		}
		text := sign + plainAmount(base.Code, abs64(change), base.Decimals)
		if from > 0 {
			text += fmt.Sprintf(" (%s%%)", money.Format(abs64(change)*1000/from/10, 0)+","+strconv.FormatInt(abs64(change)*1000/from%10, 10))
		}
		d["Change"] = l.T("acc.change."+period, text)
		d["Line"] = paths[0]
		d["Area"] = area
		d["Trend"] = map[bool]string{true: "up", false: "down"}[change >= 0]
	}
	s.render(w, r, http.StatusOK, "accounts", d)
}

func validPeriod(p string) bool {
	for _, v := range periods {
		if v == p {
			return true
		}
	}
	return false
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

type partTab struct {
	ID       int64
	Label    string
	Selected bool
}

func (s *Server) accountDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.loc(r)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	base, err := s.store.BaseCommodity(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tree, err := s.store.AccountTree(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var acct *store.AccountRow
	var parts []store.AccountRow
	for i := range tree {
		if tree[i].ID == id {
			acct = &tree[i]
		}
		if tree[i].ParentID != nil && *tree[i].ParentID == id {
			parts = append(parts, tree[i])
		}
	}
	if acct == nil || acct.Type.IsCategory() || acct.Type == ledger.Equity || (acct.IsPlaceholder && len(parts) == 0) {
		http.NotFound(w, r)
		return
	}
	sign := int64(1)
	if acct.Type == ledger.Liability {
		sign = -1
	}
	d := data{"Title": "acc.detail", "Authed": true, "Name": acct.Name, "IsCard": acct.Kind == "credit_card"}

	// A card with parts: the header shows the whole card, tabs pick a part.
	shown := *acct
	if acct.IsPlaceholder {
		d["Total"] = amountHTML(base.Code, sign*acct.Carrying, base.Decimals, false)
		d["TotalNote"] = l.T("acc.total.note")
		part, _ := strconv.ParseInt(r.URL.Query().Get("part"), 10, 64)
		shown = parts[0]
		var tabs []partTab
		for _, p := range parts {
			if p.ID == part {
				shown = p
			}
		}
		for _, p := range parts {
			tabs = append(tabs, partTab{ID: p.ID, Label: p.Name + " · " + p.CommodityCode, Selected: p.ID == shown.ID})
		}
		d["Tabs"] = tabs
		d["ParentID"] = acct.ID
	}
	d["Balance"] = amountHTML(shown.CommodityCode, sign*shown.Balance, shown.Decimals, false)
	if shown.CommodityID != base.ID {
		d["BalanceBase"] = l.T("acc.booked", plainAmount(base.Code, sign*shown.Carrying, base.Decimals))
	}
	d["Kind"] = l.T("acc.kind." + shown.Kind)

	// Actions: add a transaction here; pay what a card owes.
	q := url.Values{"account": {strconv.FormatInt(shown.ID, 10)}}
	d["AddHref"] = "/transactions/new?" + q.Encode()
	if shown.Type == ledger.Liability && shown.Balance < 0 {
		payFrom, err := s.payingAccount(r, shown)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		pq := url.Values{"kind": {"transfer"}, "to_account": {strconv.FormatInt(shown.ID, 10)}}
		if payFrom != 0 {
			pq.Set("account", strconv.FormatInt(payFrom, 10))
		}
		owed := money.Format(-shown.Balance, shown.Decimals)
		if shown.CommodityID == base.ID {
			pq.Set("amount", owed)
		} else {
			pq.Set("to_amount", owed)
		}
		d["PayHref"] = "/transactions/new?" + pq.Encode()
		d["PayLabel"] = l.T("acc.pay", plainAmount(shown.CommodityCode, -shown.Balance, shown.Decimals))
	}

	views, err := s.store.ListTransactions(ctx, store.TxFilter{AccountID: shown.ID, Limit: 200})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	d["Groups"] = groupRows(views, base, s.today(), l)
	d["More"] = len(views) == 200
	d["ListHref"] = "/transactions?" + url.Values{"account": {strconv.FormatInt(shown.ID, 10)}, "month": {s.today().Format("2006-01")}}.Encode()
	s.render(w, r, http.StatusOK, "account", d)
}

// payingAccount is where a card is paid from: the most used checking account.
func (s *Server) payingAccount(r *http.Request, _ store.AccountRow) (int64, error) {
	accounts, err := s.store.PickAccounts(r.Context())
	if err != nil {
		return 0, err
	}
	for _, a := range accounts {
		if a.Kind == "checking" && a.Type == ledger.Asset {
			return a.ID, nil
		}
	}
	return 0, nil
}
