package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"finance/internal/ledger"
)

// --- contacts --------------------------------------------------------------------

// Contact is a person who can owe you money.
type Contact struct {
	ID   int64
	Name string
}

// Contacts lists the people not archived, by name.
func (s *Store) Contacts(ctx context.Context) ([]Contact, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name FROM contact WHERE NOT archived ORDER BY lower(name)`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Contact, error) {
		var c Contact
		return c, r.Scan(&c.ID, &c.Name)
	})
}

// ContactID returns the id of the person with this name (ignoring case),
// adding them if needed.
func (s *Store) ContactID(ctx context.Context, name string) (int64, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return 0, errors.New("a person needs a name")
	}
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT id FROM contact WHERE lower(name) = lower($1) AND NOT archived`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.pool.QueryRow(ctx, `INSERT INTO contact (name) VALUES ($1) RETURNING id`, name).Scan(&id)
	}
	return id, err
}

// --- shares ----------------------------------------------------------------------

// NewShare is one person's part of a shared expense, in base minor units.
type NewShare struct {
	ContactID int64
	Amount    int64
}

// CreateReimbursement links a shared expense to its shares. categoryID is
// where forgiven remainders go (the expense's category).
func (s *Store) CreateReimbursement(ctx context.Context, expenseTxID, categoryID int64, name string, shares []NewShare) (int64, error) {
	var groupID int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO transaction_group (kind, name, data)
			VALUES ('reimbursement', $1, jsonb_build_object('category_id', $2::bigint)) RETURNING id`, name, categoryID).Scan(&groupID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO group_membership (group_id, transaction_id, position) VALUES ($1, $2, 0)`, groupID, expenseTxID); err != nil {
			return err
		}
		for _, sh := range shares {
			if _, err := tx.Exec(ctx, `INSERT INTO reimbursement_share (group_id, contact_id, expected_amount) VALUES ($1, $2, $3)`,
				groupID, sh.ContactID, sh.Amount); err != nil {
				return err
			}
		}
		return nil
	})
	return groupID, err
}

// Share is one person's part of a shared expense with what has settled it.
type Share struct {
	ID          int64
	GroupID     int64
	ExpenseTxID int64
	Date        time.Time // the expense's date
	Title       string    // the expense's payee, else its description
	CategoryID  int64
	ContactID   int64
	Name        string
	Expected    int64
	Received    int64
	Forgiven    int64
	LastPaid    *time.Time // date of the latest repayment or forgiveness
}

// Remaining is what is still owed.
func (s Share) Remaining() int64 { return s.Expected - s.Received - s.Forgiven }

// Status is pending, partial, settled or forgiven.
func (s Share) Status() string {
	switch {
	case s.Remaining() > 0 && s.Received+s.Forgiven == 0:
		return "pending"
	case s.Remaining() > 0:
		return "partial"
	case s.Forgiven > 0:
		return "forgiven"
	}
	return "settled"
}

// ShareFilter picks shares. Zero fields are ignored.
type ShareFilter struct {
	ContactID   int64
	ExpenseTxID int64
	ShareIDs    []int64
	OpenOnly    bool
}

const shareSelect = `
SELECT sh.id, sh.group_id, gm.transaction_id, t.date, COALESCE(NULLIF(p.name, ''), t.description),
       COALESCE((g.data->>'category_id')::bigint, 0), sh.contact_id, c.name, sh.expected_amount,
       COALESCE(sum(rp.amount) FILTER (WHERE rp.kind = 'repayment'), 0)::bigint,
       COALESCE(sum(rp.amount) FILTER (WHERE rp.kind = 'forgiven'), 0)::bigint,
       max(pt.date)
FROM reimbursement_share sh
JOIN transaction_group g ON g.id = sh.group_id
JOIN group_membership gm ON gm.group_id = sh.group_id AND gm.position = 0
JOIN "transaction" t ON t.id = gm.transaction_id
JOIN contact c ON c.id = sh.contact_id
LEFT JOIN payee p ON p.id = t.payee_id
LEFT JOIN reimbursement_payment rp ON rp.share_id = sh.id
LEFT JOIN "transaction" pt ON pt.id = rp.transaction_id
WHERE ($1 = 0 OR sh.contact_id = $1) AND ($2 = 0 OR gm.transaction_id = $2) AND (cardinality($3::bigint[]) = 0 OR sh.id = ANY($3))
GROUP BY sh.id, gm.transaction_id, t.date, p.name, t.description, g.data, c.name`

