package web

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"finance/internal/audit"
	"finance/internal/ezb"
	"finance/internal/ledger"
	"finance/internal/money"
	"finance/internal/rates"
)

// pendingImports keeps an uploaded file's rows between the preview and the
// import, so the file is not sent twice. One user, one instance: memory is enough.
type pendingImports struct {
	mu    sync.Mutex
	items map[string]pendingImport
}

type pendingImport struct {
	rows    []ezb.Row
	name    string
	expires time.Time
}

func (p *pendingImports) put(rows []ezb.Row, name string, now time.Time) string {
	b := make([]byte, 12)
	rand.Read(b)
	token := hex.EncodeToString(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.items == nil {
		p.items = map[string]pendingImport{}
	}
	for k, it := range p.items {
		if now.After(it.expires) {
			delete(p.items, k)
		}
	}
	p.items[token] = pendingImport{rows: rows, name: name, expires: now.Add(time.Hour)}
	return token
}

func (p *pendingImports) get(token string, now time.Time) (pendingImport, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	it, ok := p.items[token]
	if !ok || now.After(it.expires) {
		return pendingImport{}, false
	}
	return it, true
}

func (p *pendingImports) drop(token string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.items, token)
}

func (s *Server) importForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "import", data{"Title": "imp.title", "Authed": true})
}

type importAccountRow struct {
	Key      string // form field name
	Name     string
	Currency string
	Rows     int
	Balance  string
	Choice   string // "new:<kind>" or "acct:<id>"
}

type importOption struct {
	Value, Label string
	Group        string // "new" or "existing"
}

func (s *Server) importPreview(w http.ResponseWriter, r *http.Request) {
	l := s.loc(r)
	retry := func(msg string) {
		s.render(w, r, http.StatusUnprocessableEntity, "import", data{"Title": "imp.title", "Authed": true, "Error": msg})
	}
	r.Body = http.MaxBytesReader(w, r.Body, 20<<20)
	file, header, err := r.FormFile("file")
	if err != nil {
		retry(l.T("err.imp.nofile"))
		return
	}
	defer file.Close()
	rows, err := ezb.Parse(file)
	if err != nil {
		retry(l.T("err.imp.parse", err.Error()))
		return
	}
	if len(rows) == 0 {
		retry(l.T("err.imp.empty"))
		return
	}
	token := s.imports.put(rows, header.Filename, s.now())
	s.renderImportPreview(w, r, token, header.Filename, rows, "")
}

func (s *Server) renderImportPreview(w http.ResponseWriter, r *http.Request, token, name string, rows []ezb.Row, errMsg string) {
	ctx := r.Context()
	l := s.loc(r)
	plan, err := ezb.MakePlan(ctx, s.store, rows)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	accounts, err := s.store.PickAccounts(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var options []importOption
	for _, k := range ezb.Kinds {
		options = append(options, importOption{Value: "new:" + k, Label: l.T("imp.new." + k), Group: "new"})
	}
	for _, a := range accounts {
		if a.Type == ledger.Asset || a.Type == ledger.Liability {
			options = append(options, importOption{Value: "acct:" + strconv.FormatInt(a.ID, 10), Label: a.Name + " · " + a.CommodityCode, Group: "existing"})
		}
	}
	var accRows []importAccountRow
	for i, a := range plan.Accounts {
		choice := "new:" + a.Default.NewKind
		if a.Default.ExistingID != 0 {
			choice = "acct:" + strconv.FormatInt(a.Default.ExistingID, 10)
		}
		decimals := 2
		if c, err := s.store.CommodityByCode(ctx, a.Currency); err == nil {
			decimals = c.Decimals
		}
		bal := "?"
		if v, err := money.Parse(a.Balance.FloatString(decimals), decimals); err == nil {
			bal = plainAmount(a.Currency, v, decimals)
		}
		accRows = append(accRows, importAccountRow{Key: "acct_" + strconv.Itoa(i), Name: a.Name, Currency: a.Currency, Rows: a.Rows, Balance: bal, Choice: choice})
	}
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusUnprocessableEntity
	}
	years := make([]string, len(plan.ForeignYears))
	for i, y := range plan.ForeignYears {
		years[i] = strconv.Itoa(y)
	}
	s.render(w, r, status, "import_preview", data{
		"Title": "imp.preview", "Authed": true, "Error": errMsg, "Token": token, "FileName": name,
		"Plan": plan, "Accounts": accRows, "Options": options,
		"From": plan.From.Format("02-01-2006"), "To": plan.To.Format("02-01-2006"),
		"Foreign": strings.Join(plan.ForeignCodes, ", "), "Years": strings.Join(years, ", "),
		"Unknown": strings.Join(plan.UnknownCodes, ", "),
	})
}

