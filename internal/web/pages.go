package web

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"finance/internal/i18n"
	"finance/internal/ledger"
	"finance/internal/store"
)

type liquidRow struct {
	Name   string
	Amount template.HTML
}

// home follows the mockup: what is available to spend, this month's spending
// against last month, and the latest transactions. Forecast, budgets and
// upcoming bills join it with their modules.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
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
	// Available to spend: money in checking and cash accounts. Funds set
	// aside are subtracted once budgets and sinking funds exist.
	var available int64
	var liquid []liquidRow
	for _, a := range tree {
		if a.Type == ledger.Asset && !a.IsPlaceholder && (a.Kind == "checking" || a.Kind == "cash") && a.Carrying != 0 {
			available += a.Carrying
			liquid = append(liquid, liquidRow{Name: a.Name, Amount: amountHTML(base.Code, a.Carrying, base.Decimals, false)})
		}
	}

	today := s.today()
	monthStart := ledger.Date(today.Year(), today.Month(), 1)
	lastStart := monthStart.AddDate(0, -1, 0)
	daily, err := s.store.DailySpending(ctx, lastStart, today)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	thisMonth := cumulative(onlyFrom(daily, monthStart), monthStart, today)
	lastEnd := monthStart.AddDate(0, 0, -1)
	lastMonth := cumulative(daily, lastStart, lastEnd)
	spent := thisMonth[len(thisMonth)-1]
	// Compare with the same day of last month (or its last day).
	day := today.Day()
	if day > len(lastMonth) {
		day = len(lastMonth)
	}
	lastAtDay := lastMonth[day-1]
	days := len(lastMonth)
	if dm := monthStart.AddDate(0, 1, -1).Day(); dm > days {
		days = dm
	}
	paths, _ := sparkPath(300, 110, days, thisMonth, lastMonth)
	diff := spent - lastAtDay
	cmp := l.T("home.spend.same")
	switch {
	case diff > 0:
		cmp = l.T("home.spend.more", plainAmount(base.Code, diff, base.Decimals))
	case diff < 0:
		cmp = l.T("home.spend.less", plainAmount(base.Code, -diff, base.Decimals))
	}

	recent, err := s.store.ListTransactions(ctx, store.TxFilter{Limit: 6})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var recentRows []txRow
	for _, v := range recent {
		recentRows = append(recentRows, describe(v, base, l))
	}
	hour := s.now().In(santiago).Hour()
	greeting := "home.hello.evening"
	switch {
	case hour >= 5 && hour < 12:
		greeting = "home.hello.morning"
	case hour >= 12 && hour < 20:
		greeting = "home.hello.afternoon"
	}
	owedPeople, err := s.store.OwedByPerson(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var owed int64
	for _, p := range owedPeople {
		owed += p.Open
	}
	owedNote := ""
	switch {
	case len(owedPeople) == 1:
		owedNote = l.T("home.owed.one", owedPeople[0].Name)
	case len(owedPeople) > 1:
		owedNote = l.T("home.owed.many", len(owedPeople))
	}
	s.render(w, r, http.StatusOK, "home", data{
		"Owed": amountHTML(base.Code, owed, base.Decimals, false), "HasOwed": owed > 0, "OwedNote": owedNote,
		"Title": "home.title", "Authed": true, "Greeting": greeting,
		"Today":     longDate(l, today),
		"Available": amountHTML(base.Code, available, base.Decimals, false), "Liquid": liquid,
		"Spent": amountHTML(base.Code, spent, base.Decimals, false), "Compare": cmp,
		"ThisLine": paths[0], "LastLine": paths[1],
		"ThisName": l.T("date.month." + strconv.Itoa(int(monthStart.Month()))), "LastName": l.T("date.month." + strconv.Itoa(int(lastStart.Month()))),
		"Recent": recentRows, "Empty": len(recent) == 0,
	})
}

// onlyFrom drops amounts before a date.
func onlyFrom(in []store.DayAmount, from time.Time) []store.DayAmount {
	var out []store.DayAmount
	for _, d := range in {
		if !d.Date.Before(from) {
			out = append(out, d)
		}
	}
	return out
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	entries, err := s.audit.Recent(ctx, 200)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	left, err := s.auth.RecoveryCodesLeft(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "settings", data{"Title": "settings.title", "Authed": true, "Audit": entries, "CodesLeft": left})
}

var tokenNames = []string{"paper", "surface", "ink", "muted", "line", "accent", "income", "warning", "danger"}

// styleguide is the hidden page that shows every shared component.
func (s *Server) styleguide(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "styleguide", data{
		"Title": "sg.title", "Authed": true, "Tokens": tokenNames, "Missing": i18n.Missing(),
	})
}

// longDate is the greeting's date: "Martes 15 de diciembre" in Spanish,
// "Tuesday, December 15" in English.
func longDate(l i18n.Localizer, d time.Time) string {
	wd := l.T("date.wdlong." + strconv.Itoa(int(d.Weekday())))
	month := l.T("date.month." + strconv.Itoa(int(d.Month())))
	if of := l.T("date.of"); of != "" {
		return wd + " " + strconv.Itoa(d.Day()) + " " + of + " " + strings.ToLower(month)
	}
	return wd + ", " + month + " " + strconv.Itoa(d.Day())
}
