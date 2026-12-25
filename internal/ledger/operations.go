package ledger

import (
	"context"
	"fmt"
	"time"

	"finance/internal/money"
)

// PurchaseInput is a purchase paid from one account into one category.
type PurchaseInput struct {
	Date            time.Time
	Paying          Account
	PayingCommodity Commodity
	Category        Account
	Amount          int64     // positive, minor units of Currency
	Currency        Commodity // what the purchase was priced in
	PayeeID         *int64
	Description     string
	Notes           string
}

// BuildPurchase builds the balanced transaction for a purchase:
//
//   - Currency is the account's: the paying posting is exactly −Amount and its
//     base is the base-currency value at that day's rate.
//   - Currency differs (EUR on the USD card, USD on a CLP debit): the paying
//     posting is the converted amount, the original amount and currency are
//     kept, and it is marked estimated until the statement arrives.
//
// The category posting is the paying posting's base with the opposite sign.
func BuildPurchase(ctx context.Context, rates Rates, base Commodity, in PurchaseInput) (*Transaction, error) {
	return buildCategorized(ctx, rates, base, in, -1)
}

// BuildIncome is the mirror of BuildPurchase: money arrives in the account
// (in.Paying) from an income category, with the same currency rules.
func BuildIncome(ctx context.Context, rates Rates, base Commodity, in PurchaseInput) (*Transaction, error) {
	return buildCategorized(ctx, rates, base, in, 1)
}

// buildCategorized moves money between one real account and one category.
// sign is -1 when the account pays (purchase) and +1 when it receives (income).
func buildCategorized(ctx context.Context, rates Rates, base Commodity, in PurchaseInput, sign int64) (*Transaction, error) {
	if in.Amount <= 0 {
		return nil, invalid("amount must be positive")
	}
	if in.Paying.CommodityID != in.PayingCommodity.ID {
		return nil, fmt.Errorf("paying commodity %d does not match account %q", in.PayingCommodity.ID, in.Paying.Name)
	}
	pay := Posting{AccountID: in.Paying.ID}
	payAmount := in.Amount
	if in.Currency.ID != in.PayingCommodity.ID {
		v, err := rates.Convert(ctx, in.Amount, in.Currency, in.PayingCommodity, in.Date)
		if err != nil {
			return nil, err
		}
		payAmount = v
		orig, origID := sign*in.Amount, in.Currency.ID
		pay.OriginalAmount, pay.OriginalCommodityID, pay.IsEstimated = &orig, &origID, true
	}
	baseValue, err := rates.Convert(ctx, payAmount, in.PayingCommodity, base, in.Date)
	if err != nil {
		return nil, err
	}
	pay.Amount, pay.BaseAmount = sign*payAmount, sign*baseValue
	return &Transaction{
		Date:        in.Date,
		PayeeID:     in.PayeeID,
		Description: in.Description,
		Notes:       in.Notes,
		Status:      StatusPending,
		Postings: []Posting{
			pay,
			{AccountID: in.Category.ID, Amount: -sign * baseValue, BaseAmount: -sign * baseValue},
		},
	}, nil
}

// BuildSplitPurchase is a purchase shared with other people: only your share
// is spending, and owed (base-currency minor units, the others' total) goes to
// the receivable account until they pay it back. When owed is the whole
// amount the category posting is left out.
func BuildSplitPurchase(ctx context.Context, rates Rates, base Commodity, in PurchaseInput, receivable Account, owed int64) (*Transaction, error) {
	switch {
	case owed <= 0:
		return nil, invalid("a split needs an amount owed by others")
	case receivable.CommodityID != base.ID || receivable.Type != Asset:
		return nil, fmt.Errorf("receivable %q must be an asset in %s", receivable.Name, base.Code)
	}
	tx, err := BuildPurchase(ctx, rates, base, in)
	if err != nil {
		return nil, err
	}
	total := tx.Postings[1].BaseAmount
	if owed > total {
		return nil, invalid("others owe %d but the purchase is %d", owed, total)
	}
	owedPosting := Posting{AccountID: receivable.ID, Amount: owed, BaseAmount: owed}
	if owed == total {
		tx.Postings = []Posting{tx.Postings[0], owedPosting}
		return tx, nil
	}
	tx.Postings[1].Amount, tx.Postings[1].BaseAmount = total-owed, total-owed
	tx.Postings = append(tx.Postings, owedPosting)
	return tx, nil
}

// TransferInput moves money between two real accounts.
type TransferInput struct {
	Date          time.Time
	From, To      Account
	FromCommodity Commodity
	ToCommodity   Commodity
	Amount        int64 // positive, leaving From, in From's currency
	ToAmount      int64 // arriving in To's currency; 0 = same amount, or converted at the day's rate
	PayeeID       *int64
	Description   string
	Notes         string
}

