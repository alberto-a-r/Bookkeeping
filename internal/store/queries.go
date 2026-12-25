package store

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"finance/internal/ledger"
	"finance/internal/money"
)

// PickAccount is an account as the entry form offers it.
type PickAccount struct {
	ledger.Account
	CommodityCode string
	Decimals      int
}

// PickAccounts lists accounts that can take postings, most used in the last
// 90 days first, so the usual choice is at the top.
func (s *Store) PickAccounts(ctx context.Context) ([]PickAccount, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id, a.parent_id, a.name, a.type, a.kind, a.commodity_id, a.is_placeholder, a.archived,
			c.code, c.decimals
		FROM account a
		JOIN commodity c ON c.id = a.commodity_id
		LEFT JOIN (SELECT p.account_id, count(*) AS uses FROM posting p JOIN "transaction" t ON t.id = p.transaction_id
		           WHERE t.date > current_date - 90 GROUP BY p.account_id) u ON u.account_id = a.id
		WHERE NOT a.is_placeholder AND NOT a.archived
		ORDER BY COALESCE(u.uses, 0) DESC, a.sort_order, a.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PickAccount
	for rows.Next() {
		var a PickAccount
		var typ string
		if err := rows.Scan(&a.ID, &a.ParentID, &a.Name, &typ, &a.Kind, &a.CommodityID, &a.IsPlaceholder, &a.Archived,
			&a.CommodityCode, &a.Decimals); err != nil {
			return nil, err
		}
		a.Type = ledger.AccountType(typ)
		out = append(out, a)
	}
	return out, rows.Err()
}

