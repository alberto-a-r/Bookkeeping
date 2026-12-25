// Package ledger is the double-entry core: types, invariants, rate lookup and
// the operations every ledger write goes through.
package ledger

import "time"

type AccountType string

const (
	Asset     AccountType = "asset"
	Liability AccountType = "liability"
	Income    AccountType = "income"
	Expense   AccountType = "expense"
	Equity    AccountType = "equity"
)

// IsCategory reports whether accounts of this type are budget categories.
func (t AccountType) IsCategory() bool { return t == Income || t == Expense }

// CreditNormal reports whether balances of this type are normally negative
// (credits); the UI flips their sign for display.
func (t AccountType) CreditNormal() bool { return t == Liability || t == Income || t == Equity }

type Status string

const (
	StatusPending    Status = "pending"
	StatusCleared    Status = "cleared"
	StatusReconciled Status = "reconciled"
)

type Commodity struct {
	ID       int64
	Code     string
	Name     string
	Decimals int
}

type Account struct {
	ID            int64
	ParentID      *int64
	Name          string
	Type          AccountType
	Kind          string
	CommodityID   int64 // 0 when the account has none (placeholders only)
	IsPlaceholder bool
	Archived      bool
}

// Posting amounts are minor units. Amount is in the account's commodity;
// BaseAmount is the same value in the base currency. Positive = debit.
type Posting struct {
	ID                  int64
	AccountID           int64
	Amount              int64
	BaseAmount          int64
	OriginalAmount      *int64
	OriginalCommodityID *int64
	IsEstimated         bool
	Memo                string
}

type Transaction struct {
	ID          int64
	Date        time.Time // a calendar date, midnight UTC
	PayeeID     *int64
	Description string
	Notes       string
	Status      Status
	ImportHash  *string
	Postings    []Posting
}

// Date returns the calendar date y-m-d as midnight UTC.
func Date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
