package ledger

import (
	"context"
	"errors"
	"math/big"
	"sort"
	"testing"
	"time"

	"finance/internal/events"
	"finance/internal/money"
)

// --- fixtures ---------------------------------------------------------------

var (
	clp = Commodity{ID: 1, Code: "CLP", Decimals: 0}
	usd = Commodity{ID: 2, Code: "USD", Decimals: 2}
	eur = Commodity{ID: 3, Code: "EUR", Decimals: 2}
	uf  = Commodity{ID: 4, Code: "UF", Decimals: 4}

	checking  = Account{ID: 10, Name: "Checking", Type: Asset, Kind: "checking", CommodityID: clp.ID}
	cardGroup = Account{ID: 20, Name: "Credit card", Type: Liability, Kind: "credit_card", IsPlaceholder: true}
	cardCLP   = Account{ID: 21, Name: "Card CLP", Type: Liability, Kind: "credit_card", CommodityID: clp.ID}
	cardUSD   = Account{ID: 22, Name: "Card USD", Type: Liability, Kind: "credit_card", CommodityID: usd.ID}
	groceries = Account{ID: 30, Name: "Groceries", Type: Expense, Kind: "category", CommodityID: clp.ID}
	fxCosts   = Account{ID: 31, Name: "FX costs", Type: Expense, Kind: "category", CommodityID: clp.ID}
	usdIncome = Account{ID: 40, Name: "USD income", Type: Income, Kind: "category", CommodityID: usd.ID}

	allAccounts = map[int64]Account{}
	commodities = map[int64]Commodity{clp.ID: clp, usd.ID: usd, eur.ID: eur, uf.ID: uf}

	fri = Date(2026, time.November, 6)
	sat = Date(2026, time.November, 7)
	mon = Date(2026, time.November, 9)
)

func init() {
	for _, a := range []Account{checking, cardGroup, cardCLP, cardUSD, groceries, fxCosts, usdIncome} {
		allAccounts[a.ID] = a
	}
}

type pricePoint struct {
	date  time.Time
	value *big.Rat
}

type fakePrices map[[2]int64][]pricePoint

func (f fakePrices) add(c, q Commodity, date time.Time, value string) {
	v, err := money.ParseRate(value)
	if err != nil {
		panic(err)
	}
	k := [2]int64{c.ID, q.ID}
	f[k] = append(f[k], pricePoint{date, v})
	sort.Slice(f[k], func(i, j int) bool { return f[k][i].date.Before(f[k][j].date) })
}

func (f fakePrices) LatestPrice(_ context.Context, c, q int64, on time.Time) (*big.Rat, bool, error) {
	pts := f[[2]int64{c, q}]
	for i := len(pts) - 1; i >= 0; i-- {
		if !pts[i].date.After(on) {
			return pts[i].value, true, nil
		}
	}
	return nil, false, nil
}

func testPrices() fakePrices {
	p := fakePrices{}
	p.add(usd, clp, fri, "950")
	p.add(usd, clp, mon, "947.5")
	p.add(eur, clp, fri, "1100")
	return p
}

func testRates() Rates { return Rates{Prices: testPrices(), BaseID: clp.ID} }

func ptr[T any](v T) *T { return &v }

