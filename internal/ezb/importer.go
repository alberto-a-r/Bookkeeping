package ezb

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"finance/internal/ledger"
	"finance/internal/store"
)

// Kinds a new account can be created as. "credit_card" makes a liability.
var Kinds = []string{"checking", "savings", "cash", "credit_card", "fund", "deposit"}

// GuessKind picks a kind from an account's name.
func GuessKind(name string) string {
	n := strings.ToLower(name)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(n, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("credito", "crédito", "credit", "visa", "mastercard", "tarjeta", "cmr"):
		return "credit_card"
	case has("billetera", "efectivo", "cash", "wallet"):
		return "cash"
	case has("depósito a plazo", "deposito a plazo", "dap", "plazo"):
		return "deposit"
	case has("fintual", "fondo", "fund", "inversi", "racional", "acciones"):
		return "fund"
	case has("ahorro", "saving"):
		return "savings"
	}
	return "checking"
}

// Choice is where an exported account goes: an existing account, or a new
// one of a kind.
type Choice struct {
	ExistingID int64
	NewKind    string
}

// AccountSummary describes one exported account for the preview.
type AccountSummary struct {
	Name     string
	Currency string
	Rows     int
	Balance  *big.Rat // final balance in the file, in the account's currency
	Default  Choice   // proposed mapping
}

// Plan is what an import would do.
type Plan struct {
	Rows           []Row
	New            int // rows not imported before
	AlreadyDone    int
	ByType         map[string]int
	From, To       time.Time
	Accounts       []AccountSummary
	Categories     int      // distinct category leaves used
	ForeignYears   []int    // years with rows in a foreign currency (need exchange rates)
	ForeignCodes   []string // those currencies
	UnknownCodes   []string // currencies this ledger does not have
	TagCount       int
	BalanceChanges int
}

// MakePlan summarizes rows against the ledger as it stands.
func MakePlan(ctx context.Context, st *store.Store, rows []Row) (*Plan, error) {
	base, err := st.BaseCommodity(ctx)
	if err != nil {
		return nil, err
	}
	p := &Plan{Rows: rows, ByType: map[string]int{}}
	hashes := make([]string, len(rows))
	for i, r := range rows {
		hashes[i] = r.Hash
	}
	done, err := st.ImportedHashes(ctx, hashes)
	if err != nil {
		return nil, err
	}
	accounts := map[string]*AccountSummary{}
	add := func(name, code string, delta *big.Rat) {
		a, ok := accounts[name]
		if !ok {
			a = &AccountSummary{Name: name, Currency: code, Balance: new(big.Rat)}
			accounts[name] = a
		}
		a.Rows++
		a.Balance.Add(a.Balance, delta)
	}
	cats := map[string]bool{}
	years := map[int]bool{}
	codes := map[string]bool{}
	unknown := map[string]bool{}
	tags := map[string]bool{}
	for _, r := range rows {
		if done[r.Hash] {
			p.AlreadyDone++
		} else {
			p.New++
		}
		p.ByType[r.Type]++
		if p.From.IsZero() || r.Date.Before(p.From) {
			p.From = r.Date
		}
		if r.Date.After(p.To) {
			p.To = r.Date
		}
		neg := new(big.Rat).Neg(r.Amount)
		switch r.Type {
		case TypeExpense:
			add(r.Account, r.AccountCurrency, neg)
			cats["e\x1f"+r.Category+"\x1f"+r.SubCategory] = true
		case TypeIncome:
			add(r.Account, r.AccountCurrency, r.Amount)
			cats["i\x1f"+r.Category+"\x1f"+r.SubCategory] = true
		case TypeTransfer:
			add(r.Account, r.AccountCurrency, neg)
			add(r.Account2, r.Account2Currency, r.Account2Amount)
		case TypeBalance:
			add(r.Account, r.AccountCurrency, r.Amount)
			p.BalanceChanges++
		}
		for _, c := range []string{r.AccountCurrency, r.Account2Currency} {
			if c == "" || c == base.Code {
				continue
			}
			years[r.Date.Year()] = true
			codes[c] = true
			if _, err := st.CommodityByCode(ctx, c); err != nil {
				unknown[c] = true
			}
		}
		for _, t := range r.Tags {
			tags[t] = true
		}
	}
	p.Categories = len(cats)
	p.TagCount = len(tags)
	for y := range years {
		p.ForeignYears = append(p.ForeignYears, y)
	}
	sort.Ints(p.ForeignYears)
	for c := range codes {
		p.ForeignCodes = append(p.ForeignCodes, c)
	}
	sort.Strings(p.ForeignCodes)
	for c := range unknown {
		p.UnknownCodes = append(p.UnknownCodes, c)
	}
	sort.Strings(p.UnknownCodes)

	assetRoot, _ := st.RootAccount(ctx, ledger.Asset)
	liabRoot, _ := st.RootAccount(ctx, ledger.Liability)
	for _, a := range accounts {
		a.Default = Choice{NewKind: GuessKind(a.Name)}
		// An account of the same name from an earlier import is reused.
		for _, root := range []ledger.Account{assetRoot, liabRoot} {
			if root.ID == 0 {
				continue
			}
			if existing, err := st.ChildAccount(ctx, root.ID, a.Name); err == nil && !existing.IsPlaceholder {
				a.Default = Choice{ExistingID: existing.ID}
			}
		}
		p.Accounts = append(p.Accounts, *a)
	}
	sort.Slice(p.Accounts, func(i, j int) bool {
		if p.Accounts[i].Rows != p.Accounts[j].Rows {
			return p.Accounts[i].Rows > p.Accounts[j].Rows
		}
		return p.Accounts[i].Name < p.Accounts[j].Name
	})
	return p, nil
}

