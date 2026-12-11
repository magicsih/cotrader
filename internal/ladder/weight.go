package ladder

import (
	"slices"

	"github.com/magicsih/cotrader/internal/market"
	"github.com/shopspring/decimal"
)

// Weight distributes purchase cash or sale quantity from the nearest price out.
type Weight string

const (
	WeightUniform    Weight = "uniform"
	WeightIncreasing Weight = "increasing"
	WeightDecreasing Weight = "decreasing"
)

// OrDefault gives specs without a choice the original uniform distribution.
func (w Weight) OrDefault() Weight {
	if w == "" {
		return WeightUniform
	}
	return w
}

func (w Weight) Valid() bool {
	switch w.OrDefault() {
	case WeightUniform, WeightIncreasing, WeightDecreasing:
		return true
	default:
		return false
	}
}

func (w Weight) Label() string {
	switch w.OrDefault() {
	case WeightUniform:
		return "균일비중"
	case WeightIncreasing:
		return "증가비중"
	case WeightDecreasing:
		return "감소비중"
	default:
		return string(w)
	}
}

func (w Weight) part(index, count int) int64 {
	switch w {
	case WeightIncreasing:
		return int64(index + 1)
	case WeightDecreasing:
		return int64(count - index)
	default:
		return 1
	}
}

func (w Weight) sum(count int) int64 {
	if w.OrDefault() == WeightUniform {
		return int64(count)
	}
	return int64(count * (count + 1) / 2)
}

func sizeSell(spec Spec, rungs []Rung, totalWeight decimal.Decimal) {
	step := market.Unit(spec.Venue)
	total := market.RoundQuantity(spec.Total, spec.Venue)
	unallocated := total
	type fraction struct {
		index int
		value decimal.Decimal
	}
	fractions := make([]fraction, len(rungs))
	denominator := totalWeight.Mul(step)
	for i := range rungs {
		weight := decimal.NewFromInt(spec.Weight.part(i, len(rungs)))
		units, remainder := total.Mul(weight).QuoRem(denominator, 0)
		rungs[i].Quantity = units.Mul(step)
		unallocated = unallocated.Sub(rungs[i].Quantity)
		fractions[i] = fraction{index: i, value: remainder}
	}

	// An extra unit goes to the largest fractional share. Equal shares give
	// priority to the highest price, preserving the uniform tie-break.
	slices.SortFunc(fractions, func(a, b fraction) int {
		if byValue := b.value.Cmp(a.value); byValue != 0 {
			return byValue
		}
		return b.index - a.index
	})
	for _, share := range fractions {
		if unallocated.IsZero() {
			break
		}
		rungs[share.index].Quantity = rungs[share.index].Quantity.Add(step)
		unallocated = unallocated.Sub(step)
	}
}
