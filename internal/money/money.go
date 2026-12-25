// Package money does exact arithmetic on integer minor units.
//
// Amounts are int64 minor units (CLP has 0 decimals, USD 2, UF 4). Rates are
// exact rationals. Rounding is half away from zero, which is "round half up"
// applied to the absolute value, so +2.5 → 3 and −2.5 → −3.
package money

import (
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// ErrOverflow is returned when a result does not fit in an int64.
var ErrOverflow = errors.New("money: amount out of range")

var one = big.NewInt(1)

func pow10(n int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}

// Round rounds r to an integer, halves away from zero.
func Round(r *big.Rat) (int64, error) {
	num := new(big.Int).Abs(r.Num())
	den := r.Denom()
	q, m := new(big.Int).QuoRem(num, den, new(big.Int))
	if m.Lsh(m, 1).Cmp(den) >= 0 {
		q.Add(q, one)
	}
	if r.Sign() < 0 {
		q.Neg(q)
	}
	if !q.IsInt64() {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

// Convert turns amount (minor units with fromDecimals) into minor units with
// toDecimals at rate, where rate is units of the target per 1 unit of the source.
func Convert(amount int64, fromDecimals int, rate *big.Rat, toDecimals int) (int64, error) {
	r := new(big.Rat).SetInt64(amount)
	r.Mul(r, rate)
	switch d := toDecimals - fromDecimals; {
	case d > 0:
		r.Mul(r, new(big.Rat).SetInt(pow10(d)))
	case d < 0:
		r.Quo(r, new(big.Rat).SetInt(pow10(-d)))
	}
	return Round(r)
}

// MulDiv returns a*b/c computed exactly and rounded half away from zero.
func MulDiv(a, b, c int64) (int64, error) {
	if c == 0 {
		return 0, errors.New("money: division by zero")
	}
	n := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	return Round(new(big.Rat).SetFrac(n, big.NewInt(c)))
}

// ParseRate parses an exact decimal such as "947.53" (as Postgres prints numeric).
func ParseRate(s string) (*big.Rat, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok {
		return nil, fmt.Errorf("money: invalid number %q", s)
	}
	return r, nil
}

// Format renders minor units Chilean style: dot thousands, comma decimals.
// Format(18950, 0) = "18.950"; Format(-123456, 2) = "-1.234,56".
func Format(amount int64, decimals int) string {
	neg := amount < 0
	u := uint64(amount)
	if neg {
		u = -u
	}
	s := strconv.FormatUint(u, 10)
	if len(s) <= decimals {
		s = strings.Repeat("0", decimals-len(s)+1) + s
	}
	intPart, frac := s[:len(s)-decimals], s[len(s)-decimals:]
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	for i, c := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(c)
	}
	if decimals > 0 {
		b.WriteByte(',')
		b.WriteString(frac)
	}
	return b.String()
}

// Parse reads a typed amount into minor units. It accepts "18.950",
// "1.234,56", "1,234.56", "20.5" and "20,5". The last '.' or ',' is the decimal
// separator when 1..decimals digits follow it; every other separator must
// group thousands in threes.
func Parse(s string, decimals int) (int64, error) {
	t := strings.TrimSpace(s)
	neg := false
	if strings.HasPrefix(t, "-") || strings.HasPrefix(t, "+") {
		neg = t[0] == '-'
		t = strings.TrimSpace(t[1:])
	}
	if t == "" {
		return 0, fmt.Errorf("money: empty amount")
	}
	intPart, frac := t, ""
	if i := strings.LastIndexAny(t, ".,"); i >= 0 && decimals > 0 {
		if after := t[i+1:]; len(after) >= 1 && len(after) <= decimals {
			intPart, frac = t[:i], after
		}
	}
	groups := strings.FieldsFunc(intPart, func(r rune) bool { return r == '.' || r == ',' })
	if strings.ContainsAny(intPart, ".,") {
		if len(groups) < 2 || strings.HasPrefix(intPart, ".") || strings.HasPrefix(intPart, ",") ||
			strings.HasSuffix(intPart, ".") || strings.HasSuffix(intPart, ",") {
			return 0, fmt.Errorf("money: invalid amount %q", s)
		}
		for _, g := range groups[1:] {
			if len(g) != 3 {
				return 0, fmt.Errorf("money: invalid amount %q", s)
			}
		}
	}
	digits := strings.Join(groups, "") + frac + strings.Repeat("0", decimals-len(frac))
	if digits == "" {
		return 0, fmt.Errorf("money: invalid amount %q", s)
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("money: invalid amount %q", s)
		}
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, ErrOverflow
	}
	if neg {
		n = -n
	}
	return n, nil
}
