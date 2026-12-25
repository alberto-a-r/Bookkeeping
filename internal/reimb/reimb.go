// Package reimb records shared expenses and the money people pay back.
//
// A shared expense posts only your share to its category; what others owe
// goes to the "Reimbursements owed" asset account. A repayment moves money
// from that account into a real one, and a forgiven remainder moves it back
// to the expense's category. The shares themselves live in
// reimbursement_share, and every transaction that settles one is recorded in
// reimbursement_payment.
package reimb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"finance/internal/ledger"
	"finance/internal/store"
)

// Error is a mistake in what was asked, safe to show to the user.
type Error struct {
	Code string // translation key suffix: err.reimb.<code>
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func fail(code, format string, a ...any) error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, a...)}
}

const settingAccount = "reimbursements_account_id"

type Service struct {
	st  *store.Store
	svc *ledger.Service
}

func New(st *store.Store, svc *ledger.Service) *Service { return &Service{st: st, svc: svc} }

// AccountID is the "Reimbursements owed" account.
func (s *Service) AccountID(ctx context.Context) (int64, error) {
	id, err := s.st.SettingInt(ctx, settingAccount)
	if err != nil {
		return 0, fmt.Errorf("reimbursements account: %w", err)
	}
	return id, nil
}

// Share is one person's part of a shared expense: a known contact, or a name
// to find or add.
type Share struct {
	ContactID int64
	Name      string
	Amount    int64 // base currency minor units
}

// SplitPurchase records a purchase shared with others. Only the part not in
// shares counts as spending.
func (s *Service) SplitPurchase(ctx context.Context, req ledger.PurchaseRequest, shares []Share) (*ledger.Transaction, error) {
	if len(shares) == 0 {
		return nil, fail("nopeople", "a split needs at least one other person")
	}
	recv, err := s.AccountID(ctx)
	if err != nil {
		return nil, err
	}
	var owed int64
	seen := map[int64]bool{}
	resolved := make([]store.NewShare, 0, len(shares))
	for _, sh := range shares {
		if sh.Amount <= 0 {
			return nil, fail("shareamount", "each person's share must be more than zero")
		}
		id := sh.ContactID
		if id == 0 {
			if strings.TrimSpace(sh.Name) == "" {
				return nil, fail("noname", "every person needs a name")
			}
			if id, err = s.st.ContactID(ctx, sh.Name); err != nil {
				return nil, err
			}
		}
		if seen[id] {
			return nil, fail("twice", "the same person is listed twice")
		}
		seen[id] = true
		owed += sh.Amount
		resolved = append(resolved, store.NewShare{ContactID: id, Amount: sh.Amount})
	}
	tx, err := s.svc.SplitPurchase(ctx, req, recv, owed)
	if err != nil {
		return nil, err
	}
	name := req.Description
	if _, err := s.st.CreateReimbursement(ctx, tx.ID, req.CategoryAccountID, name, resolved); err != nil {
		_ = s.svc.Delete(ctx, tx.ID)
		return nil, err
	}
	return tx, nil
}

// allocate spreads amount over a person's open shares. Given allocations are
// checked; with none, the oldest shares are settled first.
func (s *Service) allocate(ctx context.Context, contactID, amount int64, given []store.Allocation) ([]store.Allocation, error) {
	if amount <= 0 {
		return nil, fail("amount", "the amount must be more than zero")
	}
	open, err := s.st.Shares(ctx, store.ShareFilter{ContactID: contactID, OpenOnly: true})
	if err != nil {
		return nil, err
	}
	remaining := map[int64]int64{}
	var total int64
	for _, sh := range open {
		remaining[sh.ID] = sh.Remaining()
		total += sh.Remaining()
	}
	if total == 0 {
		return nil, fail("nothingowed", "this person owes nothing")
	}
	if amount > total {
		return nil, fail("toomuch", "the payment is more than the %d still owed", total)
	}
	if len(given) > 0 {
		var sum int64
		for _, a := range given {
			left, ok := remaining[a.ShareID]
			switch {
			case !ok:
				return nil, fail("notopen", "that item is not open for this person")
			case a.Amount <= 0 || a.Amount > left:
				return nil, fail("allocamount", "an item gets more than is owed on it")
			}
			remaining[a.ShareID] -= a.Amount
			sum += a.Amount
		}
		if sum != amount {
			return nil, fail("allocsum", "the items add up to %d, not %d", sum, amount)
		}
		return given, nil
	}
	var out []store.Allocation
	left := amount
	for _, sh := range open {
		if left == 0 {
			break
		}
		take := min(sh.Remaining(), left)
		out = append(out, store.Allocation{ShareID: sh.ID, Amount: take})
		left -= take
	}
	return out, nil
}