// RateSource loads exchange rates (currency per 1 unit, in the base currency)
// for every day it has in a year.
type RateSource func(ctx context.Context, code string, year int) (map[time.Time]string, error)

// Options steer an import.
type Options struct {
	Accounts    map[string]Choice // by exported account name
	HideUnused  bool              // archive example accounts and categories that end up unused
	ManualRates map[string]string // per currency: one rate for dates with no rate at all
}

// RowError is a row that could not be imported.
type RowError struct {
	Line int
	Err  string
}

// Result is what an import did.
type Result struct {
	Imported, Skipped int
	Errors            []RowError
	CreatedAccounts   int
	CreatedCategories int
	Archived          int64
	RatesLoaded       int
	RateNote          string // a rate problem worth showing
	Balances          []BalanceCheck
}

// BalanceCheck compares an account's balance in the ledger with the file.
type BalanceCheck struct {
	Name     string
	Currency string
	Decimals int
	File     int64
	Ledger   int64
}

func (b BalanceCheck) OK() bool { return b.File == b.Ledger }

type importer struct {
	st       *store.Store
	svc      *ledger.Service
	base     ledger.Commodity
	accounts map[string]ledger.Account   // exported name → ledger account
	cats     map[string]ledger.Account   // "e|cat|sub" → category leaf
	coms     map[string]ledger.Commodity // by code
	equity   ledger.Account
	res      *Result
}

// Apply imports every row not imported before. Each row is its own ledger
// transaction, so a failed row does not stop the others; running the import
// again picks up only what is missing.
func Apply(ctx context.Context, st *store.Store, svc *ledger.Service, p *Plan, opt Options, rates RateSource) (*Result, error) {
	im := &importer{st: st, svc: svc, base: svc.Base(), accounts: map[string]ledger.Account{},
		cats: map[string]ledger.Account{}, coms: map[string]ledger.Commodity{}, res: &Result{}}
	before, err := st.AllAccountIDs(ctx)
	if err != nil {
		return nil, err
	}
	if im.equity, err = st.FirstAccountOfType(ctx, ledger.Equity); err != nil {
		return nil, fmt.Errorf("no equity account for opening balances: %w", err)
	}
	for _, a := range p.Accounts {
		choice, ok := opt.Accounts[a.Name]
		if !ok {
			choice = a.Default
		}
		acct, err := im.account(ctx, a, choice)
		if err != nil {
			return nil, fmt.Errorf("account %q: %w", a.Name, err)
		}
		im.accounts[a.Name] = acct
	}
	im.loadRates(ctx, p, opt, rates)

	done, err := st.ImportedHashes(ctx, hashesOf(p.Rows))
	if err != nil {
		return nil, err
	}
	for _, r := range p.Rows {
		if done[r.Hash] {
			im.res.Skipped++
			continue
		}
		if err := im.row(ctx, r); err != nil {
			var ve *ledger.ValidationError
			if errors.Is(err, ledger.ErrMissingRate) || errors.As(err, &ve) || isRowError(err) {
				im.res.Errors = append(im.res.Errors, RowError{Line: r.Line, Err: err.Error()})
				continue
			}
			return im.res, fmt.Errorf("line %d: %w", r.Line, err)
		}
		im.res.Imported++
	}
	if opt.HideUnused {
		if im.res.Archived, err = st.ArchiveUnused(ctx, before); err != nil {
			return im.res, err
		}
	}
	return im.res, im.checkBalances(ctx, p)
}

type rowError struct{ msg string }

func (e rowError) Error() string { return e.msg }

func isRowError(err error) bool {
	var re rowError
	return errors.As(err, &re)
}

func hashesOf(rows []Row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Hash
	}
	return out
}

func (im *importer) commodity(ctx context.Context, code string) (ledger.Commodity, error) {
	if c, ok := im.coms[code]; ok {
		return c, nil
	}
	c, err := im.st.CommodityByCode(ctx, code)
	if err != nil {
		return c, rowError{fmt.Sprintf("currency %s is not set up in this app", code)}
	}
	im.coms[code] = c
	return c, nil
}

