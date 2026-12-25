package ledger

import (
	"context"
	"errors"
	"time"

	"finance/internal/events"
)

// ErrNotFound is returned when a transaction does not exist.
var ErrNotFound = errors.New("not found")

// Store is the persistence the core service needs.
type Store interface {
	Accounts(ctx context.Context, ids []int64) (map[int64]Account, error)
	Commodity(ctx context.Context, id int64) (Commodity, error)
	// AccountTotals returns sum(amount) and sum(base_amount) up to and including asOf.
	AccountTotals(ctx context.Context, accountID int64, asOf time.Time) (balance, carrying int64, err error)
	InsertTransaction(ctx context.Context, tx *Transaction) (int64, error)
	ReplaceTransaction(ctx context.Context, tx *Transaction) error
	DeleteTransaction(ctx context.Context, id int64) error
}

// Service is the single write path for the ledger. It validates every
// invariant before writing and emits events after.
type Service struct {
	store Store
	rates Rates
	base  Commodity
	bus   *events.Bus
}

func NewService(store Store, prices PriceSource, base Commodity, bus *events.Bus) *Service {
	return &Service{store: store, rates: Rates{Prices: prices, BaseID: base.ID}, base: base, bus: bus}
}

func (s *Service) Base() Commodity { return s.base }
func (s *Service) Rates() Rates    { return s.rates }

func (s *Service) validate(ctx context.Context, tx *Transaction) error {
	ids := make([]int64, 0, len(tx.Postings))
	for _, p := range tx.Postings {
		ids = append(ids, p.AccountID)
	}
	accounts, err := s.store.Accounts(ctx, ids)
	if err != nil {
		return err
	}
	return Validate(tx, accounts, s.base)
}

func (s *Service) Create(ctx context.Context, tx *Transaction) (int64, error) {
	if err := s.validate(ctx, tx); err != nil {
		return 0, err
	}
	id, err := s.store.InsertTransaction(ctx, tx)
	if err != nil {
		return 0, err
	}
	tx.ID = id
	s.bus.Publish(ctx, events.Event{Name: events.TransactionCreated, Subject: id})
	return id, nil
}

func (s *Service) Update(ctx context.Context, tx *Transaction) error {
	if err := s.validate(ctx, tx); err != nil {
		return err
	}
	if err := s.store.ReplaceTransaction(ctx, tx); err != nil {
		return err
	}
	s.bus.Publish(ctx, events.Event{Name: events.TransactionUpdated, Subject: tx.ID})
	return nil
}

func (s *Service) Delete(ctx context.Context, id int64) error {
	if err := s.store.DeleteTransaction(ctx, id); err != nil {
		return err
	}
	s.bus.Publish(ctx, events.Event{Name: events.TransactionDeleted, Subject: id})
	return nil
}

// PurchaseRequest names accounts by id. CurrencyID 0 means the paying
// account's own currency.
type PurchaseRequest struct {
	Date              time.Time
	PayingAccountID   int64
	CategoryAccountID int64
	Amount            int64
	CurrencyID        int64
	PayeeID           *int64
	Description       string
	Notes             string
}

// Purchase records spending from an account into a category.
func (s *Service) Purchase(ctx context.Context, req PurchaseRequest) (*Transaction, error) {
	return s.categorized(ctx, req, BuildPurchase)
}

// Income records money arriving in an account (PayingAccountID) from a category.
func (s *Service) Income(ctx context.Context, req PurchaseRequest) (*Transaction, error) {
	return s.categorized(ctx, req, BuildIncome)
}

// SplitPurchase records a purchase shared with others: owed (base currency)
// goes to the receivable account and only the rest is spending.
func (s *Service) SplitPurchase(ctx context.Context, req PurchaseRequest, receivableID, owed int64) (*Transaction, error) {
	accts, err := s.store.Accounts(ctx, []int64{receivableID})
	if err != nil {
		return nil, err
	}
	receivable, ok := accts[receivableID]
	if !ok {
		return nil, invalid("unknown receivable account")
	}
	return s.categorized(ctx, req, func(ctx context.Context, r Rates, b Commodity, in PurchaseInput) (*Transaction, error) {
		return BuildSplitPurchase(ctx, r, b, in, receivable, owed)
	})
}

type categorizedBuilder func(context.Context, Rates, Commodity, PurchaseInput) (*Transaction, error)

