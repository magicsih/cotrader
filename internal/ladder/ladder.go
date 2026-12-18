// Package ladder turns one "spread my order across a price range" request into
// the exact list of limit orders to submit. It is pure arithmetic: no broker,
// no database, no clock.
package ladder

import (
	"fmt"
	"math"

	"github.com/magicsih/cotrader/internal/market"
	"github.com/shopspring/decimal"
)

// maxRungs caps how many orders one ladder may hold, whatever the budget.
const maxRungs = 50

// divPlaces is the working precision for intermediate cash arithmetic. Every
// quantity derived from it is truncated to the venue unit straight afterwards.
const divPlaces = 18

// Spec is one ladder request, as assembled by the Telegram buttons.
type Spec struct {
	Venue  market.Venue
	Symbol string
	Side   market.Side

	// Base is the reference price: last trade, average cost, or a typed value.
	Base decimal.Decimal
	// StartPct and EndPct are fractions away from Base, so 0.025 means 2.5%.
	// A sell ladder runs above Base and a buy ladder below it.
	StartPct decimal.Decimal
	EndPct   decimal.Decimal

	Rungs  int
	Weight Weight
	// Total is the quantity to sell, or the cash to spend when buying.
	Total decimal.Decimal
	// Fee is what the venue holds on top of a purchase. It has to be taken out
	// of the budget before the cash is divided because the venue holds it the
	// moment the order is placed, not when it fills. A sell leaves it empty:
	// there the commission comes out of the proceeds and the holding is locked
	// exactly as it stands.
	Fee Charge
}

// Charge is the commission a venue holds on top of each purchase.
type Charge struct {
	// Rate is a fraction of the order amount, so 0.0005 means 0.05%.
	Rate decimal.Decimal
	// PerOrder is set aside once for every order besides the rate. A venue
	// that works the commission out per order in whole cents may hold up to a
	// cent more than the rate on each one, and a ladder of many orders has to
	// leave room for all of those cents.
	PerOrder decimal.Decimal
}

// budget is the cash a buy ladder of the given number of orders may turn into
// order amounts. The venue also holds the commission on each purchase. The
// count is the one left after tick rounding merged prices, the same one the
// commitment is counted with, so no cent is kept for an order never placed.
// The division truncates so the combined orders and commission can never
// round up past Total.
func (s Spec) budget(orders int) decimal.Decimal {
	if s.Side != market.Buy {
		return s.Total
	}
	cash := s.Total.Sub(s.Fee.PerOrder.Mul(decimal.NewFromInt(int64(orders))))
	if cash.Sign() <= 0 {
		return decimal.Zero
	}
	budget, _ := cash.QuoRem(decimal.NewFromInt(1).Add(s.Fee.Rate), divPlaces)
	return budget
}

// Rung is a single limit order in the ladder, numbered from the price nearest
// Base outwards.
type Rung struct {
	Index    int
	Price    decimal.Decimal
	Quantity decimal.Decimal
}

// Amount is the cash this rung commits if it fills completely.
func (r Rung) Amount() decimal.Decimal { return r.Price.Mul(r.Quantity) }

// Plan is a fully priced and sized ladder, ready to preview or submit.
type Plan struct {
	Spec  Spec
	Start decimal.Decimal
	End   decimal.Decimal
	Rungs []Rung
	// Requested is the rung count asked for before tick rounding merged any.
	Requested int
}

// Merged counts rungs that collapsed because tick rounding gave them the same
// price. The preview shows this so the operator is not surprised by the count.
func (p Plan) Merged() int { return p.Requested - len(p.Rungs) }

// TotalQuantity is the quantity across every rung.
func (p Plan) TotalQuantity() decimal.Decimal {
	sum := decimal.Zero
	for _, r := range p.Rungs {
		sum = sum.Add(r.Quantity)
	}
	return sum
}

// TotalAmount is the cash across every rung if all of them fill.
func (p Plan) TotalAmount() decimal.Decimal {
	sum := decimal.Zero
	for _, r := range p.Rungs {
		sum = sum.Add(r.Amount())
	}
	return sum
}

// Commitment is what the venue takes out of the account once every rung is
// sent: the quantity on a sell, and the cash plus the commission held on top
// on a buy. This, rather than the order amount, is the figure that has to fit
// in the balance. The amount set aside per order is counted in full, so this
// is the most the venue can hold.
func (p Plan) Commitment() decimal.Decimal {
	if p.Spec.Side == market.Sell {
		return p.TotalQuantity()
	}
	reserve := p.Spec.Fee.PerOrder.Mul(decimal.NewFromInt(int64(len(p.Rungs))))
	return p.TotalAmount().Mul(decimal.NewFromInt(1).Add(p.Spec.Fee.Rate)).Add(reserve)
}

// AveragePrice is the quantity-weighted price of a complete fill.
func (p Plan) AveragePrice() decimal.Decimal {
	quantity := p.TotalQuantity()
	if quantity.Sign() <= 0 {
		return decimal.Zero
	}
	return p.TotalAmount().DivRound(quantity, divPlaces)
}