func rat(t *testing.T, s string) *big.Rat {
	t.Helper()
	r, err := money.ParseRate(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func assertPostings(t *testing.T, tx *Transaction, want []Posting) {
	t.Helper()
	if len(tx.Postings) != len(want) {
		t.Fatalf("got %d postings, want %d: %+v", len(tx.Postings), len(want), tx.Postings)
	}
	for i, w := range want {
		g := tx.Postings[i]
		if g.AccountID != w.AccountID || g.Amount != w.Amount || g.BaseAmount != w.BaseAmount || g.IsEstimated != w.IsEstimated {
			t.Errorf("posting %d = {acct %d amt %d base %d est %v}, want {acct %d amt %d base %d est %v}",
				i, g.AccountID, g.Amount, g.BaseAmount, g.IsEstimated, w.AccountID, w.Amount, w.BaseAmount, w.IsEstimated)
		}
		if !eqPtr(g.OriginalAmount, w.OriginalAmount) || !eqPtr(g.OriginalCommodityID, w.OriginalCommodityID) {
			t.Errorf("posting %d original = %v %v, want %v %v", i,
				deref(g.OriginalAmount), deref(g.OriginalCommodityID), deref(w.OriginalAmount), deref(w.OriginalCommodityID))
		}
	}
	if err := Validate(tx, allAccounts, clp); err != nil {
		t.Errorf("built transaction does not validate: %v", err)
	}
}

func eqPtr(a, b *int64) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
func deref(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// --- rate lookup ------------------------------------------------------------

func TestRate(t *testing.T) {
	ctx := context.Background()
	r := testRates()
	cases := []struct {
		name     string
		from, to Commodity
		on       time.Time
		want     string
	}{
		{"same commodity", usd, usd, mon, "1"},
		{"direct", usd, clp, mon, "947.5"},
		{"weekend uses Friday", usd, clp, sat, "950"},
		{"inverse", clp, usd, mon, "2/1895"},
		{"through CLP", eur, usd, mon, "2200/1895"},
	}
	for _, c := range cases {
		got, err := r.Rate(ctx, c.from.ID, c.to.ID, c.on)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Cmp(rat(t, c.want)) != 0 {
			t.Errorf("%s: rate = %s, want %s", c.name, got.RatString(), c.want)
		}
	}
	if _, err := r.Rate(ctx, usd.ID, clp.ID, Date(2026, 1, 1)); !errors.Is(err, ErrMissingRate) {
		t.Errorf("before any price: err = %v, want ErrMissingRate", err)
	}
	if _, err := r.Rate(ctx, uf.ID, usd.ID, mon); !errors.Is(err, ErrMissingRate) {
		t.Errorf("UF with no price: err = %v, want ErrMissingRate", err)
	}
}

// --- purchases --------------------------------------------------------------

func purchase(t *testing.T, paying Account, amount int64, currency Commodity) *Transaction {
	t.Helper()
	tx, err := BuildPurchase(context.Background(), testRates(), clp, PurchaseInput{
		Date: mon, Paying: paying, PayingCommodity: commodities[paying.CommodityID],
		Category: groceries, Amount: amount, Currency: currency,
	})
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestPurchaseSameCurrencyCLP(t *testing.T) {
	tx := purchase(t, checking, 18950, clp)
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: -18950, BaseAmount: -18950},
		{AccountID: groceries.ID, Amount: 18950, BaseAmount: 18950},
	})
	if tx.Status != StatusPending {
		t.Errorf("status = %s, want pending", tx.Status)
	}
}

func TestPurchaseUSDOnCardUSDPart(t *testing.T) {
	// 20.00 USD exactly, matching the statement; base at that day's 947.5.
	tx := purchase(t, cardUSD, 2000, usd)
	assertPostings(t, tx, []Posting{
		{AccountID: cardUSD.ID, Amount: -2000, BaseAmount: -18950},
		{AccountID: groceries.ID, Amount: 18950, BaseAmount: 18950},
	})
}

func TestPurchaseEUROnUSDCardIsEstimated(t *testing.T) {
	// 10.00 EUR → USD at 1100/947.5 = 11.6095 → 11.61 USD; base 11.61 × 947.5 = 11000.475 → 11000.
	tx := purchase(t, cardUSD, 1000, eur)
	assertPostings(t, tx, []Posting{
		{AccountID: cardUSD.ID, Amount: -1161, BaseAmount: -11000, IsEstimated: true,
			OriginalAmount: ptr[int64](-1000), OriginalCommodityID: ptr(eur.ID)},
		{AccountID: groceries.ID, Amount: 11000, BaseAmount: 11000},
	})
}

func TestPurchaseUSDOnCLPDebitIsEstimated(t *testing.T) {
	tx := purchase(t, checking, 2000, usd)
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: -18950, BaseAmount: -18950, IsEstimated: true,
			OriginalAmount: ptr[int64](-2000), OriginalCommodityID: ptr(usd.ID)},
		{AccountID: groceries.ID, Amount: 18950, BaseAmount: 18950},
	})
}

