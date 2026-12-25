// Package store is the Postgres implementation of the ledger's persistence.
package store

import (
	"context"
	"errors"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"finance/internal/ledger"
	"finance/internal/money"
)

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

var _ ledger.Store = (*Store)(nil)
var _ ledger.PriceSource = (*Store)(nil)

const accountColumns = `id, parent_id, name, type, kind, COALESCE(commodity_id, 0), is_placeholder, archived`

func scanAccount(row pgx.Row) (ledger.Account, error) {
	var a ledger.Account
	var typ string
	err := row.Scan(&a.ID, &a.ParentID, &a.Name, &typ, &a.Kind, &a.CommodityID, &a.IsPlaceholder, &a.Archived)
	a.Type = ledger.AccountType(typ)
	return a, err
}

func (s *Store) Accounts(ctx context.Context, ids []int64) (map[int64]ledger.Account, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+accountColumns+` FROM account WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]ledger.Account{}
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out[a.ID] = a
	}
	return out, rows.Err()
}

// AccountByName finds an account by exact name (used by seed-aware code and tests).
func (s *Store) AccountByName(ctx context.Context, name string) (ledger.Account, error) {
	a, err := scanAccount(s.pool.QueryRow(ctx, `SELECT `+accountColumns+` FROM account WHERE name = $1`, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ledger.ErrNotFound
	}
	return a, err
}

func (s *Store) Commodity(ctx context.Context, id int64) (ledger.Commodity, error) {
	return s.commodity(ctx, `WHERE id = $1`, id)
}

func (s *Store) CommodityByCode(ctx context.Context, code string) (ledger.Commodity, error) {
	return s.commodity(ctx, `WHERE code = $1`, code)
}

func (s *Store) commodity(ctx context.Context, where string, arg any) (ledger.Commodity, error) {
	var c ledger.Commodity
	err := s.pool.QueryRow(ctx, `SELECT id, code, name, decimals FROM commodity `+where, arg).
		Scan(&c.ID, &c.Code, &c.Name, &c.Decimals)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ledger.ErrNotFound
	}
	return c, err
}

// BaseCommodity reads the base_currency setting.
func (s *Store) BaseCommodity(ctx context.Context) (ledger.Commodity, error) {
	var code string
	if err := s.pool.QueryRow(ctx, `SELECT value #>> '{}' FROM setting WHERE key = 'base_currency'`).Scan(&code); err != nil {
		return ledger.Commodity{}, err
	}
	return s.CommodityByCode(ctx, code)
}

func (s *Store) LatestPrice(ctx context.Context, commodityID, quoteID int64, on time.Time) (*big.Rat, bool, error) {
	var v string
	err := s.pool.QueryRow(ctx, `SELECT value::text FROM price
		WHERE commodity_id = $1 AND quote_id = $2 AND date <= $3
		ORDER BY date DESC LIMIT 1`, commodityID, quoteID, on).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	r, err := money.ParseRate(v)
	return r, err == nil, err
}

// SetPrice records a price, replacing any on the same date.
func (s *Store) SetPrice(ctx context.Context, commodityID, quoteID int64, date time.Time, value, source string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO price (commodity_id, quote_id, date, value, source)
		VALUES ($1, $2, $3, $4::numeric, $5)
		ON CONFLICT (commodity_id, quote_id, date) DO UPDATE SET value = EXCLUDED.value, source = EXCLUDED.source`,
		commodityID, quoteID, date, value, source)
	return err
}

func (s *Store) AccountTotals(ctx context.Context, accountID int64, asOf time.Time) (int64, int64, error) {
	var bal, carry int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(sum(p.amount), 0)::bigint, COALESCE(sum(p.base_amount), 0)::bigint
		FROM posting p JOIN "transaction" t ON t.id = p.transaction_id
		WHERE p.account_id = $1 AND t.date <= $2`, accountID, asOf).Scan(&bal, &carry)
	return bal, carry, err
}

