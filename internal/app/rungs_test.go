package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/magicsih/cotrader/internal/accounts"
	"github.com/magicsih/cotrader/internal/ladder"
	"github.com/magicsih/cotrader/internal/market"
	"github.com/magicsih/cotrader/internal/store"
	"github.com/magicsih/cotrader/internal/telegram"
	"github.com/magicsih/cotrader/internal/toss"
	"github.com/shopspring/decimal"
)

// rungButtons maps each split-count button on a screen to its label.
func rungButtons(s screen) map[int]string {
	out := map[int]string{}
	for _, row := range s.keyboard {
		for _, button := range row {
			data, _ := button["callback_data"].(string)
			parts := strings.Split(data, ":")
			if len(parts) != 4 || parts[0] != "l" || parts[2] != "n" {
				continue
			}
			var count int
			if _, err := fmt.Sscan(parts[3], &count); err == nil {
				out[count], _ = button["text"].(string)
			}
		}
	}
	return out
}

// The total is asked before the split, because which splits are possible
// depends on it. Changing the total asks for the split again; changing only
// the split keeps the total.
func TestTotalIsAskedBeforeTheSplit(t *testing.T) {
	a, db, _ := harness(t)
	ctx := context.Background()

	draft := draftAt(t, db, "total")
	if draft.Step() != "total" || draft.Rungs != 0 {
		t.Fatalf("종료 오프셋 다음 단계 %q, 분할 %d", draft.Step(), draft.Rungs)
	}
	if err := a.setField(ctx, 1234, compact(draft.ID), "q", "1"); err != nil {
		t.Fatal(err)
	}
	loaded, _ := db.Ladder(ctx, draft.ID)
	if loaded.Step() != "rungs" || !loaded.Total.Equal(dec(t, "20")) {
		t.Fatalf("총량 다음 단계 %q, 총량 %s", loaded.Step(), loaded.Total)
	}

	preview := draftAt(t, db, "preview")
	if err := a.setField(ctx, 1234, compact(preview.ID), "back", "rungs"); err != nil {
		t.Fatal(err)
	}
	loaded, _ = db.Ladder(ctx, preview.ID)
	if loaded.Step() != "rungs" || !loaded.Total.Equal(dec(t, "20")) {
		t.Errorf("분할 수 변경 뒤 단계 %q, 총량 %s", loaded.Step(), loaded.Total)
	}
	if err := a.setField(ctx, 1234, compact(preview.ID), "n", "10"); err != nil {
		t.Fatal(err)
	}
	if err := a.setField(ctx, 1234, compact(preview.ID), "back", "total"); err != nil {
		t.Fatal(err)
	}
	loaded, _ = db.Ladder(ctx, preview.ID)
	if loaded.Step() != "total" || loaded.Rungs != 0 {
		t.Errorf("총량 변경 뒤 단계 %q, 분할 %d", loaded.Step(), loaded.Rungs)
	}
}