// Currencies lists commodities of kind currency or index (CLP, USD, UF, EUR).
func (s *Store) Currencies(ctx context.Context) ([]ledger.Commodity, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, code, name, decimals FROM commodity WHERE kind IN ('currency', 'index') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ledger.Commodity
	for rows.Next() {
		var c ledger.Commodity
		if err := rows.Scan(&c.ID, &c.Code, &c.Name, &c.Decimals); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SettingInt reads an integer setting; 0 when it is not set.
func (s *Store) SettingInt(ctx context.Context, key string) (int64, error) {
	var v string
	err := s.pool.QueryRow(ctx, `SELECT value #>> '{}' FROM setting WHERE key = $1`, key).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n, nil
}

// PayeeNames lists payees, most recently used first.
func (s *Store) PayeeNames(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT p.name FROM payee p
		LEFT JOIN "transaction" t ON t.payee_id = p.id
		GROUP BY p.id ORDER BY max(t.date) DESC NULLS LAST, p.name LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// PayeeID returns the id of the payee with this name, creating it if needed.
// An empty name is no payee.
func (s *Store) PayeeID(ctx context.Context, name string) (*int64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, nil
	}
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO payee (name) VALUES ($1)
		ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`, name).Scan(&id)
	return &id, err
}

// --- transaction list ------------------------------------------------------------

// Leg is one posting with what the list needs to describe it.
type Leg struct {
	AccountID     int64
	AccountName   string
	AccountType   ledger.AccountType
	AccountKind   string
	Amount        int64
	BaseAmount    int64
	Code          string
	Decimals      int
	Original      *int64
	OriginalCode  string
	OriginalDecim int
	IsEstimated   bool
	Memo          string
}

// TxView is a transaction with its legs, for lists and the detail page.
type TxView struct {
	ID          int64
	Date        time.Time
	Payee       string
	Description string
	Notes       string
	Status      ledger.Status
	Legs        []Leg
}

type TxFilter struct {
	From, To  time.Time // inclusive; zero = open
	AccountID int64     // 0 = any
	Query     string    // matches payee or description
	Limit     int       // 0 = 500
}

const txViewSelect = `SELECT t.id, t.date, COALESCE(py.name, ''), t.description, t.notes, t.status,
		p.account_id, a.name, a.type, a.kind, p.amount, p.base_amount, c.code, c.decimals,
		p.original_amount, COALESCE(oc.code, ''), COALESCE(oc.decimals, 0), p.is_estimated, p.memo
	FROM "transaction" t
	LEFT JOIN payee py ON py.id = t.payee_id
	JOIN posting p ON p.transaction_id = t.id
	JOIN account a ON a.id = p.account_id
	JOIN commodity c ON c.id = a.commodity_id
	LEFT JOIN commodity oc ON oc.id = p.original_commodity_id`

func scanTxViews(rows pgx.Rows) ([]TxView, error) {
	defer rows.Close()
	var out []TxView
	for rows.Next() {
		var v TxView
		var l Leg
		var status, typ string
		if err := rows.Scan(&v.ID, &v.Date, &v.Payee, &v.Description, &v.Notes, &status,
			&l.AccountID, &l.AccountName, &typ, &l.AccountKind, &l.Amount, &l.BaseAmount, &l.Code, &l.Decimals,
			&l.Original, &l.OriginalCode, &l.OriginalDecim, &l.IsEstimated, &l.Memo); err != nil {
			return nil, err
		}
		l.AccountType = ledger.AccountType(typ)
		if n := len(out); n > 0 && out[n-1].ID == v.ID {
			out[n-1].Legs = append(out[n-1].Legs, l)
			continue
		}
		v.Status = ledger.Status(status)
		v.Legs = []Leg{l}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ListTransactions returns matching transactions, newest first.
func (s *Store) ListTransactions(ctx context.Context, f TxFilter) ([]TxView, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 500
	}
	var from, to *time.Time
	if !f.From.IsZero() {
		from = &f.From
	}
	if !f.To.IsZero() {
		to = &f.To
	}
	rows, err := s.pool.Query(ctx, txViewSelect+`
		WHERE t.id IN (
			SELECT t2.id FROM "transaction" t2 LEFT JOIN payee py2 ON py2.id = t2.payee_id
			WHERE ($1::date IS NULL OR t2.date >= $1) AND ($2::date IS NULL OR t2.date <= $2)
			  AND ($3::bigint = 0 OR EXISTS (SELECT 1 FROM posting p2 WHERE p2.transaction_id = t2.id AND p2.account_id = $3))
			  AND ($4 = '' OR py2.name ILIKE '%' || $4 || '%' OR t2.description ILIKE '%' || $4 || '%')
			ORDER BY t2.date DESC, t2.id DESC LIMIT $5)
		ORDER BY t.date DESC, t.id DESC, p.id`,
		from, to, f.AccountID, likeEscape(strings.TrimSpace(f.Query)), limit)
	if err != nil {
		return nil, err
	}
	return scanTxViews(rows)
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// TransactionView returns one transaction with its legs.
func (s *Store) TransactionView(ctx context.Context, id int64) (*TxView, error) {
	rows, err := s.pool.Query(ctx, txViewSelect+` WHERE t.id = $1 ORDER BY p.id`, id)
	if err != nil {
		return nil, err
	}
	vs, err := scanTxViews(rows)
	if err != nil {
		return nil, err
	}
	if len(vs) == 0 {
		return nil, ledger.ErrNotFound
	}
	return &vs[0], nil
}

// Transaction loads a transaction as the ledger stores it (for undoing a delete).
func (s *Store) Transaction(ctx context.Context, id int64) (*ledger.Transaction, error) {
	var tx ledger.Transaction
	var status string
	err := s.pool.QueryRow(ctx, `SELECT id, date, payee_id, description, notes, status, import_hash FROM "transaction" WHERE id = $1`, id).
		Scan(&tx.ID, &tx.Date, &tx.PayeeID, &tx.Description, &tx.Notes, &status, &tx.ImportHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ledger.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	tx.Status = ledger.Status(status)
	rows, err := s.pool.Query(ctx, `SELECT account_id, amount, base_amount, original_amount, original_commodity_id, is_estimated, memo
		FROM posting WHERE transaction_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p ledger.Posting
		if err := rows.Scan(&p.AccountID, &p.Amount, &p.BaseAmount, &p.OriginalAmount, &p.OriginalCommodityID, &p.IsEstimated, &p.Memo); err != nil {
			return nil, err
		}
		tx.Postings = append(tx.Postings, p)
	}
	return &tx, rows.Err()
}

// MonthTotals returns what was spent and earned between two dates, in base
// currency: the sums of postings to expense and to income accounts.
func (s *Store) MonthTotals(ctx context.Context, from, to time.Time) (spent, earned int64, err error) {
	err = s.pool.QueryRow(ctx, `SELECT
			COALESCE(sum(p.base_amount) FILTER (WHERE a.type = 'expense'), 0)::bigint,
			COALESCE(-sum(p.base_amount) FILTER (WHERE a.type = 'income'), 0)::bigint
		FROM posting p JOIN "transaction" t ON t.id = p.transaction_id JOIN account a ON a.id = p.account_id
		WHERE t.date BETWEEN $1 AND $2`, from, to).Scan(&spent, &earned)
	return spent, earned, err
}

// --- templates ---------------------------------------------------------------------

// Template is a saved shortcut for the entry form: an account and, for
// expenses and income, a category; for transfers, the receiving account.
type Template struct {
	ID        int64
	Name      string
	Payee     string
	AccountID int64 // leg 0
	OtherID   int64 // leg 1
}

// Templates lists templates, most used first.
func (s *Store) Templates(ctx context.Context) ([]Template, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.id, t.name, COALESCE(py.name, ''),
			COALESCE((SELECT account_id FROM template_leg WHERE template_id = t.id AND position = 0 LIMIT 1), 0),
			COALESCE((SELECT account_id FROM template_leg WHERE template_id = t.id AND position = 1 LIMIT 1), 0)
		FROM transaction_template t LEFT JOIN payee py ON py.id = t.payee_id
		ORDER BY t.use_count DESC, t.last_used_at DESC NULLS LAST, t.name LIMIT 30`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Template
	for rows.Next() {
		var t Template
		if err := rows.Scan(&t.ID, &t.Name, &t.Payee, &t.AccountID, &t.OtherID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaveTemplate stores a new template and returns its id.
func (s *Store) SaveTemplate(ctx context.Context, name string, payeeID *int64, accountID, otherID int64) (int64, error) {
	var id int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO transaction_template (name, payee_id) VALUES ($1, $2) RETURNING id`, name, payeeID).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO template_leg (template_id, account_id, position) VALUES ($1, $2, 0), ($1, $3, 1)`, id, accountID, otherID)
		return err
	})
	return id, err
}

// TouchTemplate counts one use of a template.
func (s *Store) TouchTemplate(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE transaction_template SET use_count = use_count + 1, last_used_at = now() WHERE id = $1`, id)
	return err
}