// bounds are the untouched first and last prices of the ladder.
func (s Spec) bounds() (start, end decimal.Decimal) {
	one := decimal.NewFromInt(1)
	if s.Side == market.Sell {
		return s.Base.Mul(one.Add(s.StartPct)), s.Base.Mul(one.Add(s.EndPct))
	}
	return s.Base.Mul(one.Sub(s.StartPct)), s.Base.Mul(one.Sub(s.EndPct))
}

// Validate reports why a spec cannot become a ladder, before any pricing work.
func (s Spec) Validate() error {
	if !s.Venue.Valid() {
		return fmt.Errorf("알 수 없는 시장입니다: %q", s.Venue)
	}
	if err := market.ValidateSymbol(s.Venue, s.Symbol); err != nil {
		return err
	}
	if !s.Side.Valid() {
		return fmt.Errorf("매수 또는 매도만 지원합니다: %q", s.Side)
	}
	if s.Base.Sign() <= 0 {
		return fmt.Errorf("기준가는 0보다 커야 합니다")
	}
	if s.StartPct.Sign() < 0 {
		return fmt.Errorf("시작 오프셋은 음수일 수 없습니다")
	}
	if !s.EndPct.GreaterThan(s.StartPct) {
		return fmt.Errorf("종료 오프셋은 시작 오프셋보다 커야 합니다")
	}
	if s.Side == market.Buy && s.EndPct.GreaterThanOrEqual(decimal.NewFromInt(1)) {
		return fmt.Errorf("매수 종료 오프셋은 100%% 미만이어야 합니다")
	}
	if s.Rungs < 1 || s.Rungs > maxRungs {
		return fmt.Errorf("분할 수는 1 이상 %d 이하여야 합니다", maxRungs)
	}
	if s.Total.Sign() <= 0 {
		return fmt.Errorf("주문 총량은 0보다 커야 합니다")
	}
	if !s.Weight.Valid() {
		return fmt.Errorf("알 수 없는 주문 비중입니다: %q", s.Weight)
	}
	if s.Fee.Rate.Sign() < 0 || s.Fee.PerOrder.Sign() < 0 {
		return fmt.Errorf("수수료는 음수일 수 없습니다")
	}
	return nil
}

// Workable lists, in ascending order, every requested count Build accepts for
// the spec, whatever count the spec itself asks for. Rounding and tick
// collisions can make adjacent counts behave differently, so each count is
// actually built rather than inferred from its neighbours.
func Workable(spec Spec) []int {
	var counts []int
	for count := 1; count <= maxRungs; count++ {
		spec.Rungs = count
		if _, err := Build(spec); err == nil {
			counts = append(counts, count)
		}
	}
	return counts
}

// MaxRungs finds the highest requested count up to limit that Build accepts.
func MaxRungs(spec Spec, limit int) int {
	best := 0
	for _, count := range Workable(spec) {
		if count <= limit {
			best = count
		}
	}
	return best
}

// Build prices and sizes the ladder. Rungs are ordered from the price nearest
// Base outwards, which is also the order they are submitted in.
func Build(spec Spec) (Plan, error) {
	if err := spec.Validate(); err != nil {
		return Plan{}, err
	}
	start, end := spec.bounds()
	snapped := snap(geometric(start, end, spec.Rungs), spec.Venue, spec.Side.Rounding())
	if len(snapped) == 0 {
		return Plan{}, fmt.Errorf("호가 단위로 정리한 가격이 없습니다")
	}

	rungs, err := size(spec, snapped)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Spec:      spec,
		Start:     snapped[0],
		End:       snapped[len(snapped)-1],
		Rungs:     rungs,
		Requested: spec.Rungs,
	}, nil
}

// geometric spaces n prices between start and end on a ratio scale, so each
// step is the same percentage rather than the same amount. The endpoints are
// carried through exactly; only the interior uses float math, and every value
// is snapped to a tick immediately afterwards.
func geometric(start, end decimal.Decimal, n int) []decimal.Decimal {
	if n <= 1 {
		return []decimal.Decimal{start}
	}
	out := make([]decimal.Decimal, n)
	out[0] = start
	out[n-1] = end
	ratio := end.DivRound(start, divPlaces).InexactFloat64()
	for i := 1; i < n-1; i++ {
		exponent := float64(i) / float64(n-1)
		out[i] = start.Mul(decimal.NewFromFloat(math.Pow(ratio, exponent)))
	}
	return out
}

// snap puts every price on the venue's tick grid and drops duplicates. The
// input is monotonic and tick rounding preserves that, so equal prices are
// always adjacent.
func snap(raw []decimal.Decimal, venue market.Venue, mode market.Rounding) []decimal.Decimal {
	out := make([]decimal.Decimal, 0, len(raw))
	for _, price := range raw {
		tick := market.PriceTick(price, venue, mode)
		if tick.Sign() <= 0 {
			continue
		}
		if len(out) > 0 && out[len(out)-1].Equal(tick) {
			continue
		}
		out = append(out, tick)
	}
	return out
}