func TestPurchaseErrors(t *testing.T) {
	_, err := BuildPurchase(context.Background(), testRates(), clp, PurchaseInput{
		Date: mon, Paying: checking, PayingCommodity: clp, Category: groceries, Amount: 0, Currency: clp,
	})
	if err == nil {
		t.Error("zero amount: want error")
	}
	_, err = BuildPurchase(context.Background(), testRates(), clp, PurchaseInput{
		Date: Date(2026, 1, 1), Paying: cardUSD, PayingCommodity: usd, Category: groceries, Amount: 100, Currency: usd,
	})
	if !errors.Is(err, ErrMissingRate) {
		t.Errorf("no USD rate yet: err = %v, want ErrMissingRate", err)
	}
}

// --- card payments ----------------------------------------------------------

func cardPayment(t *testing.T, part Account, balance, carrying, paid, basePaid int64) (*Transaction, error) {
	t.Helper()
	return BuildCardPayment(clp, CardPaymentInput{
		Date: mon, Checking: checking, CardPart: part, CardCommodity: commodities[part.CommodityID],
		Balance: balance, Carrying: carrying, Paid: paid, BasePaid: basePaid, FX: fxCosts,
	})
}

func TestCardPaymentUSDFullWithFXCost(t *testing.T) {
	// Owed 50.00 USD carried at 47.450 CLP (20 @ 947.5 + 30 @ 950); paid with 48.000 CLP.
	tx, err := cardPayment(t, cardUSD, -5000, -47450, 5000, 48000)
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: -48000, BaseAmount: -48000},
		{AccountID: cardUSD.ID, Amount: 5000, BaseAmount: 47450},
		{AccountID: fxCosts.ID, Amount: 550, BaseAmount: 550},
	})
}

func TestCardPaymentUSDPartialWithFXGain(t *testing.T) {
	// Pay 20.00 of 50.00 USD: releases 47450 × 2000/5000 = 18980; paid 18800 → gain 180.
	tx, err := cardPayment(t, cardUSD, -5000, -47450, 2000, 18800)
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: -18800, BaseAmount: -18800},
		{AccountID: cardUSD.ID, Amount: 2000, BaseAmount: 18980},
		{AccountID: fxCosts.ID, Amount: -180, BaseAmount: -180},
	})
}

func TestCardPaymentReleaseRoundsHalfUp(t *testing.T) {
	// 10001 × 1000 / 3000 = 3333.67 → 3334.
	tx, err := cardPayment(t, cardUSD, -3000, -10001, 1000, 3334)
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: -3334, BaseAmount: -3334},
		{AccountID: cardUSD.ID, Amount: 1000, BaseAmount: 3334},
	})
}

func TestCardPaymentCLPHasNoFX(t *testing.T) {
	tx, err := cardPayment(t, cardCLP, -100000, -100000, 100000, 100000)
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: -100000, BaseAmount: -100000},
		{AccountID: cardCLP.ID, Amount: 100000, BaseAmount: 100000},
	})
}

func TestCardPaymentErrors(t *testing.T) {
	cases := []struct {
		name                              string
		part                              Account
		balance, carrying, paid, basePaid int64
	}{
		{"overpay", cardUSD, -5000, -47450, 5001, 48000},
		{"nothing owed", cardUSD, 0, 0, 100, 100},
		{"CLP part with different amounts", cardCLP, -1000, -1000, 1000, 999},
		{"zero payment", cardUSD, -5000, -47450, 0, 0},
		{"not a liability", checking, -5000, -5000, 100, 100},
	}
	for _, c := range cases {
		if _, err := cardPayment(t, c.part, c.balance, c.carrying, c.paid, c.basePaid); err == nil {
			t.Errorf("%s: want error", c.name)
		}
	}
}

// --- invariants -------------------------------------------------------------

