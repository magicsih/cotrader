package ladder

import (
	"fmt"
	"strings"
	"testing"

	"github.com/magicsih/cotrader/internal/market"
	"github.com/shopspring/decimal"
)

func dec(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("십진수 파싱 실패 %q: %v", s, err)
	}
	return d
}

func sellSpec(t *testing.T) Spec {
	t.Helper()
	return Spec{
		Venue: market.Upbit, Symbol: "KRW-SOL", Side: market.Sell,
		Base: dec(t, "200000"), StartPct: dec(t, "0.025"), EndPct: dec(t, "0.10"),
		Rungs: 10, Total: dec(t, "20"),
	}
}

func buySpec(t *testing.T) Spec {
	t.Helper()
	return Spec{
		Venue: market.Upbit, Symbol: "KRW-SOL", Side: market.Buy,
		Base: dec(t, "100000"), StartPct: dec(t, "0.02"), EndPct: dec(t, "0.10"),
		Rungs: 5, Total: dec(t, "1000000"),
	}
}

func mustBuild(t *testing.T, spec Spec) Plan {
	t.Helper()
	plan, err := Build(spec)
	if err != nil {
		t.Fatalf("Build 실패: %v", err)
	}
	return plan
}

func TestSellRungsRiseAboveBaseAndStayOnTicks(t *testing.T) {
	plan := mustBuild(t, sellSpec(t))
	spec := plan.Spec
	for i, r := range plan.Rungs {
		if !r.Price.GreaterThan(spec.Base) {
			t.Errorf("%d번 단계 %s가 기준가 %s보다 높지 않습니다", i, r.Price, spec.Base)
		}
		if !r.Price.Equal(market.PriceTick(r.Price, spec.Venue, market.RoundUp)) {
			t.Errorf("%d번 단계 %s가 호가 단위에 맞지 않습니다", i, r.Price)
		}
		if i > 0 && !r.Price.GreaterThan(plan.Rungs[i-1].Price) {
			t.Errorf("%d번 단계 %s가 이전 단계 %s보다 높지 않습니다", i, r.Price, plan.Rungs[i-1].Price)
		}
	}
	// The ladder spans exactly the requested offsets.
	if !plan.Start.Equal(dec(t, "205000")) {
		t.Errorf("시작가 %s, want 205000", plan.Start)
	}
	if !plan.End.Equal(dec(t, "220000")) {
		t.Errorf("종료가 %s, want 220000", plan.End)
	}
}

func TestBuyRungsFallBelowBaseAndRoundDown(t *testing.T) {
	plan := mustBuild(t, buySpec(t))
	spec := plan.Spec
	for i, r := range plan.Rungs {
		if !r.Price.LessThan(spec.Base) {
			t.Errorf("%d번 단계 %s가 기준가 %s보다 낮지 않습니다", i, r.Price, spec.Base)
		}
		if !r.Price.Equal(market.PriceTick(r.Price, spec.Venue, market.RoundDown)) {
			t.Errorf("%d번 단계 %s가 호가 단위에 맞지 않습니다", i, r.Price)
		}
		if i > 0 && !r.Price.LessThan(plan.Rungs[i-1].Price) {
			t.Errorf("%d번 단계 %s가 이전 단계 %s보다 낮지 않습니다", i, r.Price, plan.Rungs[i-1].Price)
		}
	}
}

