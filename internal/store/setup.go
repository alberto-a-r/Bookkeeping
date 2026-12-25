package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"finance/internal/ledger"
)

// RootAccount returns the top-level placeholder of a type (Assets, Expenses…).
func (s *Store) RootAccount(ctx context.Context, typ ledger.AccountType) (ledger.Account, error) {
	a, err := scanAccount(s.pool.QueryRow(ctx, `SELECT `+accountColumns+` FROM account
		WHERE parent_id IS NULL AND type = $1 AND is_placeholder ORDER BY sort_order, id LIMIT 1`, string(typ)))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ledger.ErrNotFound
	}
	return a, err
}

// ChildAccount finds an account by name under a parent.
func (s *Store) ChildAccount(ctx context.Context, parentID int64, name string) (ledger.Account, error) {
	a, err := scanAccount(s.pool.QueryRow(ctx, `SELECT `+accountColumns+` FROM account
		WHERE parent_id = $1 AND name = $2 ORDER BY archived, id LIMIT 1`, parentID, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ledger.ErrNotFound
	}
	return a, err
}

// FirstAccountOfType returns the first non-placeholder account of a type
// (used for the equity account that opening balances post against).
func (s *Store) FirstAccountOfType(ctx context.Context, typ ledger.AccountType) (ledger.Account, error) {
	a, err := scanAccount(s.pool.QueryRow(ctx, `SELECT `+accountColumns+` FROM account
		WHERE type = $1 AND NOT is_placeholder AND NOT archived ORDER BY sort_order, id LIMIT 1`, string(typ)))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ledger.ErrNotFound
	}
	return a, err
}

// NewAccount describes an account to create.
type NewAccount struct {
	Name        string
	ParentID    int64
	Type        ledger.AccountType
	Kind        string
	CommodityID int64 // 0 for a placeholder
	Placeholder bool
}

// CreateAccount adds an account at the end of its parent's list.
func (s *Store) CreateAccount(ctx context.Context, n NewAccount) (ledger.Account, error) {
	var commodity *int64
	if n.CommodityID != 0 {
		commodity = &n.CommodityID
	}
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO account (name, parent_id, type, kind, commodity_id, is_placeholder, sort_order)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE((SELECT max(sort_order) + 1 FROM account WHERE parent_id = $2), 1))
		RETURNING id`, n.Name, n.ParentID, string(n.Type), n.Kind, commodity, n.Placeholder).Scan(&id)
	if err != nil {
		return ledger.Account{}, err
	}
	accts, err := s.Accounts(ctx, []int64{id})
	return accts[id], err
}

// ImportedHashes returns which of the given import hashes already exist.
func (s *Store) ImportedHashes(ctx context.Context, hashes []string) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT import_hash FROM "transaction" WHERE import_hash = ANY($1)`, hashes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out[h] = true
	}
	return out, rows.Err()
}

// TagTransaction attaches a tag, creating the tag if it is new.
func (s *Store) TagTransaction(ctx context.Context, txID int64, tag string) error {
	_, err := s.pool.Exec(ctx, `WITH t AS (
			INSERT INTO tag (name) VALUES ($2) ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id)
		INSERT INTO transaction_tag (transaction_id, tag_id) SELECT $1, id FROM t ON CONFLICT DO NOTHING`, txID, tag)
	return err
}

// AddPriceIfMissing records a price unless one already exists for that day,
// so a manual price is never overwritten by a fetched one.
func (s *Store) AddPriceIfMissing(ctx context.Context, commodityID, quoteID int64, date time.Time, value, source string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO price (commodity_id, quote_id, date, value, source)
		VALUES ($1, $2, $3, $4::numeric, $5) ON CONFLICT (commodity_id, quote_id, date) DO NOTHING`,
		commodityID, quoteID, date, value, source)
	return err
}

// HasPriceNear reports whether a price exists within the 7 days up to date,
// close enough to value a transaction on that date.
func (s *Store) HasPriceNear(ctx context.Context, commodityID, quoteID int64, date time.Time) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM price WHERE commodity_id = $1 AND quote_id = $2
		AND date BETWEEN $3::date - 7 AND $3::date)`, commodityID, quoteID, date).Scan(&ok)
	return ok, err
}

// ArchiveUnused hides non-placeholder accounts with no postings whose ids are
// given, and then placeholders left with no visible children. Accounts that
// settings point at (FX costs) and equity accounts are kept.
func (s *Store) ArchiveUnused(ctx context.Context, ids []int64) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE account a SET archived = true
			WHERE a.id = ANY($1) AND NOT a.is_placeholder AND NOT a.archived AND a.type <> 'equity'
			  AND NOT EXISTS (SELECT 1 FROM posting p WHERE p.account_id = a.id)
			  AND NOT EXISTS (SELECT 1 FROM setting st WHERE st.value = to_jsonb(a.id))`, ids)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		for i := 0; i < 4; i++ { // placeholders, deepest first
			tag, err = tx.Exec(ctx, `UPDATE account a SET archived = true
				WHERE a.is_placeholder AND NOT a.archived AND a.parent_id IS NOT NULL
				  AND NOT EXISTS (SELECT 1 FROM account c WHERE c.parent_id = a.id AND NOT c.archived)`)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				break
			}
			n += tag.RowsAffected()
		}
		return nil
	})
	return n, err
}

// AllAccountIDs lists every account id (to remember what existed before an import).
func (s *Store) AllAccountIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM account ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