func TestValidate(t *testing.T) {
	ok := func() *Transaction {
		return &Transaction{Date: mon, Status: StatusPending, Postings: []Posting{
			{AccountID: checking.ID, Amount: -100, BaseAmount: -100},
			{AccountID: groceries.ID, Amount: 100, BaseAmount: 100},
		}}
	}
	if err := Validate(ok(), allAccounts, clp); err != nil {
		t.Fatalf("valid transaction rejected: %v", err)
	}
	cases := map[string]func(*Transaction){
		"unbalanced":        func(tx *Transaction) { tx.Postings[1].Amount, tx.Postings[1].BaseAmount = 99, 99 },
		"one posting":       func(tx *Transaction) { tx.Postings = tx.Postings[:1] },
		"placeholder":       func(tx *Transaction) { tx.Postings[0].AccountID = cardGroup.ID },
		"unknown account":   func(tx *Transaction) { tx.Postings[0].AccountID = 999 },
		"CLP base mismatch": func(tx *Transaction) { tx.Postings[0].Amount = -101 },
		"category not CLP":  func(tx *Transaction) { tx.Postings[1].AccountID = usdIncome.ID },
		"no date":           func(tx *Transaction) { tx.Date = time.Time{} },
		"bad status":        func(tx *Transaction) { tx.Status = "done" },
		"original half set": func(tx *Transaction) { tx.Postings[0].OriginalAmount = ptr[int64](-1) },
		"original same curr": func(tx *Transaction) {
			tx.Postings[0].OriginalAmount, tx.Postings[0].OriginalCommodityID = ptr[int64](-1), ptr(clp.ID)
		},
	}
	for name, mutate := range cases {
		tx := ok()
		mutate(tx)
		var ve *ValidationError
		if err := Validate(tx, allAccounts, clp); !errors.As(err, &ve) {
			t.Errorf("%s: err = %v, want ValidationError", name, err)
		}
	}
}

// --- service ----------------------------------------------------------------

type memStore struct {
	txs    map[int64]*Transaction
	nextID int64
}

func newMemStore() *memStore { return &memStore{txs: map[int64]*Transaction{}} }

