package money

import (
	"math/big"
	"testing"
)

func TestRound(t *testing.T) {
	cases := []struct {
		num, den int64
		want     int64
	}{
		{5, 2, 3}, {-5, 2, -3}, {24, 10, 2}, {-24, 10, -2}, {26, 10, 3}, {7, 1, 7}, {0, 3, 0},
	}
	for _, c := range cases {
		got, err := Round(big.NewRat(c.num, c.den))
		if err != nil || got != c.want {
			t.Errorf("Round(%d/%d) = %d, %v; want %d", c.num, c.den, got, err, c.want)
		}
	}
}

func TestConvert(t *testing.T) {
	rate, _ := ParseRate("947.5")
	// 20.00 USD (2000 minor units) at 947.5 CLP/USD = 18950 CLP.
	if got, _ := Convert(2000, 2, rate, 0); got != 18950 {
		t.Errorf("USD→CLP = %d, want 18950", got)
	}
	// 18950 CLP back to USD at 1/947.5 = 20.00 USD.
	inv := new(big.Rat).Inv(rate)
	if got, _ := Convert(18950, 0, inv, 2); got != 2000 {
		t.Errorf("CLP→USD = %d, want 2000", got)
	}
	// 1 UF (10000 minor units, 4 decimals) at 39123.45 = 39123 CLP (rounded).
	uf, _ := ParseRate("39123.45")
	if got, _ := Convert(10000, 4, uf, 0); got != 39123 {
		t.Errorf("UF→CLP = %d, want 39123", got)
	}
	// Half rounds away from zero on negatives.
	half, _ := ParseRate("0.5")
	if got, _ := Convert(-1, 0, half, 0); got != -1 {
		t.Errorf("Convert(-1 × 0.5) = %d, want -1", got)
	}
}

func TestMulDiv(t *testing.T) {
	if got, _ := MulDiv(1001, 1, 2); got != 501 {
		t.Errorf("MulDiv(1001,1,2) = %d, want 501", got)
	}
	if _, err := MulDiv(1, 1, 0); err == nil {
		t.Error("MulDiv by zero: want error")
	}
}

func TestFormat(t *testing.T) {
	cases := []struct {
		amount   int64
		decimals int
		want     string
	}{
		{18950, 0, "18.950"}, {-123456, 2, "-1.234,56"}, {5, 2, "0,05"}, {0, 0, "0"},
		{1234567, 0, "1.234.567"}, {100, 0, "100"}, {12345678, 4, "1.234,5678"},
	}
	for _, c := range cases {
		if got := Format(c.amount, c.decimals); got != c.want {
			t.Errorf("Format(%d,%d) = %q, want %q", c.amount, c.decimals, got, c.want)
		}
	}
}

func TestParse(t *testing.T) {
	ok := []struct {
		in       string
		decimals int
		want     int64
	}{
		{"18.950", 0, 18950}, {"1.234.567", 0, 1234567}, {"18950", 0, 18950}, {"-3", 0, -3},
		{"1.234,56", 2, 123456}, {"1,234.56", 2, 123456}, {"20.5", 2, 2050}, {"20,5", 2, 2050},
		{"1.234", 2, 123400}, {"0,05", 2, 5}, {"20", 2, 2000},
	}
	for _, c := range ok {
		got, err := Parse(c.in, c.decimals)
		if err != nil || got != c.want {
			t.Errorf("Parse(%q,%d) = %d, %v; want %d", c.in, c.decimals, got, err, c.want)
		}
	}
	for _, bad := range []string{"", "abc", "18,5", "1.23.4", ".5", "1."} {
		if _, err := Parse(bad, 0); err == nil {
			t.Errorf("Parse(%q, 0): want error", bad)
		}
	}
}