// Equal percentage steps are the whole point of geometric spacing: the gap
// between neighbours must be a constant ratio, not a constant amount.
func TestGeometricSpacingKeepsRatioConstant(t *testing.T) {
	spec := sellSpec(t)
	spec.Base = dec(t, "1000000") // large ticks would blur the check, so use a wide range
	spec.EndPct = dec(t, "1.0")
	spec.Rungs = 6
	plan := mustBuild(t, spec)

	var first float64
	for i := 1; i < len(plan.Rungs); i++ {
		ratio := plan.Rungs[i].Price.DivRound(plan.Rungs[i-1].Price, 12).InexactFloat64()
		if i == 1 {
			first = ratio
			continue
		}
		if diff := ratio - first; diff > 0.005 || diff < -0.005 {
			t.Errorf("%d번 간격 비율 %.5f가 첫 간격 %.5f과 다릅니다", i, ratio, first)
		}
	}
	// Linear spacing would give a shrinking ratio; geometric keeps it above 1.
	if first <= 1 {
		t.Errorf("간격 비율 %.5f가 1보다 크지 않습니다", first)
	}
}

// A sell sells dearest last, so the quantity that does not divide evenly must
// land on the far, dearest rungs rather than swelling the nearest one.
func TestSellSpreadsRemainderOntoTheDearestRungs(t *testing.T) {
	spec := sellSpec(t)
	spec.Total = dec(t, "20.00000007") // seven units over an even split by ten
	plan := mustBuild(t, spec)

	if got := plan.TotalQuantity(); !got.Equal(spec.Total) {
		t.Errorf("총 수량 %s, want %s", got, spec.Total)
	}
	step := market.Unit(spec.Venue)
	each := plan.Rungs[0].Quantity
	for i, r := range plan.Rungs {
		want := each
		if i >= len(plan.Rungs)-7 {
			want = each.Add(step)
		}
		if !r.Quantity.Equal(want) {
			t.Errorf("%d번 단계 수량 %s, want %s", i+1, r.Quantity, want)
		}
	}
}

// Toss trades whole shares, so an even cash split leaves a real remainder. It
// has to buy extra shares at the cheap end; piling it onto rung 1 both raised
// the average cost and put a quarter of the position on the dearest price.
func TestTossBuyPutsLeftoverCashOnTheCheapestRungs(t *testing.T) {
	spec := Spec{
		Venue: market.Toss, Symbol: "QNT", Side: market.Buy,
		Base: dec(t, "3"), StartPct: dec(t, "0.005"), EndPct: dec(t, "0.05"),
		Rungs: 20, Total: dec(t, "150"),
	}
	plan := mustBuild(t, spec)

	if plan.TotalAmount().GreaterThan(spec.Total) {
		t.Fatalf("총액 %s가 예산 %s를 넘습니다", plan.TotalAmount(), spec.Total)
	}
	nearest, furthest := plan.Rungs[0], plan.Rungs[len(plan.Rungs)-1]
	if nearest.Quantity.GreaterThan(furthest.Quantity) {
		t.Errorf("최고가 %s에 %s주, 최저가 %s에 %s주로 비싼 쪽이 더 많습니다",
			nearest.Price, nearest.Quantity, furthest.Price, furthest.Quantity)
	}
	// One share is the most any rung may differ by, so nothing is lopsided.
	low, high := plan.Rungs[0].Quantity, plan.Rungs[0].Quantity
	for _, r := range plan.Rungs {
		low, high = decimal.Min(low, r.Quantity), decimal.Max(high, r.Quantity)
	}
	if high.Sub(low).GreaterThan(decimal.NewFromInt(1)) {
		t.Errorf("단계별 수량이 %s주에서 %s주까지 벌어졌습니다", low, high)
	}
}

// A buy must never commit more cash than the operator allocated.
func TestBuyNeverExceedsBudgetAndBeatsFlatQuantity(t *testing.T) {
	spec := buySpec(t)
	plan := mustBuild(t, spec)

	if plan.TotalAmount().GreaterThan(spec.Total) {
		t.Errorf("총액 %s가 예산 %s를 넘습니다", plan.TotalAmount(), spec.Total)
	}
	// Equal cash per rung buys more at the low prices, so the average cost
	// must land below the midpoint of the price range.
	midpoint := plan.Start.Add(plan.End).DivRound(decimal.NewFromInt(2), 8)
	if !plan.AveragePrice().LessThan(midpoint) {
		t.Errorf("평균 단가 %s가 가격 구간 중앙값 %s보다 낮지 않습니다", plan.AveragePrice(), midpoint)
	}
	// Nothing is left on the table: the unspent remainder cannot buy one more
	// unit even at the cheapest rung, the last one.
	cheapest := plan.Rungs[len(plan.Rungs)-1].Price
	unspent := spec.Total.Sub(plan.TotalAmount())
	if unspent.GreaterThanOrEqual(cheapest.Mul(market.Unit(spec.Venue))) {
		t.Errorf("미사용 예산 %s로 최저가 %s에서 더 살 수 있습니다", unspent, cheapest)
	}
}