func (m *memStore) Accounts(_ context.Context, ids []int64) (map[int64]Account, error) {
	out := map[int64]Account{}
	for _, id := range ids {
		if a, ok := allAccounts[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

func (m *memStore) Commodity(_ context.Context, id int64) (Commodity, error) {
	c, ok := commodities[id]
	if !ok {
		return Commodity{}, ErrNotFound
	}
	return c, nil
}

func (m *memStore) AccountTotals(_ context.Context, id int64, asOf time.Time) (int64, int64, error) {
	var bal, carry int64
	for _, tx := range m.txs {
		if tx.Date.After(asOf) {
			continue
		}
		for _, p := range tx.Postings {
			if p.AccountID == id {
				bal += p.Amount
				carry += p.BaseAmount
			}
		}
	}
	return bal, carry, nil
}

func (m *memStore) InsertTransaction(_ context.Context, tx *Transaction) (int64, error) {
	m.nextID++
	c := *tx
	m.txs[m.nextID] = &c
	return m.nextID, nil
}

func (m *memStore) ReplaceTransaction(_ context.Context, tx *Transaction) error {
	if _, ok := m.txs[tx.ID]; !ok {
		return ErrNotFound
	}
	c := *tx
	m.txs[tx.ID] = &c
	return nil
}

func (m *memStore) DeleteTransaction(_ context.Context, id int64) error {
	if _, ok := m.txs[id]; !ok {
		return ErrNotFound
	}
	delete(m.txs, id)
	return nil
}

func TestServicePurchasesThenCardPayment(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	bus := events.NewBus()
	var created []int64
	bus.Subscribe(events.TransactionCreated, func(_ context.Context, e events.Event) { created = append(created, e.Subject) })
	svc := NewService(store, testPrices(), clp, bus)

	// 30.00 USD on Friday at 950 and 20.00 USD on Monday at 947.5.
	for _, p := range []struct {
		date   time.Time
		amount int64
	}{{fri, 3000}, {mon, 2000}} {
		if _, err := svc.Purchase(ctx, PurchaseRequest{Date: p.date, PayingAccountID: cardUSD.ID, CategoryAccountID: groceries.ID, Amount: p.amount}); err != nil {
			t.Fatal(err)
		}
	}
	bal, carry, _ := store.AccountTotals(ctx, cardUSD.ID, mon)
	if bal != -5000 || carry != -47450 {
		t.Fatalf("card USD totals = %d / %d, want -5000 / -47450", bal, carry)
	}

	tx, err := svc.CardPayment(ctx, CardPaymentRequest{
		Date: mon, CheckingAccountID: checking.ID, CardPartAccountID: cardUSD.ID, FXAccountID: fxCosts.ID,
		Paid: 5000, BasePaid: 48000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := tx.Postings[len(tx.Postings)-1]; got.AccountID != fxCosts.ID || got.Amount != 550 {
		t.Errorf("FX posting = %+v, want 550 to FX costs", got)
	}
	bal, carry, _ = store.AccountTotals(ctx, cardUSD.ID, mon)
	if bal != 0 || carry != 0 {
		t.Errorf("after full payment card USD totals = %d / %d, want 0 / 0", bal, carry)
	}
	if len(created) != 3 {
		t.Errorf("transaction.created fired %d times, want 3", len(created))
	}
}

func TestServiceRejectsInvalid(t *testing.T) {
	svc := NewService(newMemStore(), testPrices(), clp, nil)
	_, err := svc.Create(context.Background(), &Transaction{Date: mon, Status: StatusPending, Postings: []Posting{
		{AccountID: checking.ID, Amount: -100, BaseAmount: -100},
		{AccountID: groceries.ID, Amount: 90, BaseAmount: 90},
	}})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Errorf("unbalanced create: err = %v, want ValidationError", err)
	}
	if _, err := svc.Purchase(context.Background(), PurchaseRequest{Date: mon, PayingAccountID: checking.ID, CategoryAccountID: cardCLP.ID, Amount: 100}); err == nil {
		t.Error("purchase into a non-category: want error")
	}
}

// --- income and transfers -----------------------------------------------------

func TestIncome(t *testing.T) {
	salary := Account{ID: 41, Name: "Salary", Type: Income, Kind: "category", CommodityID: clp.ID}
	allAccounts[salary.ID] = salary
	tx, err := BuildIncome(context.Background(), testRates(), clp, PurchaseInput{
		Date: mon, Paying: checking, PayingCommodity: clp, Category: salary, Amount: 1850000, Currency: clp,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: 1850000, BaseAmount: 1850000},
		{AccountID: salary.ID, Amount: -1850000, BaseAmount: -1850000},
	})
	// 100.00 USD paid into the CLP account: estimated at the day's rate.
	tx, err = BuildIncome(context.Background(), testRates(), clp, PurchaseInput{
		Date: mon, Paying: checking, PayingCommodity: clp, Category: salary, Amount: 10000, Currency: usd,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: 94750, BaseAmount: 94750, IsEstimated: true,
			OriginalAmount: ptr[int64](10000), OriginalCommodityID: ptr(usd.ID)},
		{AccountID: salary.ID, Amount: -94750, BaseAmount: -94750},
	})
}

func TestTransfer(t *testing.T) {
	savings := Account{ID: 11, Name: "Savings", Type: Asset, Kind: "savings", CommodityID: clp.ID}
	usdAcct := Account{ID: 12, Name: "USD account", Type: Asset, Kind: "savings", CommodityID: usd.ID}
	eurAcct := Account{ID: 13, Name: "EUR account", Type: Asset, Kind: "savings", CommodityID: eur.ID}
	for _, a := range []Account{savings, usdAcct, eurAcct} {
		allAccounts[a.ID] = a
	}
	build := func(from, to Account, amount, toAmount int64) (*Transaction, error) {
		return BuildTransfer(context.Background(), testRates(), clp, TransferInput{
			Date: mon, From: from, To: to, FromCommodity: commodities[from.CommodityID], ToCommodity: commodities[to.CommodityID],
			Amount: amount, ToAmount: toAmount,
		})
	}
	cases := []struct {
		name             string
		from, to         Account
		amount, toAmount int64
		want             []Posting
	}{
		{"same currency", checking, savings, 50000, 0, []Posting{
			{AccountID: checking.ID, Amount: -50000, BaseAmount: -50000}, {AccountID: savings.ID, Amount: 50000, BaseAmount: 50000}}},
		{"CLP to USD at the day's rate", checking, usdAcct, 94750, 0, []Posting{
			{AccountID: checking.ID, Amount: -94750, BaseAmount: -94750}, {AccountID: usdAcct.ID, Amount: 10000, BaseAmount: 94750}}},
		{"CLP to USD with the bank's amount", checking, usdAcct, 96000, 10000, []Posting{
			{AccountID: checking.ID, Amount: -96000, BaseAmount: -96000}, {AccountID: usdAcct.ID, Amount: 10000, BaseAmount: 96000}}},
		{"USD to CLP with the bank's amount", usdAcct, checking, 10000, 93000, []Posting{
			{AccountID: usdAcct.ID, Amount: -10000, BaseAmount: -93000}, {AccountID: checking.ID, Amount: 93000, BaseAmount: 93000}}},
		{"USD to EUR through CLP", usdAcct, eurAcct, 10000, 0, []Posting{
			{AccountID: usdAcct.ID, Amount: -10000, BaseAmount: -94750}, {AccountID: eurAcct.ID, Amount: 8614, BaseAmount: 94750}}},
	}
	for _, c := range cases {
		tx, err := build(c.from, c.to, c.amount, c.toAmount)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		assertPostings(t, tx, c.want)
	}
	if _, err := build(checking, checking, 100, 0); err == nil {
		t.Error("transfer to the same account: want error")
	}
	if _, err := build(checking, groceries, 100, 0); err == nil {
		t.Error("transfer to a category: want error")
	}
	if _, err := build(checking, savings, 100, 90); err == nil {
		t.Error("same currency with different amounts: want error")
	}
}

func TestServiceTransferToCardIsCardPayment(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	svc := NewService(store, testPrices(), clp, nil)
	if _, err := svc.Purchase(ctx, PurchaseRequest{Date: fri, PayingAccountID: cardUSD.ID, CategoryAccountID: groceries.ID, Amount: 3000}); err != nil {
		t.Fatal(err)
	}
	// Owed 30.00 USD carried at 28.500; paying it with 29.000 CLP posts a 500 FX cost.
	tx, err := svc.Transfer(ctx, TransferRequest{Date: mon, FromAccountID: checking.ID, ToAccountID: cardUSD.ID, Amount: 29000, ToAmount: 3000, FXAccountID: fxCosts.ID})
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: -29000, BaseAmount: -29000},
		{AccountID: cardUSD.ID, Amount: 3000, BaseAmount: 28500},
		{AccountID: fxCosts.ID, Amount: 500, BaseAmount: 500},
	})
	// Nothing owed any more: a further transfer is a plain prepayment.
	tx, err = svc.Transfer(ctx, TransferRequest{Date: mon, FromAccountID: checking.ID, ToAccountID: cardUSD.ID, Amount: 9475, ToAmount: 1000, FXAccountID: fxCosts.ID})
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, tx, []Posting{
		{AccountID: checking.ID, Amount: -9475, BaseAmount: -9475},
		{AccountID: cardUSD.ID, Amount: 1000, BaseAmount: 9475},
	})
}