func (s *Store) InsertTransaction(ctx context.Context, tx *ledger.Transaction) (int64, error) {
	var id int64
	err := pgx.BeginFunc(ctx, s.pool, func(dbtx pgx.Tx) error {
		err := dbtx.QueryRow(ctx, `INSERT INTO "transaction" (date, payee_id, description, notes, status, import_hash)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			tx.Date, tx.PayeeID, tx.Description, tx.Notes, string(tx.Status), tx.ImportHash).Scan(&id)
		if err != nil {
			return err
		}
		return insertPostings(ctx, dbtx, id, tx.Postings)
	})
	return id, err
}

func (s *Store) ReplaceTransaction(ctx context.Context, tx *ledger.Transaction) error {
	return pgx.BeginFunc(ctx, s.pool, func(dbtx pgx.Tx) error {
		tag, err := dbtx.Exec(ctx, `UPDATE "transaction"
			SET date = $2, payee_id = $3, description = $4, notes = $5, status = $6, import_hash = $7
			WHERE id = $1`,
			tx.ID, tx.Date, tx.PayeeID, tx.Description, tx.Notes, string(tx.Status), tx.ImportHash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ledger.ErrNotFound
		}
		if _, err := dbtx.Exec(ctx, `DELETE FROM posting WHERE transaction_id = $1`, tx.ID); err != nil {
			return err
		}
		return insertPostings(ctx, dbtx, tx.ID, tx.Postings)
	})
}

func (s *Store) DeleteTransaction(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM "transaction" WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ledger.ErrNotFound
	}
	return nil
}

func insertPostings(ctx context.Context, dbtx pgx.Tx, txID int64, ps []ledger.Posting) error {
	for i := range ps {
		p := &ps[i]
		err := dbtx.QueryRow(ctx, `INSERT INTO posting
			(transaction_id, account_id, amount, base_amount, original_amount, original_commodity_id, is_estimated, memo)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
			txID, p.AccountID, p.Amount, p.BaseAmount, p.OriginalAmount, p.OriginalCommodityID, p.IsEstimated, p.Memo).Scan(&p.ID)
		if err != nil {
			return err
		}
	}
	return nil
}

// AccountRow is one line of the account tree with its totals.
type AccountRow struct {
	ledger.Account
	Depth         int
	CommodityCode string
	Decimals      int
	Balance       int64 // in the account's commodity; 0 for placeholders
	Carrying      int64 // in base currency, children rolled up into parents
}

// AccountTree returns non-archived accounts depth-first with balances; parents
// show the sum of their children's base-currency carrying values.
func (s *Store) AccountTree(ctx context.Context) ([]AccountRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id, a.parent_id, a.name, a.type, a.kind, COALESCE(a.commodity_id, 0),
			a.is_placeholder, a.archived, COALESCE(c.code, ''), COALESCE(c.decimals, 0),
			COALESCE(sum(p.amount), 0)::bigint, COALESCE(sum(p.base_amount), 0)::bigint, a.sort_order
		FROM account a
		LEFT JOIN commodity c ON c.id = a.commodity_id
		LEFT JOIN posting p ON p.account_id = a.id
		WHERE NOT a.archived
		GROUP BY a.id, c.code, c.decimals
		ORDER BY a.sort_order, a.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[int64]*AccountRow{}
	children := map[int64][]int64{}
	var roots []int64
	for rows.Next() {
		var r AccountRow
		var typ string
		var sortOrder int
		if err := rows.Scan(&r.ID, &r.ParentID, &r.Name, &typ, &r.Kind, &r.CommodityID, &r.IsPlaceholder, &r.Archived,
			&r.CommodityCode, &r.Decimals, &r.Balance, &r.Carrying, &sortOrder); err != nil {
			return nil, err
		}
		r.Type = ledger.AccountType(typ)
		byID[r.ID] = &r
		if r.ParentID == nil {
			roots = append(roots, r.ID)
		} else {
			children[*r.ParentID] = append(children[*r.ParentID], r.ID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []AccountRow
	var walk func(id int64, depth int) int64
	walk = func(id int64, depth int) int64 {
		r := byID[id]
		r.Depth = depth
		idx := len(out)
		out = append(out, *r)
		total := r.Carrying
		for _, c := range children[id] {
			if _, ok := byID[c]; ok {
				total += walk(c, depth+1)
			}
		}
		out[idx].Carrying = total
		return total
	}
	for _, id := range roots {
		walk(id, 0)
	}
	return out, nil
}