// --- export --------------------------------------------------------------------------

// ExportCSV writes every posting of every transaction, oldest first, one
// row per posting. Amounts are decimal numbers with a dot (1234.56).
func (s *Store) ExportCSV(ctx context.Context, w io.Writer) error {
	rows, err := s.pool.Query(ctx, txViewSelect+` ORDER BY t.date, t.id, p.id`)
	if err != nil {
		return err
	}
	views, err := scanTxViews(rows)
	if err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"transaction_id", "date", "payee", "description", "notes", "status", "account", "account_type",
		"amount", "currency", "base_amount", "original_amount", "original_currency", "estimated", "memo"}); err != nil {
		return err
	}
	base, err := s.BaseCommodity(ctx)
	if err != nil {
		return err
	}
	for _, v := range views {
		for _, l := range v.Legs {
			orig := ""
			if l.Original != nil {
				orig = plainDecimal(*l.Original, l.OriginalDecim)
			}
			if err := cw.Write([]string{strconv.FormatInt(v.ID, 10), v.Date.Format(time.DateOnly), v.Payee, v.Description, v.Notes, string(v.Status),
				l.AccountName, string(l.AccountType), plainDecimal(l.Amount, l.Decimals), l.Code, plainDecimal(l.BaseAmount, base.Decimals),
				orig, l.OriginalCode, strconv.FormatBool(l.IsEstimated), l.Memo}); err != nil {
				return err
			}
		}
	}
	cw.Flush()
	return cw.Error()
}

// plainDecimal renders minor units for machines: no thousands separator, dot decimals.
func plainDecimal(minor int64, decimals int) string {
	s := money.Format(minor, decimals)
	s = strings.ReplaceAll(s, ".", "")
	return strings.ReplaceAll(s, ",", ".")
}
