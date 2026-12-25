package ledger

import (
	"fmt"
	"math/big"
)

// ValidationError means a transaction breaks a ledger invariant.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return "invalid transaction: " + e.Msg }

func invalid(format string, a ...any) error {
	return &ValidationError{Msg: fmt.Sprintf(format, a...)}
}

// Validate checks every ledger invariant. accounts must hold each posting's
// account; base is the base currency (CLP).
func Validate(tx *Transaction, accounts map[int64]Account, base Commodity) error {
	if tx.Date.IsZero() {
		return invalid("date is required")
	}
	switch tx.Status {
	case StatusPending, StatusCleared, StatusReconciled:
	default:
		return invalid("unknown status %q", tx.Status)
	}
	if len(tx.Postings) < 2 {
		return invalid("needs at least 2 postings, has %d", len(tx.Postings))
	}
	sum := new(big.Int)
	for i, p := range tx.Postings {
		a, ok := accounts[p.AccountID]
		switch {
		case !ok:
			return invalid("posting %d: unknown account %d", i+1, p.AccountID)
		case a.IsPlaceholder:
			return invalid("posting %d: %q is a placeholder and takes no postings", i+1, a.Name)
		case a.CommodityID == 0:
			return invalid("posting %d: %q has no commodity", i+1, a.Name)
		case a.Type.IsCategory() && a.CommodityID != base.ID:
			return invalid("posting %d: category %q must be in %s", i+1, a.Name, base.Code)
		case a.CommodityID == base.ID && p.BaseAmount != p.Amount:
			return invalid("posting %d: %q is in %s, so base amount must equal amount", i+1, a.Name, base.Code)
		case (p.OriginalAmount == nil) != (p.OriginalCommodityID == nil):
			return invalid("posting %d: original amount and original currency go together", i+1)
		case p.OriginalCommodityID != nil && *p.OriginalCommodityID == a.CommodityID:
			return invalid("posting %d: original currency is the account's own", i+1)
		}
		sum.Add(sum, big.NewInt(p.BaseAmount))
	}
	if sum.Sign() != 0 {
		return invalid("base amounts sum to %s, not 0", sum)
	}
	return nil
}