// BuildTransfer builds a two-posting transfer. Both postings carry the same
// base value so the transaction balances: the amount itself when either
// side is in the base currency, else From's amount at the day's rate.
func BuildTransfer(ctx context.Context, rates Rates, base Commodity, in TransferInput) (*Transaction, error) {
	switch {
	case in.Amount <= 0 || in.ToAmount < 0:
		return nil, invalid("transfer amount must be positive")
	case in.From.ID == in.To.ID:
		return nil, invalid("a transfer needs two different accounts")
	case in.From.Type.IsCategory() || in.To.Type.IsCategory():
		return nil, invalid("a transfer goes between accounts, not categories")
	case in.From.CommodityID != in.FromCommodity.ID || in.To.CommodityID != in.ToCommodity.ID:
		return nil, fmt.Errorf("transfer commodities do not match the accounts")
	}
	toAmount := in.ToAmount
	if in.FromCommodity.ID == in.ToCommodity.ID {
		if toAmount != 0 && toAmount != in.Amount {
			return nil, invalid("both accounts are in %s, so the amounts must match", in.FromCommodity.Code)
		}
		toAmount = in.Amount
	} else if toAmount == 0 {
		v, err := rates.Convert(ctx, in.Amount, in.FromCommodity, in.ToCommodity, in.Date)
		if err != nil {
			return nil, err
		}
		toAmount = v
	}
	var baseValue int64
	switch {
	case in.FromCommodity.ID == base.ID:
		baseValue = in.Amount
	case in.ToCommodity.ID == base.ID:
		baseValue = toAmount
	default:
		v, err := rates.Convert(ctx, in.Amount, in.FromCommodity, base, in.Date)
		if err != nil {
			return nil, err
		}
		baseValue = v
	}
	return &Transaction{
		Date: in.Date, PayeeID: in.PayeeID, Description: in.Description, Notes: in.Notes, Status: StatusPending,
		Postings: []Posting{
			{AccountID: in.From.ID, Amount: -in.Amount, BaseAmount: -baseValue},
			{AccountID: in.To.ID, Amount: toAmount, BaseAmount: baseValue},
		},
	}, nil
}

// CardPaymentInput pays one card part (the CLP or the USD part) from a
// checking account in the base currency.
type CardPaymentInput struct {
	Date          time.Time
	Checking      Account
	CardPart      Account
	CardCommodity Commodity
	Balance       int64 // card part's balance before payment (sum of amount, negative when owed)
	Carrying      int64 // card part's carrying value (sum of base_amount)
	Paid          int64 // positive, minor units of the card part's currency
	BasePaid      int64 // positive, base-currency minor units leaving checking
	FX            Account
	Description   string
}

// BuildCardPayment builds a card payment: checking −BasePaid; card part +Paid
// with base = its proportional share of the carrying value; the difference
// goes to FX costs (positive = cost, negative = gain), omitted when 0.
func BuildCardPayment(base Commodity, in CardPaymentInput) (*Transaction, error) {
	switch {
	case in.Paid <= 0 || in.BasePaid <= 0:
		return nil, invalid("payment amounts must be positive")
	case in.Checking.CommodityID != base.ID:
		return nil, invalid("card payments come from a %s account", base.Code)
	case in.CardPart.Type != Liability:
		return nil, invalid("%q is not a liability", in.CardPart.Name)
	case in.CardPart.CommodityID != in.CardCommodity.ID:
		return nil, fmt.Errorf("card commodity %d does not match account %q", in.CardCommodity.ID, in.CardPart.Name)
	case in.Balance >= 0:
		return nil, invalid("%q has nothing owed", in.CardPart.Name)
	case in.Paid > -in.Balance:
		return nil, invalid("paying %s but only %s is owed",
			money.Format(in.Paid, in.CardCommodity.Decimals), money.Format(-in.Balance, in.CardCommodity.Decimals))
	case in.CardCommodity.ID == base.ID && in.Paid != in.BasePaid:
		return nil, invalid("a %s card part is paid with the same amount", base.Code)
	}
	released, err := money.MulDiv(abs(in.Carrying), in.Paid, -in.Balance)
	if err != nil {
		return nil, err
	}
	postings := []Posting{
		{AccountID: in.Checking.ID, Amount: -in.BasePaid, BaseAmount: -in.BasePaid},
		{AccountID: in.CardPart.ID, Amount: in.Paid, BaseAmount: released},
	}
	if fx := in.BasePaid - released; fx != 0 {
		postings = append(postings, Posting{AccountID: in.FX.ID, Amount: fx, BaseAmount: fx})
	}
	return &Transaction{Date: in.Date, Description: in.Description, Status: StatusPending, Postings: postings}, nil
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