// importRetry shows the preview again for a file already uploaded (after
// fixing what made rows fail, such as a missing exchange rate).
func (s *Server) importRetry(w http.ResponseWriter, r *http.Request) {
	token := r.PostFormValue("token")
	pending, ok := s.imports.get(token, s.now())
	if !ok {
		s.render(w, r, http.StatusUnprocessableEntity, "import", data{"Title": "imp.title", "Authed": true, "Error": s.loc(r).T("err.imp.expired")})
		return
	}
	s.renderImportPreview(w, r, token, pending.name, pending.rows, "")
}

type balanceRow struct {
	Name           string
	File, Ledger   string
	OK             bool
	Mismatch, Diff string
}

func (s *Server) importCommit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.loc(r)
	token := r.PostFormValue("token")
	pending, ok := s.imports.get(token, s.now())
	if !ok {
		s.render(w, r, http.StatusUnprocessableEntity, "import", data{"Title": "imp.title", "Authed": true, "Error": l.T("err.imp.expired")})
		return
	}
	plan, err := ezb.MakePlan(ctx, s.store, pending.rows)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	opt := ezb.Options{Accounts: map[string]ezb.Choice{}, HideUnused: r.PostFormValue("hide_unused") == "on", ManualRates: map[string]string{}}
	for i, a := range plan.Accounts {
		v := r.PostFormValue("acct_" + strconv.Itoa(i))
		switch {
		case strings.HasPrefix(v, "acct:"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(v, "acct:"), 10, 64)
			opt.Accounts[a.Name] = ezb.Choice{ExistingID: id}
		case strings.HasPrefix(v, "new:"):
			opt.Accounts[a.Name] = ezb.Choice{NewKind: strings.TrimPrefix(v, "new:")}
		}
	}
	for _, code := range plan.ForeignCodes {
		if v := strings.TrimSpace(r.PostFormValue("rate_" + code)); v != "" {
			if !rateRE.MatchString(v) {
				s.renderImportPreview(w, r, token, pending.name, pending.rows, l.T("err.tx.rate"))
				return
			}
			opt.ManualRates[code] = v
		}
	}
	svc, err := s.ledgerService(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var source ezb.RateSource
	if r.PostFormValue("fetch_rates") == "on" {
		source = rates.Mindicador
	}
	res, err := ezb.Apply(ctx, s.store, svc, plan, opt, source)
	if err != nil {
		var ve *ledger.ValidationError
		if errors.As(err, &ve) {
			s.renderImportPreview(w, r, token, pending.name, pending.rows, err.Error())
			return
		}
		s.fail(w, r, err)
		return
	}
	s.audit.Record(ctx, audit.ImportCommitted, s.clientIP(r), map[string]any{
		"source": "ezbookkeeping", "file": pending.name, "imported": res.Imported, "skipped": res.Skipped, "errors": len(res.Errors),
	})
	if len(res.Errors) == 0 {
		s.imports.drop(token)
	}
	var balances []balanceRow
	allOK := true
	for _, b := range res.Balances {
		row := balanceRow{Name: b.Name, File: plainAmount(b.Currency, b.File, b.Decimals), Ledger: plainAmount(b.Currency, b.Ledger, b.Decimals), OK: b.OK()}
		if !row.OK {
			allOK = false
			row.Diff = plainAmount(b.Currency, b.Ledger-b.File, b.Decimals)
		}
		balances = append(balances, row)
	}
	s.render(w, r, http.StatusOK, "import_done", data{
		"Title": "imp.done", "Authed": true, "Res": res, "Balances": balances, "AllOK": allOK, "Token": token,
		"HasErrors": len(res.Errors) > 0,
	})
}