// The commission Upbit holds on top of a buy is what used to cost a ladder its
// final rung: nineteen orders went in and the twentieth was refused, because
// the whole balance had already gone into order amounts with nothing left to
// hold the fee with. The shortfall was the fee on the entire budget, which is
// smaller than one rung, so it always starved exactly the last one.
func TestBuyReservesTheCommissionItWillBeCharged(t *testing.T) {
	spec := Spec{
		Venue: market.UpbitUSDT, Symbol: "USDT-BTC", Side: market.Buy,
		Base: dec(t, "75450"), StartPct: dec(t, "0.0005"), EndPct: dec(t, "0.0155"),
		Rungs: 20, Total: dec(t, "764.3555141"), Fee: Charge{Rate: dec(t, "0.0005")},
	}
	plan := mustBuild(t, spec)

	if plan.Commitment().GreaterThan(spec.Total) {
		t.Errorf("잠기는 금액 %s가 예산 %s를 넘습니다", plan.Commitment(), spec.Total)
	}
	// Only the commission is held back. Reserving more would leave cash idle.
	if floor := spec.Total.Mul(dec(t, "0.999")); !plan.TotalAmount().GreaterThan(floor) {
		t.Errorf("주문금액 %s가 예산 %s에 비해 지나치게 적습니다", plan.TotalAmount(), spec.Total)
	}
	// Without the reserve the same budget overshoots, which was the defect.
	spec.Fee = Charge{}
	bare := mustBuild(t, spec)
	if !bare.TotalAmount().Mul(dec(t, "1.0005")).GreaterThan(spec.Total) {
		t.Error("수수료를 빼지 않으면 예산을 넘어야 하는데 넘지 않습니다")
	}
}

// A sell locks the holding as it stands and pays its commission out of the
// proceeds, so a rate must not shrink the quantity being offered.
func TestSellIgnoresTheCommission(t *testing.T) {
	spec := sellSpec(t)
	spec.Fee = Charge{Rate: dec(t, "0.0005"), PerOrder: dec(t, "100")}
	plan := mustBuild(t, spec)

	if !plan.TotalQuantity().Equal(spec.Total) {
		t.Errorf("총 수량 %s가 총량 %s와 다릅니다", plan.TotalQuantity(), spec.Total)
	}
	if !plan.Commitment().Equal(spec.Total) {
		t.Errorf("잠기는 수량 %s가 총량 %s와 다릅니다", plan.Commitment(), spec.Total)
	}
}

func TestTossQuantitiesAreWholeShares(t *testing.T) {
	for _, spec := range []Spec{
		{Venue: market.Toss, Symbol: "QQQ", Side: market.Sell, Base: dec(t, "500"),
			StartPct: dec(t, "0.01"), EndPct: dec(t, "0.10"), Rungs: 5, Total: dec(t, "23")},
		{Venue: market.Toss, Symbol: "QQQ", Side: market.Buy, Base: dec(t, "500"),
			StartPct: dec(t, "0.01"), EndPct: dec(t, "0.10"), Rungs: 5, Total: dec(t, "10000")},
	} {
		plan := mustBuild(t, spec)
		for i, r := range plan.Rungs {
			if !r.Quantity.Equal(r.Quantity.Truncate(0)) {
				t.Errorf("%s %d번 단계 수량 %s가 정수가 아닙니다", spec.Side, i, r.Quantity)
			}
			if r.Quantity.Sign() <= 0 {
				t.Errorf("%s %d번 단계 수량이 0입니다", spec.Side, i)
			}
		}
	}
}