// Shares lists shares, oldest expense first.
func (s *Store) Shares(ctx context.Context, f ShareFilter) ([]Share, error) {
	q := shareSelect
	if f.OpenOnly {
		q += ` HAVING sh.expected_amount > COALESCE(sum(rp.amount), 0)`
	}
	q += ` ORDER BY t.date, sh.id`
	ids := f.ShareIDs
	if ids == nil {
		ids = []int64{}
	}
	rows, err := s.pool.Query(ctx, q, f.ContactID, f.ExpenseTxID, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Share, error) {
		var sh Share
		return sh, r.Scan(&sh.ID, &sh.GroupID, &sh.ExpenseTxID, &sh.Date, &sh.Title, &sh.CategoryID, &sh.ContactID, &sh.Name,
			&sh.Expected, &sh.Received, &sh.Forgiven, &sh.LastPaid)
	})
}

// Allocation is how much of a payment goes to one share.
type Allocation struct {
	ShareID int64
	Amount  int64
}

// AddReimbursementPayments records what a transaction settles (kind
// repayment or forgiven) and links it to each share's group.
func (s *Store) AddReimbursementPayments(ctx context.Context, txID int64, kind string, allocs []Allocation) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, a := range allocs {
			if _, err := tx.Exec(ctx, `INSERT INTO reimbursement_payment (share_id, transaction_id, kind, amount) VALUES ($1, $2, $3, $4)`,
				a.ShareID, txID, kind, a.Amount); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO group_membership (group_id, transaction_id)
				SELECT group_id, $2 FROM reimbursement_share WHERE id = $1
				ON CONFLICT (group_id, transaction_id) DO NOTHING`, a.ShareID, txID); err != nil {
				return err
			}
		}
		return nil
	})
}

// IsReimbursementPayment reports whether a transaction already settles shares.
func (s *Store) IsReimbursementPayment(ctx context.Context, txID int64) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM reimbursement_payment WHERE transaction_id = $1)`, txID).Scan(&ok)
	return ok, err
}

// HasRepayments reports whether a shared expense has been paid back in part.
func (s *Store) HasRepayments(ctx context.Context, expenseTxID int64) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM reimbursement_payment rp
		JOIN reimbursement_share sh ON sh.id = rp.share_id
		JOIN group_membership gm ON gm.group_id = sh.group_id AND gm.position = 0
		WHERE gm.transaction_id = $1)`, expenseTxID).Scan(&ok)
	return ok, err
}

// PersonOwed is what one person owes in total.
type PersonOwed struct {
	ContactID int64
	Name      string
	Open      int64 // still owed, base minor units
	Items     int   // open shares
	Oldest    time.Time
}

// OwedByPerson lists everyone who still owes something, oldest debt first.
func (s *Store) OwedByPerson(ctx context.Context) ([]PersonOwed, error) {
	rows, err := s.pool.Query(ctx, `
		WITH open AS (
			SELECT sh.contact_id, t.date, sh.expected_amount - COALESCE(sum(rp.amount), 0) AS remaining
			FROM reimbursement_share sh
			JOIN group_membership gm ON gm.group_id = sh.group_id AND gm.position = 0
			JOIN "transaction" t ON t.id = gm.transaction_id
			LEFT JOIN reimbursement_payment rp ON rp.share_id = sh.id
			GROUP BY sh.id, t.date
			HAVING sh.expected_amount > COALESCE(sum(rp.amount), 0))
		SELECT c.id, c.name, sum(o.remaining)::bigint, count(*)::int, min(o.date)
		FROM open o JOIN contact c ON c.id = o.contact_id
		GROUP BY c.id, c.name
		ORDER BY min(o.date), c.name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PersonOwed, error) {
		var p PersonOwed
		return p, r.Scan(&p.ContactID, &p.Name, &p.Open, &p.Items, &p.Oldest)
	})
}

