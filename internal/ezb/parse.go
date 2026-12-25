// Package ezb reads an ezBookkeeping CSV export and imports it into the ledger.
package ezb

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// Row types in an ezBookkeeping export.
const (
	TypeExpense  = "Expense"
	TypeIncome   = "Income"
	TypeTransfer = "Transfer"
	TypeBalance  = "Balance Modification"
)

// Row is one exported transaction.
type Row struct {
	Line             int // 1-based line in the file, header = 1
	Date             time.Time
	Type             string
	Category         string
	SubCategory      string
	Account          string
	AccountCurrency  string
	Amount           *big.Rat // as written: positive for expenses and income, signed for balance changes
	Account2         string
	Account2Currency string
	Account2Amount   *big.Rat
	Tags             []string
	Description      string
	Hash             string // stable fingerprint: re-importing the same row is skipped
}

var required = []string{"Time", "Type", "Category", "Sub Category", "Account", "Account Currency", "Amount",
	"Account2", "Account2 Currency", "Account2 Amount", "Tags", "Description"}

// text fixes a field's encoding: exports are UTF-8, but a field that is not
// valid UTF-8 is read as Windows-1252, which is what older entries used.
func text(s string) string {
	s = strings.TrimSpace(s)
	if utf8.ValidString(s) {
		return s
	}
	out, err := charmap.Windows1252.NewDecoder().String(s)
	if err != nil {
		return strings.ToValidUTF8(s, "?")
	}
	return out
}

// Parse reads the whole export. Rows come back oldest first, so balances
// build up in order. A row that cannot be read is an error naming its line.
func Parse(r io.Reader) ([]Row, error) {
	data, err := io.ReadAll(io.LimitReader(r, 50<<20))
	if err != nil {
		return nil, err
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	cr := csv.NewReader(bytes.NewReader(data))
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, errors.New("the file is empty or not a CSV file")
	}
	col := map[string]int{}
	for i, h := range header {
		col[strings.TrimSpace(h)] = i
	}
	for _, h := range required {
		if _, ok := col[h]; !ok {
			return nil, fmt.Errorf("column %q is missing: this does not look like an ezBookkeeping export", h)
		}
	}
	var rows []Row
	seen := map[string]int{}
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %v", line, err)
		}
		get := func(name string) string {
			if i := col[name]; i < len(rec) {
				return text(rec[i])
			}
			return ""
		}
		if strings.Join(rec, "") == "" {
			continue
		}
		row := Row{Line: line, Type: get("Type"), Category: get("Category"), SubCategory: get("Sub Category"),
			Account: get("Account"), AccountCurrency: strings.ToUpper(get("Account Currency")),
			Account2: get("Account2"), Account2Currency: strings.ToUpper(get("Account2 Currency")), Description: get("Description")}
		ts := get("Time")
		if len(ts) < 10 {
			return nil, fmt.Errorf("line %d: time %q is not a date", line, ts)
		}
		// The time is already local to the entry; its date is what counts.
		if row.Date, err = time.Parse(time.DateOnly, ts[:10]); err != nil {
			return nil, fmt.Errorf("line %d: time %q is not a date", line, ts)
		}
		switch row.Type {
		case TypeExpense, TypeIncome, TypeTransfer, TypeBalance:
		default:
			return nil, fmt.Errorf("line %d: unknown type %q", line, row.Type)
		}
		if row.Account == "" || row.AccountCurrency == "" {
			return nil, fmt.Errorf("line %d: account or currency is empty", line)
		}
		var ok bool
		if row.Amount, ok = new(big.Rat).SetString(get("Amount")); !ok {
			return nil, fmt.Errorf("line %d: amount %q is not a number", line, get("Amount"))
		}
		if row.Type == TypeTransfer {
			if row.Account2 == "" || row.Account2Currency == "" {
				return nil, fmt.Errorf("line %d: transfer without a second account", line)
			}
			if row.Account2Amount, ok = new(big.Rat).SetString(get("Account2 Amount")); !ok {
				return nil, fmt.Errorf("line %d: second amount %q is not a number", line, get("Account2 Amount"))
			}
		}
		for _, t := range strings.Split(get("Tags"), ";") {
			if t = strings.TrimSpace(t); t != "" {
				row.Tags = append(row.Tags, t)
			}
		}
		// Identical rows (two coffees the same minute) stay two rows: the
		// fingerprint includes how many identical rows came before.
		key := strings.Join(rec, "\x1f")
		seen[key]++
		sum := sha256.Sum256([]byte(fmt.Sprintf("ezb\x1e%s\x1e%d", key, seen[key])))
		row.Hash = "ezb:" + hex.EncodeToString(sum[:16])
		rows = append(rows, row)
	}
	// The export lists newest first; within one day the later line is the older entry.
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Date.Equal(rows[j].Date) {
			return rows[i].Line > rows[j].Line
		}
		return rows[i].Date.Before(rows[j].Date)
	})
	return rows, nil
}

// minor converts an exact decimal to minor units; it fails if the value has
// more decimals than the currency allows.
func minor(v *big.Rat, decimals int) (int64, error) {
	r := new(big.Rat).Mul(v, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)))
	if !r.IsInt() || !r.Num().IsInt64() {
		return 0, fmt.Errorf("%s has more than %d decimals", v.FloatString(4), decimals)
	}
	return r.Num().Int64(), nil
}