func (im *importer) account(ctx context.Context, a AccountSummary, choice Choice) (ledger.Account, error) {
	if choice.ExistingID != 0 {
		accts, err := im.st.Accounts(ctx, []int64{choice.ExistingID})
		if err != nil {
			return ledger.Account{}, err
		}
		acct, ok := accts[choice.ExistingID]
		if !ok || acct.IsPlaceholder || acct.Type.IsCategory() {
			return ledger.Account{}, errors.New("the chosen account cannot take transactions")
		}
		return acct, nil
	}
	kind := choice.NewKind
	typ := ledger.Asset
	if kind == "credit_card" {
		typ = ledger.Liability
	}
	valid := false
	for _, k := range Kinds {
		valid = valid || k == kind
	}
	if !valid {
		return ledger.Account{}, fmt.Errorf("unknown account kind %q", kind)
	}
	root, err := im.st.RootAccount(ctx, typ)
	if err != nil {
		return ledger.Account{}, err
	}
	if existing, err := im.st.ChildAccount(ctx, root.ID, a.Name); err == nil && !existing.IsPlaceholder {
		return existing, nil
	}
	com, err := im.commodity(ctx, a.Currency)
	if err != nil {
		return ledger.Account{}, err
	}
	im.res.CreatedAccounts++
	return im.st.CreateAccount(ctx, store.NewAccount{Name: a.Name, ParentID: root.ID, Type: typ, Kind: kind, CommodityID: com.ID})
}

// category finds or creates Expenses › Category › Sub Category.
func (im *importer) category(ctx context.Context, typ ledger.AccountType, cat, sub string) (ledger.Account, error) {
	if cat == "" {
		cat = map[ledger.AccountType]string{ledger.Expense: "Uncategorized expenses", ledger.Income: "Uncategorized income"}[typ]
	}
	key := string(typ) + "\x1f" + cat + "\x1f" + sub
	if a, ok := im.cats[key]; ok {
		return a, nil
	}
	root, err := im.st.RootAccount(ctx, typ)
	if err != nil {
		return ledger.Account{}, err
	}
	find := func(parent int64, name string, placeholder bool) (ledger.Account, error) {
		if a, err := im.st.ChildAccount(ctx, parent, name); err == nil {
			if a.IsPlaceholder == placeholder {
				return a, nil
			}
			if !placeholder {
				// A group of the same name exists: put the leaf inside it.
				return im.st.CreateAccount(ctx, store.NewAccount{Name: name, ParentID: a.ID, Type: typ, Kind: "category", CommodityID: im.base.ID})
			}
		}
		im.res.CreatedCategories++
		n := store.NewAccount{Name: name, ParentID: parent, Type: typ, Kind: "category", Placeholder: placeholder}
		if !placeholder {
			n.CommodityID = im.base.ID
		}
		return im.st.CreateAccount(ctx, n)
	}
	var leaf ledger.Account
	if sub == "" {
		leaf, err = find(root.ID, cat, false)
	} else {
		var group ledger.Account
		if group, err = find(root.ID, cat, true); err == nil {
			leaf, err = find(group.ID, sub, false)
		}
	}
	if err != nil {
		return leaf, err
	}
	im.cats[key] = leaf
	return leaf, nil
}