// The split keyboard offers only counts the budget can actually carry, names
// the largest one, and works it out again when the weight changes.
func TestSplitKeyboardOffersOnlyWorkableCounts(t *testing.T) {
	a, db, _ := harness(t)
	ctx := context.Background()
	draft := draftAt(t, db, "rungs")
	// 0.1 SOL near 205,000 KRW holds four orders of at least 5,000 KRW.
	draft.Total = dec(t, "0.1")
	if err := db.SaveLadder(ctx, draft); err != nil {
		t.Fatal(err)
	}

	s, err := a.draftScreen(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	buttons := rungButtons(s)
	if len(buttons) != 2 || buttons[3] != "3분할" || buttons[4] != "최대 4분할" {
		t.Fatalf("균일비중 분할 버튼 %v, want 3분할과 최대 4분할", buttons)
	}
	if !mentions(s, "최대 4분할") {
		t.Error("가능한 최대 분할 수 안내가 없습니다")
	}

	if err := a.setField(ctx, 1234, compact(draft.ID), "w", string(ladder.WeightIncreasing)); err != nil {
		t.Fatal(err)
	}
	loaded, _ := db.Ladder(ctx, draft.ID)
	if loaded.Step() != "rungs" || loaded.Weight != ladder.WeightIncreasing {
		t.Fatalf("비중 변경 뒤 단계 %q, 비중 %q", loaded.Step(), loaded.Weight)
	}
	s, err = a.draftScreen(ctx, loaded)
	if err != nil {
		t.Fatal(err)
	}
	if buttons := rungButtons(s); len(buttons) != 1 || buttons[2] != "최대 2분할" {
		t.Errorf("증가비중 분할 버튼 %v, want 최대 2분할", buttons)
	}

	loaded.Total = dec(t, "0.01")
	s, err = a.rungsScreen(ctx, loaded)
	if err != nil {
		t.Fatal(err)
	}
	if len(rungButtons(s)) != 0 || !mentions(s, "최소 주문") {
		t.Error("어떤 분할도 불가능한데 안내 없이 버튼이 표시되었습니다")
	}
}

// Every count on the keyboard must survive the round trip into a preview that
// can be sent, including the largest.
func TestOfferedCountsBuildAPreview(t *testing.T) {
	a, db, _ := harness(t)
	ctx := context.Background()
	draft := draftAt(t, db, "rungs")
	s, err := a.draftScreen(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	buttons := rungButtons(s)
	if buttons[50] != "최대 50분할" {
		t.Fatalf("20 SOL 균일비중은 50분할까지 가능해야 합니다: %v", buttons)
	}
	for _, count := range []int{3, 5, 10, 15, 20, 30, 40} {
		if buttons[count] == "" {
			t.Errorf("%d분할 버튼이 없습니다", count)
		}
	}
	draft.Rungs = 50
	preview, err := a.previewScreen(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if rows := countRows(preview); rows != 50 {
		t.Errorf("미리보기 %d단계, want 50", rows)
	}
	// Telegram refuses a rich message of more than 500 blocks, and table
	// rows count towards it.
	if blocks := countBlocks(preview.blocks); blocks > 500 {
		t.Errorf("미리보기 블록 %d개가 텔레그램 한도 500을 넘습니다", blocks)
	}
}

func countBlocks(blocks []telegram.Block) int {
	total := 0
	for _, block := range blocks {
		total++
		if cells, ok := block["cells"].([]any); ok {
			total += len(cells)
		}
		if inner, ok := block["blocks"].([]telegram.Block); ok {
			total += countBlocks(inner)
		}
	}
	return total
}

// tossStub answers the Toss calls a buy preview and its submission make. A
// failing commission endpoint stands for a rate that could not be read.
func tossStub(t *testing.T, commissionFails bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth2/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "token", "expires_in": 3600})
		case "/api/v1/commissions":
			if commissionFails {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "internal-error"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": []map[string]any{
				{"marketCountry": "KR", "commissionRate": "0.00015"},
				{"marketCountry": "US", "commissionRate": "0.001"},
			}})
		case "/api/v1/market-calendar/US":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{
				"2026-12-18": map[string]any{"date": "2026-12-18",
					"regularMarket": map[string]string{
						"startTime": "2026-12-18T14:30:00Z", "endTime": "2026-12-18T21:00:00Z"}},
			}})
		default:
			t.Errorf("예상하지 않은 토스 요청 %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// tossBuy is a synthetic Toss buy that loses its twentieth rung unless the
// commission is set aside, set up against a cached buying power equal to its
// budget.
func tossBuy(t *testing.T, commissionFails bool) (*App, *store.DB, *store.Ladder, *recordingExchange) {
	t.Helper()
	a, db, _ := harness(t)
	ctx := context.Background()
	srv := tossStub(t, commissionFails)
	a.Settings.TossClientID, a.Settings.TossClientSecret = "client-id", "client-secret"
	a.Settings.TossAccountSeq = "seq-1"
	a.Settings.Orders[market.Toss] = true
	a.Accounts.Toss = toss.New(a.Settings, toss.Options{BaseURL: srv.URL, HTTP: srv.Client()})
	a.Now = func() time.Time { return time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC) }
	record := accounts.Record[toss.Snapshot]{
		Value:     &toss.Snapshot{CashUSD: dec(t, "10407"), CommissionRate: dec(t, "0.001")},
		CheckedAt: time.Now().UTC(),
	}
	if err := db.PutState(ctx, "toss_account", record); err != nil {
		t.Fatal(err)
	}
	exchange := &recordingExchange{}
	a.Orders.Exchanges[market.Toss] = exchange

	draft := draftAt(t, db, "preview")
	draft.Venue, draft.Symbol, draft.Side = market.Toss, "AAPL", market.Buy
	draft.Basis, draft.BasePrice = ladder.BasisManual, dec(t, "50")
	draft.StartPct, draft.EndPct = dec(t, "0.01"), dec(t, "0.20")
	draft.Rungs, draft.Weight, draft.Total = 20, ladder.WeightIncreasing, dec(t, "10407")
	if err := db.SaveLadder(ctx, draft); err != nil {
		t.Fatal(err)
	}
	return a, db, draft, exchange
}