// A wide rung count over a narrow range collapses onto the same ticks. The
// plan must merge them rather than submit duplicate prices.
func TestTickCollisionsMerge(t *testing.T) {
	spec := Spec{
		Venue: market.Upbit, Symbol: "KRW-BTC", Side: market.Sell,
		Base:     dec(t, "150000000"), // tick is 1,000 KRW up here
		StartPct: dec(t, "0.0001"), EndPct: dec(t, "0.0002"),
		Rungs: 20, Total: dec(t, "2"),
	}
	plan := mustBuild(t, spec)
	if len(plan.Rungs) >= spec.Rungs {
		t.Fatalf("중복 가격이 병합되지 않았습니다: %d개", len(plan.Rungs))
	}
	if plan.Merged() != spec.Rungs-len(plan.Rungs) {
		t.Errorf("Merged() = %d, want %d", plan.Merged(), spec.Rungs-len(plan.Rungs))
	}
	seen := map[string]bool{}
	for _, r := range plan.Rungs {
		if seen[r.Price.String()] {
			t.Errorf("중복 가격 %s", r.Price)
		}
		seen[r.Price.String()] = true
	}
}

func TestWeightDistributesBuyBudgetAndSellQuantity(t *testing.T) {
	for _, mode := range []struct {
		weight Weight
		parts  []int64
	}{
		{WeightUniform, []int64{3, 3, 3, 3, 3}},
		{WeightIncreasing, []int64{1, 2, 3, 4, 5}},
		{WeightDecreasing, []int64{5, 4, 3, 2, 1}},
	} {
		t.Run(string(mode.weight), func(t *testing.T) {
			buy := buySpec(t)
			buy.Weight, buy.Total, buy.Fee = mode.weight, dec(t, "150075"), Charge{Rate: dec(t, "0.0005")}
			buyPlan := mustBuild(t, buy)
			if buyPlan.Commitment().GreaterThan(buy.Total) {
				t.Fatalf("수수료 포함 약정액 %s > %s", buyPlan.Commitment(), buy.Total)
			}

			sell := sellSpec(t)
			sell.Venue, sell.Symbol = market.Toss, "QQQ"
			sell.Rungs, sell.Total, sell.Weight = 5, decimal.NewFromInt(15), mode.weight
			sellPlan := mustBuild(t, sell)
			for i, part := range mode.parts {
				wantCash := decimal.NewFromInt(part * 10000)
				if got := buyPlan.Rungs[i].Amount(); got.Sub(wantCash).Abs().GreaterThan(dec(t, "0.01")) {
					t.Errorf("매수 %d단계 금액 %s, want ~%s", i+1, got, wantCash)
				}
				if got := sellPlan.Rungs[i].Quantity; !got.Equal(decimal.NewFromInt(part)) {
					t.Errorf("매도 %d단계 수량 %s, want %d", i+1, got, part)
				}
			}
		})
	}
}

func TestWeightUsesMergedPriceCount(t *testing.T) {
	spec := Spec{
		Venue: market.Toss, Symbol: "QQQ", Side: market.Sell, Weight: WeightIncreasing,
		Base: dec(t, "100"), StartPct: dec(t, "0.0001"), EndPct: dec(t, "0.0002"),
		Rungs: 5, Total: dec(t, "3"),
	}
	plan := mustBuild(t, spec)
	if len(plan.Rungs) != 2 {
		t.Fatalf("호가 병합 결과 %d단계, want 2", len(plan.Rungs))
	}
	if !plan.Rungs[0].Quantity.Equal(dec(t, "1")) || !plan.Rungs[1].Quantity.Equal(dec(t, "2")) {
		t.Fatalf("호가 병합 후 비중이 1:2가 아닙니다: %+v", plan.Rungs)
	}
}