func (s *Service) categorized(ctx context.Context, req PurchaseRequest, build categorizedBuilder) (*Transaction, error) {
	accts, err := s.store.Accounts(ctx, []int64{req.PayingAccountID, req.CategoryAccountID})
	if err != nil {
		return nil, err
	}
	paying, ok1 := accts[req.PayingAccountID]
	category, ok2 := accts[req.CategoryAccountID]
	if !ok1 || !ok2 {
		return nil, invalid("unknown account")
	}
	if !category.Type.IsCategory() {
		return nil, invalid("%q is not a category", category.Name)
	}
	payingCommodity, err := s.store.Commodity(ctx, paying.CommodityID)
	if err != nil {
		return nil, err
	}
	currency := payingCommodity
	if req.CurrencyID != 0 && req.CurrencyID != payingCommodity.ID {
		if currency, err = s.store.Commodity(ctx, req.CurrencyID); err != nil {
			return nil, err
		}
	}
	if paying.Type.IsCategory() {
		return nil, invalid("%q is a category, not an account", paying.Name)
	}
	tx, err := build(ctx, s.rates, s.base, PurchaseInput{
		Date: req.Date, Paying: paying, PayingCommodity: payingCommodity, Category: category,
		Amount: req.Amount, Currency: currency, PayeeID: req.PayeeID, Description: req.Description, Notes: req.Notes,
	})
	if err != nil {
		return nil, err
	}
	if _, err := s.Create(ctx, tx); err != nil {
		return nil, err
	}
	return tx, nil
}

type CardPaymentRequest struct {
	Date              time.Time
	CheckingAccountID int64
	CardPartAccountID int64
	FXAccountID       int64
	Paid              int64
	BasePaid          int64
	Description       string
}

func (s *Service) CardPayment(ctx context.Context, req CardPaymentRequest) (*Transaction, error) {
	accts, err := s.store.Accounts(ctx, []int64{req.CheckingAccountID, req.CardPartAccountID, req.FXAccountID})
	if err != nil {
		return nil, err
	}
	checking, ok1 := accts[req.CheckingAccountID]
	card, ok2 := accts[req.CardPartAccountID]
	fx, ok3 := accts[req.FXAccountID]
	if !ok1 || !ok2 || !ok3 {
		return nil, invalid("unknown account")
	}
	cardCommodity, err := s.store.Commodity(ctx, card.CommodityID)
	if err != nil {
		return nil, err
	}
	balance, carrying, err := s.store.AccountTotals(ctx, card.ID, req.Date)
	if err != nil {
		return nil, err
	}
	tx, err := BuildCardPayment(s.base, CardPaymentInput{
		Date: req.Date, Checking: checking, CardPart: card, CardCommodity: cardCommodity,
		Balance: balance, Carrying: carrying, Paid: req.Paid, BasePaid: req.BasePaid, FX: fx,
		Description: req.Description,
	})
	if err != nil {
		return nil, err
	}
	if _, err := s.Create(ctx, tx); err != nil {
		return nil, err
	}
	return tx, nil
}

type TransferRequest struct {
	Date          time.Time
	FromAccountID int64
	ToAccountID   int64
	Amount        int64 // leaving From, in its currency
	ToAmount      int64 // arriving in To's currency; 0 = same or converted
	FXAccountID   int64 // where a card payment's exchange difference goes
	PayeeID       *int64
	Description   string
	Notes         string
}

// Transfer moves money between two accounts. Paying a credit card that has
// a balance owed, from a base-currency account, is recorded as a card
// payment so the card's carrying value and the exchange difference stay right.
func (s *Service) Transfer(ctx context.Context, req TransferRequest) (*Transaction, error) {
	accts, err := s.store.Accounts(ctx, []int64{req.FromAccountID, req.ToAccountID})
	if err != nil {
		return nil, err
	}
	from, ok1 := accts[req.FromAccountID]
	to, ok2 := accts[req.ToAccountID]
	if !ok1 || !ok2 {
		return nil, invalid("unknown account")
	}
	fromC, err := s.store.Commodity(ctx, from.CommodityID)
	if err != nil {
		return nil, err
	}
	toC, err := s.store.Commodity(ctx, to.CommodityID)
	if err != nil {
		return nil, err
	}
	if to.Type == Liability && to.Kind == "credit_card" && fromC.ID == s.base.ID && req.FXAccountID != 0 {
		paid := req.ToAmount
		if paid == 0 {
			if paid, err = s.rates.Convert(ctx, req.Amount, fromC, toC, req.Date); err != nil {
				return nil, err
			}
		}
		balance, _, err := s.store.AccountTotals(ctx, to.ID, req.Date)
		if err != nil {
			return nil, err
		}
		if balance < 0 && paid <= -balance {
			tx, err := s.CardPayment(ctx, CardPaymentRequest{
				Date: req.Date, CheckingAccountID: from.ID, CardPartAccountID: to.ID, FXAccountID: req.FXAccountID,
				Paid: paid, BasePaid: req.Amount, Description: req.Description,
			})
			return tx, err
		}
	}
	tx, err := BuildTransfer(ctx, s.rates, s.base, TransferInput{
		Date: req.Date, From: from, To: to, FromCommodity: fromC, ToCommodity: toC,
		Amount: req.Amount, ToAmount: req.ToAmount, PayeeID: req.PayeeID, Description: req.Description, Notes: req.Notes,
	})
	if err != nil {
		return nil, err
	}
	if _, err := s.Create(ctx, tx); err != nil {
		return nil, err
	}
	return tx, nil
}