// The ladder that would lose its last rung fits whole: the preview shows the
// commission held on top and passes the cash check, and all twenty orders go
// out with room for the commission even if Toss rounds each one up.
func TestTossBuyKeepsRoomForTheCommission(t *testing.T) {
	a, db, draft, exchange := tossBuy(t, false)
	ctx := context.Background()

	preview, err := a.previewScreen(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if countRows(preview) != 20 {
		t.Fatalf("미리보기 %d단계, want 20", countRows(preview))
	}
	if mentions(preview, "가용 현금") || mentions(preview, "확인이 필요합니다") {
		t.Fatalf("수수료를 확보했는데 경고가 표시되었습니다: %+v", preview.blocks)
	}
	if !mentions(preview, "수수료 최대") || !mentions(preview, "잠기는 금액 최대") {
		t.Error("토스 매수에 수수료와 잠기는 금액이 표시되지 않았습니다")
	}

	var send string
	walk(t, preview, func(data string) {
		if strings.HasPrefix(data, "go:") {
			send = data
		}
	})
	if send == "" {
		t.Fatal("전송 버튼이 없습니다")
	}
	if err := a.onButton(ctx, &telegram.CallbackQuery{
		Data: send, Message: &telegram.Message{MessageID: 1234, Date: a.now().Unix()},
	}); err != nil {
		t.Fatal(err)
	}
	if len(exchange.requests) != 20 {
		t.Fatalf("전송 요청 %d건, want 20", len(exchange.requests))
	}
	held := decimal.Zero
	for _, req := range exchange.requests {
		amount := req.Price.Mul(req.Quantity)
		held = held.Add(amount).Add(amount.Mul(dec(t, "0.001")).RoundCeil(2))
	}
	if held.GreaterThan(draft.Total) {
		t.Errorf("주문마다 수수료를 올려 잡으면 %s로 예산 %s를 넘습니다", held, draft.Total)
	}
	loaded, _ := db.Ladder(ctx, draft.ID)
	if loaded.State != ladder.StateOpen {
		t.Errorf("사다리 상태 %s, want OPEN", loaded.State)
	}
}

// Without the rate a buy cannot be divided safely, so neither the split
// keyboard nor the preview may lead to an order.
func TestTossBuyWithoutACommissionRateIsHeldBack(t *testing.T) {
	a, _, draft, exchange := tossBuy(t, true)
	ctx := context.Background()

	preview, err := a.previewScreen(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	walk(t, preview, func(data string) {
		if strings.HasPrefix(data, "go:") {
			t.Error("수수료율을 모르는데 전송 버튼이 표시되었습니다")
		}
	})
	if !mentions(preview, "수수료율을 확인하지 못해") {
		t.Error("미리보기에 수수료율 조회 실패 안내가 없습니다")
	}

	draft.Rungs = 0
	keyboard, err := a.rungsScreen(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if len(rungButtons(keyboard)) != 0 || !mentions(keyboard, "수수료율을 확인하지 못해") {
		t.Error("분할 수 화면이 수수료율 없이 분할을 제시했습니다")
	}

	if err := a.submitDraft(ctx, 1234, compact(draft.ID), ladder.WeightIncreasing,
		&telegram.Message{MessageID: 1234, Date: a.now().Unix()}); err != nil {
		t.Fatal(err)
	}
	if len(exchange.requests) != 0 {
		t.Errorf("수수료율 없이 주문 %d건을 보냈습니다", len(exchange.requests))
	}
}
