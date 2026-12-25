package ledger

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"finance/internal/money"
)

// PriceSource returns the price of 1 commodity in quote on the latest date on
// or before on (so weekends and holidays use the last known price).
type PriceSource interface {
	LatestPrice(ctx context.Context, commodityID, quoteID int64, on time.Time) (*big.Rat, bool, error)
}

// ErrMissingRate matches any MissingRateError via errors.Is.
var ErrMissingRate = errors.New("missing rate")

type MissingRateError struct {
	FromID, ToID int64
	On           time.Time
}

func (e *MissingRateError) Error() string {
	return fmt.Sprintf("missing rate from commodity %d to %d on %s", e.FromID, e.ToID, e.On.Format(time.DateOnly))
}

func (e *MissingRateError) Is(target error) bool { return target == ErrMissingRate }

// Rates looks up exchange rates. BaseID is the base currency, used as the
// bridge between two commodities with no price between them.
type Rates struct {
	Prices PriceSource
	BaseID int64
}

// Rate returns units of to per 1 unit of from on the given date: same
// commodity, then direct price, then inverse price, then through the base
// currency. It fails with a MissingRateError when none is found.
func (r Rates) Rate(ctx context.Context, from, to int64, on time.Time) (*big.Rat, error) {
	if from == to {
		return big.NewRat(1, 1), nil
	}
	if v, ok, err := r.pair(ctx, from, to, on); err != nil || ok {
		return v, err
	}
	if from != r.BaseID && to != r.BaseID {
		a, okA, err := r.pair(ctx, from, r.BaseID, on)
		if err != nil {
			return nil, err
		}
		b, okB, err := r.pair(ctx, to, r.BaseID, on)
		if err != nil {
			return nil, err
		}
		if okA && okB {
			return new(big.Rat).Quo(a, b), nil
		}
	}
	return nil, &MissingRateError{FromID: from, ToID: to, On: on}
}

// pair tries the direct price, then the inverse of the opposite price.
func (r Rates) pair(ctx context.Context, from, to int64, on time.Time) (*big.Rat, bool, error) {
	v, ok, err := r.Prices.LatestPrice(ctx, from, to, on)
	if err != nil {
		return nil, false, err
	}
	if ok {
		if v.Sign() <= 0 {
			return nil, false, fmt.Errorf("price of %d in %d is not positive", from, to)
		}
		return v, true, nil
	}
	v, ok, err = r.Prices.LatestPrice(ctx, to, from, on)
	if err != nil || !ok {
		return nil, false, err
	}
	if v.Sign() <= 0 {
		return nil, false, fmt.Errorf("price of %d in %d is not positive", to, from)
	}
	return new(big.Rat).Inv(v), true, nil
}

// Convert turns amount (minor units of from) into minor units of to at the
// rate for that date, rounding half away from zero.
func (r Rates) Convert(ctx context.Context, amount int64, from, to Commodity, on time.Time) (int64, error) {
	if from.ID == to.ID {
		return amount, nil
	}
	rate, err := r.Rate(ctx, from.ID, to.ID, on)
	if err != nil {
		return 0, err
	}
	return money.Convert(amount, from.Decimals, rate, to.Decimals)
}
