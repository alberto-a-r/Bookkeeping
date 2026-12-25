package store

import (
	"context"
	"time"
)

// DayAmount is a base-currency amount on one date.
type DayAmount struct {
	Date   time.Time
	Amount int64
}

// NetWorthChanges returns, per date, the base-currency change in assets plus
// liabilities (liabilities are negative), oldest first. Summed in order it is
// net worth over time at carrying value.
func (s *Store) NetWorthChanges(ctx context.Context) ([]DayAmount, error) {
	return s.dayAmounts(ctx, `SELECT t.date, sum(p.base_amount)::bigint
		FROM posting p JOIN "transaction" t ON t.id = p.transaction_id JOIN account a ON a.id = p.account_id
		WHERE a.type IN ('asset', 'liability')
		GROUP BY t.date ORDER BY t.date`)
}

// DailySpending returns spending (postings to expense accounts, base
// currency) per date between from and to, oldest first.
func (s *Store) DailySpending(ctx context.Context, from, to time.Time) ([]DayAmount, error) {
	return s.dayAmounts(ctx, `SELECT t.date, sum(p.base_amount)::bigint
		FROM posting p JOIN "transaction" t ON t.id = p.transaction_id JOIN account a ON a.id = p.account_id
		WHERE a.type = 'expense' AND t.date BETWEEN $1 AND $2
		GROUP BY t.date ORDER BY t.date`, from, to)
}

func (s *Store) dayAmounts(ctx context.Context, sql string, args ...any) ([]DayAmount, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DayAmount
	for rows.Next() {
		var d DayAmount
		if err := rows.Scan(&d.Date, &d.Amount); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// AccountActivity returns how many transactions each account has.
func (s *Store) AccountActivity(ctx context.Context) (map[int64]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT account_id, count(DISTINCT transaction_id) FROM posting GROUP BY account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