// UnlinkedIncome lists recent money that came in from an income category and
// does not settle any share yet, newest first: candidates to link.
func (s *Store) UnlinkedIncome(ctx context.Context, since time.Time, limit int) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id FROM "transaction" t
		WHERE t.date >= $1
		  AND EXISTS (SELECT 1 FROM posting p JOIN account a ON a.id = p.account_id WHERE p.transaction_id = t.id AND a.type = 'income')
		  AND EXISTS (SELECT 1 FROM posting p JOIN account a ON a.id = p.account_id
		              WHERE p.transaction_id = t.id AND a.type IN ('asset', 'liability') AND p.amount > 0)
		  AND NOT EXISTS (SELECT 1 FROM reimbursement_payment rp WHERE rp.transaction_id = t.id)
		ORDER BY t.date DESC, t.id DESC LIMIT $2`, since, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// ContactByID returns one person.
func (s *Store) ContactByID(ctx context.Context, id int64) (Contact, error) {
	var c Contact
	err := s.pool.QueryRow(ctx, `SELECT id, name FROM contact WHERE id = $1`, id).Scan(&c.ID, &c.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ledger.ErrNotFound
	}
	return c, err
}

// Payment is one transaction's settlement of one share.
type Payment struct {
	ShareID     int64
	TxID        int64
	Kind        string // repayment or forgiven
	Amount      int64
	Date        time.Time // the paying transaction's date
	ContactID   int64
	Name        string
	ExpenseDate time.Time
	Title       string // the expense's payee or description
	AccountName string // where a repayment arrived
}

// PaymentFilter picks payments. Zero fields are ignored.
type PaymentFilter struct {
	ContactID int64
	TxID      int64
	Limit     int
}

// Payments lists settlements, newest first.
func (s *Store) Payments(ctx context.Context, f PaymentFilter) ([]Payment, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 1000
	}
	rows, err := s.pool.Query(ctx, `
		SELECT rp.share_id, rp.transaction_id, rp.kind, rp.amount, pt.date, c.id, c.name, et.date,
		       COALESCE(NULLIF(ep.name, ''), et.description),
		       COALESCE((SELECT a.name FROM posting p JOIN account a ON a.id = p.account_id
		                 WHERE p.transaction_id = pt.id AND p.amount > 0 AND a.type IN ('asset', 'liability')
		                   AND a.kind <> 'receivable' ORDER BY p.id LIMIT 1), '')
		FROM reimbursement_payment rp
		JOIN "transaction" pt ON pt.id = rp.transaction_id
		JOIN reimbursement_share sh ON sh.id = rp.share_id
		JOIN contact c ON c.id = sh.contact_id
		JOIN group_membership gm ON gm.group_id = sh.group_id AND gm.position = 0
		JOIN "transaction" et ON et.id = gm.transaction_id
		LEFT JOIN payee ep ON ep.id = et.payee_id
		WHERE ($1 = 0 OR sh.contact_id = $1) AND ($2 = 0 OR rp.transaction_id = $2)
		ORDER BY pt.date DESC, rp.id DESC LIMIT $3`, f.ContactID, f.TxID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Payment, error) {
		var p Payment
		return p, r.Scan(&p.ShareID, &p.TxID, &p.Kind, &p.Amount, &p.Date, &p.ContactID, &p.Name, &p.ExpenseDate, &p.Title, &p.AccountName)
	})
}

// Reimbursement is what is needed to recreate a shared expense's shares
// after its transaction is restored.
type Reimbursement struct {
	CategoryID int64
	Name       string
	Shares     []NewShare
}

// ReimbursementOf returns the shares of a shared expense, or nil when the
// transaction is not one.
func (s *Store) ReimbursementOf(ctx context.Context, expenseTxID int64) (*Reimbursement, error) {
	shares, err := s.Shares(ctx, ShareFilter{ExpenseTxID: expenseTxID})
	if err != nil || len(shares) == 0 {
		return nil, err
	}
	var name string
	if err := s.pool.QueryRow(ctx, `SELECT name FROM transaction_group WHERE id = $1`, shares[0].GroupID).Scan(&name); err != nil {
		return nil, err
	}
	out := &Reimbursement{CategoryID: shares[0].CategoryID, Name: name}
	for _, sh := range shares {
		out.Shares = append(out.Shares, NewShare{ContactID: sh.ContactID, Amount: sh.Expected})
	}
	return out, nil
}

// ExistingShares returns which of these share ids still exist.
func (s *Store) ExistingShares(ctx context.Context, ids []int64) (map[int64]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM reimbursement_share WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	out := map[int64]bool{}
	for _, id := range found {
		out[id] = true
	}
	return out, err
}

// TotalOwed is everything still owed to you.
func (s *Store) TotalOwed(ctx context.Context) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(sum(sh.expected_amount - COALESCE(paid.amount, 0)), 0)::bigint
		FROM reimbursement_share sh
		LEFT JOIN (SELECT share_id, sum(amount) AS amount FROM reimbursement_payment GROUP BY share_id) paid ON paid.share_id = sh.id
		WHERE sh.expected_amount > COALESCE(paid.amount, 0)`).Scan(&total)
	return total, err
}