// size splits purchase cash or sale quantity across the distinct prices.
func size(spec Spec, prices []decimal.Decimal) ([]Rung, error) {
	rungs := make([]Rung, len(prices))
	for i, price := range prices {
		rungs[i] = Rung{Index: i, Price: price}
	}

	totalWeight := decimal.NewFromInt(spec.Weight.sum(len(rungs)))
	if spec.Side == market.Sell {
		sizeSell(spec, rungs, totalWeight)
	} else {
		budget := spec.budget(len(rungs))
		spent := decimal.Zero
		for i := range rungs {
			weight := decimal.NewFromInt(spec.Weight.part(i, len(rungs)))
			// Divide by price times total weight so only the tradeable
			// quantity is rounded, even when the cash share repeats.
			rungs[i].Quantity = market.QuantityFor(
				budget.Mul(weight), rungs[i].Price.Mul(totalWeight), spec.Venue)
			spent = spent.Add(rungs[i].Amount())
		}
		spreadCash(rungs, budget.Sub(spent), spec.Venue)
	}

	for _, rung := range rungs {
		if !market.OrderSizeValid(rung.Quantity, rung.Price, spec.Venue) {
			return nil, fmt.Errorf("%d번째 단계가 %s 최소 주문 조건에 미달합니다",
				rung.Index+1, spec.Venue.Label())
		}
	}
	return rungs, nil
}

// spreadCash buys extra units cheapest first. It groups complete passes so a
// wide price range cannot need millions of iterations to spend the remainder.
func spreadCash(rungs []Rung, cash decimal.Decimal, venue market.Venue) {
	step := market.Unit(venue)
	type pricedUnit struct {
		index int
		cost  decimal.Decimal
	}
	active := make([]pricedUnit, 0, len(rungs))
	for i := len(rungs) - 1; i >= 0; i-- {
		cost := rungs[i].Price.Mul(step)
		if cost.LessThanOrEqual(cash) {
			active = append(active, pricedUnit{index: i, cost: cost})
		}
	}
	for len(active) > 0 {
		passCost := decimal.Zero
		for _, unit := range active {
			passCost = passCost.Add(unit.cost)
		}
		passes, remainder := cash.QuoRem(passCost, 0)
		units := passes.Mul(step)
		next := active[:0]
		for _, unit := range active {
			quantity := units
			if unit.cost.LessThanOrEqual(remainder) {
				quantity = quantity.Add(step)
				remainder = remainder.Sub(unit.cost)
				next = append(next, unit)
			}
			rungs[unit.index].Quantity = rungs[unit.index].Quantity.Add(quantity)
		}
		// A price skipped in the partial pass stays unaffordable.
		active, cash = next, remainder
	}
}

// State is where a ladder sits in its life.
type State string

const (
	// StateDraft is a ladder being assembled through the Telegram keyboard.
	// It holds no orders and nothing has been sent.
	StateDraft State = "DRAFT"
	// StatePlacing means orders are being submitted one rung at a time.
	StatePlacing State = "PLACING"
	// StateOpen means every rung that was going to be sent has been sent and
	// at least one is still working at the exchange.
	StateOpen State = "OPEN"
	// StateDone means no rung is active any more.
	StateDone State = "DONE"
	// StateCanceled means the operator withdrew the ladder.
	StateCanceled State = "CANCELED"
	// StateFailed means submission stopped part-way and needs a decision.
	StateFailed State = "FAILED"
)

// States lists every ladder state.
func States() []State {
	return []State{StateDraft, StatePlacing, StateOpen, StateDone, StateCanceled, StateFailed}
}

// Live reports whether the ladder still needs reconciling.
func (s State) Live() bool { return s == StatePlacing || s == StateOpen || s == StateFailed }

// Label is the Korean display name shown in Telegram.
func (s State) Label() string {
	switch s {
	case StateDraft:
		return "작성 중"
	case StatePlacing:
		return "전송 중"
	case StateOpen:
		return "대기"
	case StateDone:
		return "종료"
	case StateCanceled:
		return "취소"
	case StateFailed:
		return "중단"
	}
	return string(s)
}

// Basis is what the ladder's reference price was taken from.
type Basis string

const (
	// BasisQuote anchors the ladder to the current market price.
	BasisQuote Basis = "quote"
	// BasisAverage anchors it to the position's average cost.
	BasisAverage Basis = "average"
	// BasisManual anchors it to a price the operator typed.
	BasisManual Basis = "manual"
)

// Label is the Korean display name shown in Telegram.
func (b Basis) Label() string {
	switch b {
	case BasisQuote:
		return "현재가"
	case BasisAverage:
		return "평단"
	case BasisManual:
		return "직접 입력"
	}
	return string(b)
}