func TestCashRemainderAcrossWidelySeparatedPrices(t *testing.T) {
	rungs := []Rung{{Price: dec(t, "1000000")}, {Price: dec(t, "0.01")}}
	spreadCash(rungs, dec(t, "500000"), market.Toss)
	if !rungs[0].Quantity.IsZero() || !rungs[1].Quantity.Equal(dec(t, "50000000")) {
		t.Errorf("남은 매수 금액이 싼 단계에 배정되지 않았습니다: %+v", rungs)
	}
}

func TestWeightedSellDistributesWholeSharesByLargestRemainder(t *testing.T) {
	spec := sellSpec(t)
	spec.Venue, spec.Symbol = market.Toss, "QQQ"
	spec.Weight, spec.Rungs, spec.Total = WeightDecreasing, 5, dec(t, "7")
	plan := mustBuild(t, spec)
	for i, want := range []int64{2, 2, 1, 1, 1} {
		if got := plan.Rungs[i].Quantity; !got.Equal(decimal.NewFromInt(want)) {
			t.Errorf("%d단계 수량 %s, want %d", i+1, got, want)
		}
	}

	spec.Total = dec(t, "6")
	if _, err := Build(spec); err == nil {
		t.Fatal("최소 주문 수량을 채우지 못한 5분할이 통과했습니다")
	}
	if got := MaxRungs(spec, spec.Rungs-1); got != 4 {
		t.Errorf("최대 분할 제안 %d, want 4", got)
	}
}

// MaxRungs is what the keyboard offers, so Build must accept that count and
// reject the one above it.
func TestMaxRungsIsTheHighestBuildableCount(t *testing.T) {
	specs := map[string]Spec{
		"업비트 매도": {Venue: market.Upbit, Symbol: "KRW-SOL", Side: market.Sell, Base: dec(t, "200000"),
			StartPct: dec(t, "0.01"), EndPct: dec(t, "0.10"), Total: dec(t, "0.5")},
		"업비트 매수": {Venue: market.Upbit, Symbol: "KRW-SOL", Side: market.Buy, Base: dec(t, "200000"),
			StartPct: dec(t, "0.01"), EndPct: dec(t, "0.10"), Total: dec(t, "38000")},
		"토스 매수": {Venue: market.Toss, Symbol: "QQQ", Side: market.Buy, Base: dec(t, "500"),
			StartPct: dec(t, "0.01"), EndPct: dec(t, "0.10"), Total: dec(t, "3000")},
		"토스 매도": {Venue: market.Toss, Symbol: "QQQ", Side: market.Sell, Base: dec(t, "500"),
			StartPct: dec(t, "0.01"), EndPct: dec(t, "0.10"), Total: dec(t, "7")},
	}
	for name, spec := range specs {
		limit := MaxRungs(spec, maxRungs)
		if limit < 1 {
			t.Fatalf("%s: MaxRungs = %d", name, limit)
		}
		spec.Rungs = limit
		if _, err := Build(spec); err != nil {
			t.Errorf("%s: %d분할이 실패했습니다: %v", name, limit, err)
		}
		spec.Rungs = limit + 1
		if _, err := Build(spec); err == nil {
			t.Errorf("%s: %d분할이 통과했습니다. MaxRungs가 너무 낮습니다", name, limit+1)
		}
	}
}