// Repayment is money a person paid you back.
type Repayment struct {
	ContactID   int64
	AccountID   int64 // where the money arrived
	Amount      int64 // base currency minor units
	Date        time.Time
	Description string
	Allocations []store.Allocation // empty: oldest first
}

// RecordRepayment records a new repayment and applies it to open shares.
func (s *Service) RecordRepayment(ctx context.Context, r Repayment) (*ledger.Transaction, error) {
	allocs, err := s.allocate(ctx, r.ContactID, r.Amount, r.Allocations)
	if err != nil {
		return nil, err
	}
	recv, err := s.AccountID(ctx)
	if err != nil {
		return nil, err
	}
	if r.AccountID == recv {
		return nil, fail("account", "pick the account the money arrived in")
	}
	payee, err := s.payee(ctx, r.ContactID)
	if err != nil {
		return nil, err
	}
	tx, err := s.svc.Transfer(ctx, ledger.TransferRequest{
		Date: r.Date, FromAccountID: recv, ToAccountID: r.AccountID, Amount: r.Amount,
		PayeeID: payee, Description: r.Description,
	})
	if err != nil {
		return nil, err
	}
	if err := s.st.AddReimbursementPayments(ctx, tx.ID, "repayment", allocs); err != nil {
		_ = s.svc.Delete(ctx, tx.ID)
		return nil, err
	}
	return tx, nil
}

func (s *Service) payee(ctx context.Context, contactID int64) (*int64, error) {
	cs, err := s.st.Contacts(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		if c.ID == contactID {
			return s.st.PayeeID(ctx, c.Name)
		}
	}
	return nil, fail("noperson", "that person does not exist")
}

// LinkIncome turns money already recorded as income into a repayment: its
// income posting moves to "Reimbursements owed" and it settles open shares.
func (s *Service) LinkIncome(ctx context.Context, txID, contactID int64, given []store.Allocation) error {
	linked, err := s.st.IsReimbursementPayment(ctx, txID)
	if err != nil {
		return err
	}
	if linked {
		return fail("linked", "this transaction is already linked to a reimbursement")
	}
	tx, err := s.st.Transaction(ctx, txID)
	if err != nil {
		return err
	}
	ids := make([]int64, 0, len(tx.Postings))
	for _, p := range tx.Postings {
		ids = append(ids, p.AccountID)
	}
	accts, err := s.st.Accounts(ctx, ids)
	if err != nil {
		return err
	}
	at := -1
	for i, p := range tx.Postings {
		if accts[p.AccountID].Type == ledger.Income {
			if at >= 0 {
				return fail("notincome", "only money from a single income category can be linked")
			}
			at = i
		}
	}
	if at < 0 || tx.Postings[at].BaseAmount >= 0 {
		return fail("notincome", "only money that came in can be linked")
	}
	amount := -tx.Postings[at].BaseAmount
	allocs, err := s.allocate(ctx, contactID, amount, given)
	if err != nil {
		return err
	}
	recv, err := s.AccountID(ctx)
	if err != nil {
		return err
	}
	before := tx.Postings[at].AccountID
	tx.Postings[at].AccountID = recv
	if err := s.svc.Update(ctx, tx); err != nil {
		return err
	}
	if err := s.st.AddReimbursementPayments(ctx, txID, "repayment", allocs); err != nil {
		tx.Postings[at].AccountID = before
		_ = s.svc.Update(ctx, tx)
		return err
	}
	return nil
}

// Forgive writes off what is left of a share: it moves from "Reimbursements
// owed" back to the expense's category, so it counts as your spending.
func (s *Service) Forgive(ctx context.Context, shareID int64, date time.Time) (*ledger.Transaction, error) {
	shares, err := s.st.Shares(ctx, store.ShareFilter{ShareIDs: []int64{shareID}})
	if err != nil {
		return nil, err
	}
	if len(shares) == 0 {
		return nil, ledger.ErrNotFound
	}
	sh := shares[0]
	left := sh.Remaining()
	if left <= 0 {
		return nil, fail("settled", "nothing is left to forgive")
	}
	if sh.CategoryID == 0 {
		return nil, errors.New("shared expense has no category")
	}
	recv, err := s.AccountID(ctx)
	if err != nil {
		return nil, err
	}
	payee, err := s.st.PayeeID(ctx, sh.Name)
	if err != nil {
		return nil, err
	}
	tx, err := s.svc.Purchase(ctx, ledger.PurchaseRequest{
		Date: date, PayingAccountID: recv, CategoryAccountID: sh.CategoryID, Amount: left,
		PayeeID: payee, Description: sh.Title,
	})
	if err != nil {
		return nil, err
	}
	if err := s.st.AddReimbursementPayments(ctx, tx.ID, "forgiven", []store.Allocation{{ShareID: sh.ID, Amount: left}}); err != nil {
		_ = s.svc.Delete(ctx, tx.ID)
		return nil, err
	}
	return tx, nil
}