func TestSplitPurchase(t *testing.T) {
	ctx := context.Background()
	owedAcct := Account{ID: 50, Name: "Reimbursements owed", Type: Asset, Kind: "receivable", CommodityID: clp.ID}
	accts := map[int64]Account{owedAcct.ID: owedAcct}
	for id, a := range allAccounts {
		accts[id] = a
	}
	in := PurchaseInput{Date: fri, Paying: cardCLP, PayingCommodity: clp, Category: groceries, Amount: 40000, Currency: clp}

	tx, err := BuildSplitPurchase(ctx, testRates(), clp, in, owedAcct, 30000)
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(tx, accts, clp); err != nil {
		t.Fatal(err)
	}
	got := map[int64]int64{}
	for _, p := range tx.Postings {
		got[p.AccountID] = p.Amount
	}
	if got[cardCLP.ID] != -40000 || got[groceries.ID] != 10000 || got[owedAcct.ID] != 30000 || len(tx.Postings) != 3 {
		t.Errorf("postings = %v", got)
	}

	// Paid entirely for others: no spending posting at all.
	all, err := BuildSplitPurchase(ctx, testRates(), clp, in, owedAcct, 40000)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Postings) != 2 || all.Postings[1].AccountID != owedAcct.ID || Validate(all, accts, clp) != nil {
		t.Errorf("whole amount owed: %+v", all.Postings)
	}

	for name, owed := range map[string]int64{"more than the purchase": 40001, "nothing owed": 0} {
		if _, err := BuildSplitPurchase(ctx, testRates(), clp, in, owedAcct, owed); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, err := BuildSplitPurchase(ctx, testRates(), clp, in, cardUSD, 100); err == nil {
		t.Error("a receivable that is not a base-currency asset must be refused")
	}
}