func TestValidateRejectsBadSpecs(t *testing.T) {
	base := sellSpec(t)
	cases := map[string]func(*Spec){
		"알 수 없는 비중":   func(s *Spec) { s.Weight = "other" },
		"알 수 없는 시장":   func(s *Spec) { s.Venue = "binance" },
		"시장과 다른 종목":   func(s *Spec) { s.Symbol = "USDT-SOL" },
		"알 수 없는 방향":   func(s *Spec) { s.Side = "HOLD" },
		"기준가 0":       func(s *Spec) { s.Base = decimal.Zero },
		"음수 시작 오프셋":   func(s *Spec) { s.StartPct = dec(t, "-0.01") },
		"종료가 시작보다 작음": func(s *Spec) { s.EndPct = dec(t, "0.01") },
		"종료가 시작과 같음":  func(s *Spec) { s.EndPct = s.StartPct },
		"분할 0":        func(s *Spec) { s.Rungs = 0 },
		"분할 상한 초과":    func(s *Spec) { s.Rungs = maxRungs + 1 },
		"총량 0":        func(s *Spec) { s.Total = decimal.Zero },
		"음수 수수료율":     func(s *Spec) { s.Fee.Rate = dec(t, "-0.0005") },
		"음수 주문당 여유":   func(s *Spec) { s.Fee.PerOrder = dec(t, "-0.01") },
	}
	for name, mutate := range cases {
		spec := base
		mutate(&spec)
		if _, err := Build(spec); err == nil {
			t.Errorf("%s: 오류가 없습니다", name)
		}
	}
	buy := buySpec(t)
	buy.EndPct = dec(t, "1")
	if _, err := Build(buy); err == nil {
		t.Error("매수 종료 오프셋 100%: 오류가 없습니다")
	}
}

func TestSingleRungSitsAtTheStartPrice(t *testing.T) {
	spec := sellSpec(t)
	spec.Rungs = 1
	plan := mustBuild(t, spec)
	if len(plan.Rungs) != 1 {
		t.Fatalf("단계 수 %d, want 1", len(plan.Rungs))
	}
	if !plan.Rungs[0].Price.Equal(dec(t, "205000")) {
		t.Errorf("가격 %s, want 205000", plan.Rungs[0].Price)
	}
	if !plan.Rungs[0].Quantity.Equal(spec.Total) {
		t.Errorf("수량 %s, want %s", plan.Rungs[0].Quantity, spec.Total)
	}
}

// A readable dump of two realistic ladders, so the arithmetic can be reviewed
// by eye rather than only by assertion.
func TestPreviewTables(t *testing.T) {
	// The buy carries a commission because a real one always does, and the
	// reserve it forces is part of what wants reviewing by eye.
	feeBuy := buySpec(t)
	feeBuy.Fee = Charge{Rate: dec(t, "0.0005")}
	for _, spec := range []Spec{sellSpec(t), feeBuy} {
		plan := mustBuild(t, spec)
		var b strings.Builder
		fmt.Fprintf(&b, "\n%s %s · %s\n", spec.Venue.Label(), spec.Symbol, spec.Side.Label())
		fmt.Fprintf(&b, "기준가 %s · %s%% ~ %s%% · %d분할",
			spec.Base, spec.StartPct.Shift(2), spec.EndPct.Shift(2), spec.Rungs)
		if plan.Merged() > 0 {
			fmt.Fprintf(&b, " → %d개 주문(호가 중복 병합)", len(plan.Rungs))
		}
		b.WriteString("\n\n  #        가격         수량            금액\n")
		for _, r := range plan.Rungs {
			fmt.Fprintf(&b, " %2d  %12s  %12s  %14s\n",
				r.Index+1, r.Price, r.Quantity, r.Amount().Round(0))
		}
		fmt.Fprintf(&b, "\n총 수량 %s · 총액 %s · 평균가 %s\n",
			plan.TotalQuantity(), plan.TotalAmount().Round(0), plan.AveragePrice().Round(2))
		if spec.Fee.Rate.Sign() > 0 {
			fmt.Fprintf(&b, "수수료 %s · 잠기는 금액 %s · 예산 %s\n",
				plan.Commitment().Sub(plan.TotalAmount()).Round(0),
				plan.Commitment().Round(0), spec.Total)
		}
		t.Log(b.String())
	}
}