func (im *importer) row(ctx context.Context, r Row) error {
	acct := im.accounts[r.Account]
	acctC, err := im.st.Commodity(ctx, acct.CommodityID)
	if err != nil {
		return err
	}
	rowC, err := im.commodity(ctx, r.AccountCurrency)
	if err != nil {
		return err
	}
	amount, err := minor(r.Amount, rowC.Decimals)
	if err != nil {
		return rowError{err.Error()}
	}
	var tx *ledger.Transaction
	switch r.Type {
	case TypeExpense, TypeIncome:
		if amount == 0 {
			return rowError{"amount is zero"}
		}
		typ := ledger.Expense
		if r.Type == TypeIncome {
			typ = ledger.Income
		}
		cat, err := im.category(ctx, typ, r.Category, r.SubCategory)
		if err != nil {
			return err
		}
		// A negative expense is a refund, a negative income a reversal.
		build := ledger.BuildPurchase
		if (typ == ledger.Income) != (amount < 0) {
			build = ledger.BuildIncome
		}
		if amount < 0 {
			amount = -amount
		}
		tx, err = build(ctx, im.svc.Rates(), im.base, ledger.PurchaseInput{
			Date: r.Date, Paying: acct, PayingCommodity: acctC, Category: cat, Amount: amount, Currency: rowC,
			Description: r.Description,
		})
		if err != nil {
			return err
		}
	case TypeTransfer:
		to := im.accounts[r.Account2]
		toC, err := im.st.Commodity(ctx, to.CommodityID)
		if err != nil {
			return err
		}
		toRowC, err := im.commodity(ctx, r.Account2Currency)
		if err != nil {
			return err
		}
		toAmount, err := minor(r.Account2Amount, toRowC.Decimals)
		if err != nil {
			return rowError{err.Error()}
		}
		if acctC.ID != rowC.ID || toC.ID != toRowC.ID {
			return rowError{"a transfer between accounts mapped to a different currency cannot be imported"}
		}
		from := acct
		if amount < 0 { // a negative transfer runs the other way
			from, to, acctC, toC, amount, toAmount = to, from, toC, acctC, -toAmount, -amount
		}
		if acctC.ID == toC.ID && amount != toAmount {
			return rowError{fmt.Sprintf("the two amounts differ (%s and %s)", r.Amount.FloatString(2), r.Account2Amount.FloatString(2))}
		}
		tx, err = ledger.BuildTransfer(ctx, im.svc.Rates(), im.base, ledger.TransferInput{
			Date: r.Date, From: from, To: to, FromCommodity: acctC, ToCommodity: toC, Amount: amount, ToAmount: toAmount,
			Description: r.Description,
		})
		if err != nil {
			return err
		}
	case TypeBalance:
		if amount == 0 {
			return rowError{"balance change of zero"}
		}
		if acctC.ID != rowC.ID {
			return rowError{"a balance change on an account mapped to a different currency cannot be imported"}
		}
		baseValue, err := im.svc.Rates().Convert(ctx, amount, acctC, im.base, r.Date)
		if err != nil {
			return err
		}
		desc := r.Description
		if desc == "" {
			desc = "Balance adjustment (ezBookkeeping)"
		}
		tx = &ledger.Transaction{Date: r.Date, Description: desc, Postings: []ledger.Posting{
			{AccountID: acct.ID, Amount: amount, BaseAmount: baseValue},
			{AccountID: im.equity.ID, Amount: -baseValue, BaseAmount: -baseValue},
		}}
	}
	tx.Status = ledger.StatusCleared
	h := r.Hash
	tx.ImportHash = &h
	// History is not an estimate: the amounts are what was recorded at the time.
	for i := range tx.Postings {
		tx.Postings[i].IsEstimated = false
	}
	id, err := im.svc.Create(ctx, tx)
	if err != nil {
		return err
	}
	for _, t := range r.Tags {
		if err := im.st.TagTransaction(ctx, id, t); err != nil {
			return err
		}
	}
	return nil
}

// loadRates makes sure each foreign-currency date has a rate: fetched for
// whole years from the source, then the manual rate for anything still missing.
func (im *importer) loadRates(ctx context.Context, p *Plan, opt Options, source RateSource) {
	for _, code := range p.ForeignCodes {
		com, err := im.commodity(ctx, code)
		if err != nil {
			continue
		}
		if source != nil {
			for _, year := range p.ForeignYears {
				series, err := source(ctx, code, year)
				if err != nil {
					im.res.RateNote = err.Error()
					continue
				}
				for day, v := range series {
					if err := im.st.AddPriceIfMissing(ctx, com.ID, im.base.ID, day, v, "mindicador.cl"); err == nil {
						im.res.RatesLoaded++
					}
				}
			}
		}
		manual := strings.ReplaceAll(strings.TrimSpace(opt.ManualRates[code]), ",", ".")
		if manual == "" {
			continue
		}
		for _, r := range p.Rows {
			if r.AccountCurrency != code && r.Account2Currency != code {
				continue
			}
			if ok, err := im.st.HasPriceNear(ctx, com.ID, im.base.ID, r.Date); err == nil && !ok {
				if err := im.st.AddPriceIfMissing(ctx, com.ID, im.base.ID, r.Date, manual, "manual"); err == nil {
					im.res.RatesLoaded++
				}
			}
		}
	}
}

func (im *importer) checkBalances(ctx context.Context, p *Plan) error {
	far := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	seen := map[int64]bool{}
	for _, a := range p.Accounts {
		acct := im.accounts[a.Name]
		com, err := im.st.Commodity(ctx, acct.CommodityID)
		if err != nil {
			return err
		}
		want, err := minor(a.Balance, com.Decimals)
		if err != nil || com.Code != a.Currency {
			continue // mapped to another currency: not comparable
		}
		bal, _, err := im.st.AccountTotals(ctx, acct.ID, far)
		if err != nil {
			return err
		}
		if seen[acct.ID] {
			continue // two exported accounts mapped to one: compare once, on the first
		}
		seen[acct.ID] = true
		im.res.Balances = append(im.res.Balances, BalanceCheck{Name: acct.Name, Currency: com.Code, Decimals: com.Decimals, File: want, Ledger: bal})
	}
	return nil
}