// tossCommission is what Toss charges on one US order: the rate on the
// amount, truncated to the cent. Fills read back from Toss show exactly this.
func tossCommission(t *testing.T, amount decimal.Decimal) decimal.Decimal {
	t.Helper()
	return amount.Mul(dec(t, "0.001")).Truncate(2)
}

// tossBuySpec is a synthetic Toss buy whose budget leaves less spare cash
// than the commission on it, with a 0.1% rate and a cent kept per order.
func tossBuySpec(t *testing.T) Spec {
	t.Helper()
	return Spec{
		Venue: market.Toss, Symbol: "AAPL", Side: market.Buy,
		Base: dec(t, "50"), StartPct: dec(t, "0.01"), EndPct: dec(t, "0.20"),
		Rungs: 20, Weight: WeightIncreasing, Total: dec(t, "10407"),
		Fee: Charge{Rate: dec(t, "0.001"), PerOrder: dec(t, "0.01")},
	}
}

// A Toss buy that turns the whole budget into order amounts has its last rung
// refused for insufficient buying power: Toss holds the commission on top of
// each purchase. This synthetic ladder overshoots by about nine dollars that
// way. With the commission and a cent per order set aside, every rung fits
// even if Toss rounds each order's held commission up to the cent.
func TestTossBuyReservesTheCommissionAndACentPerOrder(t *testing.T) {
	spec := tossBuySpec(t)
	spec.Fee = Charge{}

	bare := mustBuild(t, spec)
	if !bare.TotalAmount().Mul(dec(t, "1.001")).GreaterThan(spec.Total) {
		t.Fatal("수수료를 빼지 않은 계산이 예산을 넘지 않아 실패를 재현하지 못합니다")
	}

	spec.Fee = Charge{Rate: dec(t, "0.001"), PerOrder: dec(t, "0.01")}
	plan := mustBuild(t, spec)
	if len(plan.Rungs) != 20 {
		t.Fatalf("단계 %d개, want 20", len(plan.Rungs))
	}
	if plan.Commitment().GreaterThan(spec.Total) {
		t.Errorf("잠기는 금액 %s가 예산 %s를 넘습니다", plan.Commitment(), spec.Total)
	}
	charged, roundedUp := decimal.Zero, decimal.Zero
	for _, rung := range plan.Rungs {
		charged = charged.Add(rung.Amount()).Add(tossCommission(t, rung.Amount()))
		roundedUp = roundedUp.Add(rung.Amount()).Add(rung.Amount().Mul(dec(t, "0.001")).RoundCeil(2))
	}
	if roundedUp.GreaterThan(spec.Total) {
		t.Errorf("주문마다 수수료를 센트로 올려 잡으면 %s로 예산 %s를 넘습니다", roundedUp, spec.Total)
	}
	if !plan.Commitment().GreaterThanOrEqual(roundedUp) || !roundedUp.GreaterThanOrEqual(charged) {
		t.Errorf("잠기는 금액 %s가 올림 %s, 실제 수수료 %s 순서가 아닙니다", plan.Commitment(), roundedUp, charged)
	}
	// Only the commission and the cents are held back; the rest is spent.
	if idle := spec.Total.Sub(plan.Commitment()); idle.GreaterThan(plan.Rungs[len(plan.Rungs)-1].Price) {
		t.Errorf("남는 예산 %s로 최저가 단계에서 한 주 더 살 수 있습니다", idle)
	}
}

// Prices that tick rounding merged are one order, so the amount kept per
// order is kept only for the orders actually placed and the rest is spent.
func TestPerOrderReserveCountsMergedOrdersOnce(t *testing.T) {
	spec := Spec{
		Venue: market.Upbit, Symbol: "KRW-BTC", Side: market.Buy,
		Base:     dec(t, "150000000"), // tick is 1,000 KRW up here
		StartPct: dec(t, "0.0001"), EndPct: dec(t, "0.0002"),
		Rungs: 20, Total: dec(t, "1000000"),
		Fee: Charge{Rate: dec(t, "0.0005"), PerOrder: dec(t, "100")},
	}
	plan := mustBuild(t, spec)
	if plan.Merged() == 0 {
		t.Fatal("호가 병합이 일어나지 않아 확인할 수 없습니다")
	}
	if plan.Commitment().GreaterThan(spec.Total) {
		t.Errorf("잠기는 금액 %s가 예산 %s를 넘습니다", plan.Commitment(), spec.Total)
	}
	// Quantities are fine enough here that only rounding dust stays unspent.
	if idle := spec.Total.Sub(plan.Commitment()); idle.GreaterThan(dec(t, "10")) {
		t.Errorf("병합된 주문 몫까지 남겨 %s원이 쓰이지 않았습니다", idle)
	}
}

// A budget too small to cover the reserve per order leaves nothing to spend
// rather than a negative amount.
func TestPerOrderReserveLargerThanTheBudgetBuildsNothing(t *testing.T) {
	spec := buySpec(t)
	spec.Fee = Charge{PerOrder: dec(t, "300000")}
	if _, err := Build(spec); err == nil {
		t.Fatal("예산보다 큰 주문당 여유로 사다리가 만들어졌습니다")
	}
}

// Workable is the list the rung keyboard offers. Every count on it must build
// and every count left off it must not, whatever the weight.
func TestWorkableListsExactlyTheBuildableCounts(t *testing.T) {
	uniform := tossBuySpec(t)
	uniform.Weight = WeightUniform
	specs := map[string]Spec{
		"토스 증가비중 매수": tossBuySpec(t),
		"토스 균일비중 매수": uniform,
		"업비트 감소비중 매도": {Venue: market.Upbit, Symbol: "KRW-SOL", Side: market.Sell,
			Base: dec(t, "200000"), StartPct: dec(t, "0.01"), EndPct: dec(t, "0.10"),
			Weight: WeightDecreasing, Total: dec(t, "0.5")},
		"좁은 구간 호가 병합": {Venue: market.Upbit, Symbol: "KRW-BTC", Side: market.Sell,
			Base: dec(t, "150000000"), StartPct: dec(t, "0.0001"), EndPct: dec(t, "0.0002"),
			Total: dec(t, "2")},
	}
	for name, spec := range specs {
		counts := Workable(spec)
		if len(counts) == 0 {
			t.Fatalf("%s: 가능한 분할 수가 없습니다", name)
		}
		listed := map[int]bool{}
		for i, count := range counts {
			if i > 0 && count <= counts[i-1] {
				t.Errorf("%s: 오름차순이 아닙니다: %v", name, counts)
			}
			listed[count] = true
		}
		for count := 1; count <= maxRungs; count++ {
			spec.Rungs = count
			_, err := Build(spec)
			if listed[count] != (err == nil) {
				t.Errorf("%s: %d분할 목록 포함 %v, 계산 오류 %v", name, count, listed[count], err)
			}
		}
		if got, want := MaxRungs(spec, maxRungs), counts[len(counts)-1]; got != want {
			t.Errorf("%s: MaxRungs %d, 목록 최댓값 %d", name, got, want)
		}
	}
}

// A weight that starves the nearest rung caps the count well below what the
// same budget allows when split evenly.
func TestIncreasingWeightCapsTheCountBelowUniform(t *testing.T) {
	spec := tossBuySpec(t)
	spec.Weight = WeightUniform
	uniform := Workable(spec)
	spec.Weight = WeightIncreasing
	increasing := Workable(spec)
	if uniform[len(uniform)-1] != maxRungs {
		t.Errorf("균일비중 최대 %d, want %d", uniform[len(uniform)-1], maxRungs)
	}
	if top := increasing[len(increasing)-1]; top != 20 {
		t.Errorf("증가비중 최대 %d, want 20", top)
	}
}
