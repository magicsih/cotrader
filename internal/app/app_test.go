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
	"github.com/magicsih/cotrader/internal/broker"
	"github.com/magicsih/cotrader/internal/config"
	"github.com/magicsih/cotrader/internal/ids"
	"github.com/magicsih/cotrader/internal/ladder"
	"github.com/magicsih/cotrader/internal/market"
	"github.com/magicsih/cotrader/internal/orders"
	"github.com/magicsih/cotrader/internal/store"
	"github.com/magicsih/cotrader/internal/store/storetest"
	"github.com/magicsih/cotrader/internal/telegram"
	"github.com/magicsih/cotrader/internal/toss"
	"github.com/magicsih/cotrader/internal/transfers"
	"github.com/magicsih/cotrader/internal/upbit"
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

// harness builds an app over a real database and a stub Telegram, with the
// account cache seeded so screens can render without live exchange clients.
func harness(t *testing.T) (*App, *store.DB, *[]map[string]any) {
	t.Helper()
	db := storetest.Fresh(t)
	var sent []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent = append(sent, body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "result": map[string]any{"message_id": 1234},
		})
	}))
	t.Cleanup(srv.Close)

	settings := &config.Settings{
		DatabaseURL: "mysql://example", TelegramToken: "token", TelegramChatID: 42,
		UpbitAccountLabel: "코트레이더 포켓", Orders: map[market.Venue]bool{},
	}
	service := &accounts.Service{DB: db, Settings: settings}
	seedPocket(t, db)

	return &App{
		Settings:  settings,
		DB:        db,
		Bot:       telegram.New(settings.TelegramToken, 42, telegram.Options{BaseURL: srv.URL, HTTP: srv.Client()}),
		Accounts:  service,
		Orders:    &orders.Executor{DB: db, Exchanges: orders.Exchanges{}},
		Transfers: &transfers.Service{DB: db, Settings: settings},
		Now:       func() time.Time { return time.Date(2026, 9, 12, 3, 0, 0, 0, time.UTC) },
	}, db, &sent
}

// seedPocket writes a cached Upbit reading so the screens have holdings to
// offer without calling an exchange.
func seedPocket(t *testing.T, db *store.DB) {
	t.Helper()
	snapshot := &upbit.Snapshot{
		Label: "코트레이더 포켓", Venue: market.Upbit, Currency: "KRW",
		CashAvailable: dec(t, "1000000"),
		Balances: []upbit.Balance{
			{Currency: "KRW", Balance: dec(t, "1000000"), UnitCurrency: "KRW"},
			{Currency: "SOL", Balance: dec(t, "20"), AvgBuyPrice: dec(t, "190000"), UnitCurrency: "KRW"},
		},
		CheckedAt: time.Now().UTC(),
	}
	record := accounts.Record[upbit.Snapshot]{Value: snapshot, CheckedAt: time.Now().UTC()}
	if err := db.PutState(context.Background(), "upbit_account", record); err != nil {
		t.Fatalf("포켓 캐시 저장 실패: %v", err)
	}
}

func draftAt(t *testing.T, db *store.DB, step string) *store.Ladder {
	t.Helper()
	draft := &store.Ladder{
		ID: ids.New(), Venue: market.Upbit, Side: market.Sell, State: ladder.StateDraft,
		StartPct: store.Unset, EndPct: store.Unset,
	}
	fill := []struct {
		step  string
		apply func()
	}{
		{"symbol", func() { draft.Symbol = "KRW-SOL" }},
		{"basis", func() { draft.Basis, draft.BasePrice = ladder.BasisQuote, dec(t, "200000") }},
		{"start", func() { draft.StartPct = dec(t, "0.025") }},
		{"end", func() { draft.EndPct = dec(t, "0.1") }},
		{"rungs", func() { draft.Rungs = 10 }},
		{"total", func() { draft.Total = dec(t, "20") }},
	}
	for _, entry := range fill {
		if entry.step == step {
			break
		}
		entry.apply()
	}
	if err := db.SaveLadder(context.Background(), draft); err != nil {
		t.Fatalf("초안 저장 실패: %v", err)
	}
	return draft
}

func walk(t *testing.T, s screen, check func(data string)) {
	t.Helper()
	for _, row := range s.keyboard {
		for _, button := range row {
			if data, ok := button["callback_data"].(string); ok {
				check(data)
			}
		}
	}
}

// A callback_data over the Bot API limit makes a button silently do nothing.
// On an order screen that is worse than an error, so every screen is walked.
func TestEveryButtonFitsTheCallbackLimit(t *testing.T) {
	a, db, _ := harness(t)
	ctx := context.Background()

	screens := map[string]screen{
		"메뉴":    a.menuScreen(),
		"매수 시작": a.sideScreen(market.Buy),
		"매도 시작": a.sideScreen(market.Sell),
		"도움말":   a.helpScreen(),
		"전체 취소": a.cancelAllScreen(),
	}
	for _, step := range []string{"symbol", "basis", "start", "end", "rungs", "total", "preview"} {
		draft := draftAt(t, db, step)
		s, err := a.draftScreen(ctx, draft)
		if err != nil {
			t.Fatalf("%s 화면 실패: %v", step, err)
		}
		screens["초안 "+step] = s
	}
	entry := draftAt(t, db, "preview")
	entry.EntryField, entry.EntryValue = "total", "12.3456"
	screens["숫자판"] = a.keypadScreen(entry)

	for name, s := range screens {
		walk(t, s, func(data string) {
			if len(data) > telegram.CallbackLimit {
				t.Errorf("%s: callback_data %d바이트 > %d: %q",
					name, len(data), telegram.CallbackLimit, data)
			}
			if data == "" {
				t.Errorf("%s: 빈 callback_data", name)
			}
		})
	}
}

// The preview is the last cheap place to catch a mistake, so when anything is
// wrong the send button must not be on the screen at all.
func TestPreviewHidesTheSendButtonWhileAnythingIsWrong(t *testing.T) {
	a, db, _ := harness(t)
	ctx := context.Background()
	draft := draftAt(t, db, "preview")

	// Orders are switched off, so at least one warning always applies here.
	s, err := a.previewScreen(ctx, draft)
	if err != nil {
		t.Fatalf("미리보기 실패: %v", err)
	}
	walk(t, s, func(data string) {
		if strings.HasPrefix(data, "go:") {
			t.Error("경고가 있는데 전송 버튼이 표시되었습니다")
		}
	})
	if !mentions(s, "주문이 꺼져 있습니다") {
		t.Error("주문 차단 경고가 표시되지 않았습니다")
	}
}

// Toss takes a day order in any session, so the preview must not hold one back
// for the regular session. Only a closed market, where Toss refuses the order,
// is a reason not to send.
func TestTossPreviewAcceptsEveryOpenSession(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/oauth2/token" {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "token", "expires_in": 3600})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{
			"2026-09-14": map[string]any{"date": "2026-09-14",
				"dayMarket": map[string]string{
					"startTime": "2026-09-14T00:00:00Z", "endTime": "2026-09-14T07:50:00Z"},
				"preMarket": map[string]string{
					"startTime": "2026-09-14T08:00:00Z", "endTime": "2026-09-14T13:30:00Z"},
				"regularMarket": map[string]string{
					"startTime": "2026-09-14T13:30:00Z", "endTime": "2026-09-14T20:00:00Z"},
				"afterMarket": map[string]string{
					"startTime": "2026-09-14T20:00:00Z", "endTime": "2026-09-14T23:50:00Z"}},
		}})
	}))
	t.Cleanup(srv.Close)
	settings := &config.Settings{TossClientID: "client-id", TossClientSecret: "client-secret"}

	cases := []struct {
		name string
		at   time.Time
		open bool
	}{
		{"데이마켓", time.Date(2026, 9, 14, 3, 0, 0, 0, time.UTC), true},
		{"프리마켓", time.Date(2026, 9, 14, 9, 0, 0, 0, time.UTC), true},
		{"정규장", time.Date(2026, 9, 14, 14, 0, 0, 0, time.UTC), true},
		{"애프터마켓", time.Date(2026, 9, 14, 21, 0, 0, 0, time.UTC), true},
		{"장 사이 공백", time.Date(2026, 9, 14, 7, 55, 0, 0, time.UTC), false},
	}
	for _, c := range cases {
		// A fresh client per case, so the per-second pacing of repeat calls
		// does not slow the test down.
		client := toss.New(settings, toss.Options{BaseURL: srv.URL, HTTP: srv.Client()})
		a := &App{Accounts: &accounts.Service{Toss: client}, Now: func() time.Time { return c.at }}
		warnings := a.sessionWarnings(context.Background())
		if c.open && len(warnings) > 0 {
			t.Errorf("%s: 열린 세션인데 경고가 있습니다: %v", c.name, warnings)
		}
		if !c.open && (len(warnings) != 1 || !strings.Contains(warnings[0], "열려 있지 않습니다")) {
			t.Errorf("%s: 닫힌 시장 경고가 없습니다: %v", c.name, warnings)
		}
	}
}

func mentions(s screen, needle string) bool {
	for _, block := range s.blocks {
		if text, ok := block["text"].(string); ok && strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

// The preview must show the rungs and the totals, since that is what the
// operator is being asked to approve.
func TestPreviewShowsEveryRungAndTheTotals(t *testing.T) {
	a, db, _ := harness(t)
	draft := draftAt(t, db, "preview")
	s, err := a.previewScreen(context.Background(), draft)
	if err != nil {
		t.Fatalf("미리보기 실패: %v", err)
	}
	if !mentions(s, "총 수량 20") {
		t.Error("총 수량이 표시되지 않았습니다")
	}
	if !mentions(s, "평균가") {
		t.Error("평균가가 표시되지 않았습니다")
	}
	rows := countRows(s)
	if rows != 10 {
		t.Errorf("표에 %d단계가 있습니다, want 10", rows)
	}
}

// countRows counts the data rows of the first table it finds, including one
// folded inside a details block.
func countRows(s screen) int {
	var walkBlocks func(blocks []telegram.Block) int
	walkBlocks = func(blocks []telegram.Block) int {
		for _, block := range blocks {
			switch block["type"] {
			case "table":
				if cells, ok := block["cells"].([]any); ok {
					return len(cells) - 1
				}
			case "details":
				if inner, ok := block["blocks"].([]telegram.Block); ok {
					if n := walkBlocks(inner); n > 0 {
						return n
					}
				}
			}
		}
		return 0
	}
	return walkBlocks(s.blocks)
}

// A ladder the operator cannot place must say why and offer a workable count
// rather than leaving them to guess.
func TestImpossibleSplitOffersTheLargestWorkableCount(t *testing.T) {
	a, db, _ := harness(t)
	draft := draftAt(t, db, "preview")
	draft.Total = dec(t, "0.0001") // far below the minimum order size per rung
	if err := db.SaveLadder(context.Background(), draft); err != nil {
		t.Fatalf("초안 저장 실패: %v", err)
	}
	s, err := a.previewScreen(context.Background(), draft)
	if err != nil {
		t.Fatalf("미리보기 실패: %v", err)
	}
	walk(t, s, func(data string) {
		if strings.HasPrefix(data, "go:") {
			t.Error("불가능한 설정인데 전송 버튼이 표시되었습니다")
		}
	})
	if !mentions(s, "최소 주문") {
		t.Error("최소 주문 조건 안내가 없습니다")
	}
}

type recordingExchange struct {
	orders.Exchange
	requests []broker.OrderRequest
}

func (e *recordingExchange) Place(_ context.Context, request broker.OrderRequest) (string, error) {
	e.requests = append(e.requests, request)
	return "test-" + request.ID, nil
}

func TestPreviewWeightIsSavedAndUsedForSubmission(t *testing.T) {
	for _, side := range []market.Side{market.Buy, market.Sell} {
		t.Run(string(side), func(t *testing.T) {
			ctx := context.Background()
			a, db, _ := harness(t)
			a.Settings.Orders[market.Upbit] = true
			a.Settings.UpbitCotrader = config.Keys{AccessKey: "test-access", SecretKey: "test-secret"}
			upbitStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/orders/chance":
					_, _ = fmt.Fprint(w, `{"bid_fee":"0.0005","market":{"state":"active","order_sides":["bid","ask"],"bid_types":["limit"],"ask_types":["limit"]}}`)
				case "/v1/orders/test":
					_, _ = fmt.Fprint(w, `{}`)
				default:
					t.Errorf("예상하지 않은 업비트 요청 %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(upbitStub.Close)
			a.Accounts.Cotrader = upbit.NewTrading(a.Settings, &upbit.Limiter{}, upbit.Options{
				BaseURL: upbitStub.URL, HTTP: upbitStub.Client(),
			})
			exchange := &recordingExchange{}
			a.Orders.Exchanges[market.Upbit] = exchange

			draft := draftAt(t, db, "preview")
			draft.Side, draft.Rungs = side, 3
			draft.Total = dec(t, "6")
			if side == market.Buy {
				draft.Total = dec(t, "60030")
			}
			if err := db.SaveLadder(ctx, draft); err != nil {
				t.Fatal(err)
			}

			press := func(data string) {
				t.Helper()
				if err := a.onButton(ctx, &telegram.CallbackQuery{
					Data: data, Message: &telegram.Message{MessageID: 1234, Date: a.now().Unix()},
				}); err != nil {
					t.Fatalf("버튼 %s 처리 실패: %v", data, err)
				}
			}
			sendButton := func(s screen) string {
				t.Helper()
				var data string
				walk(t, s, func(callback string) {
					if strings.HasPrefix(callback, "go:") {
						data = callback
					}
				})
				if data == "" {
					t.Fatal("전송 버튼이 없습니다")
				}
				return data
			}

			uniform, err := a.previewScreen(ctx, draft)
			if err != nil {
				t.Fatal(err)
			}
			press("l:" + compact(draft.ID) + ":w:increasing")
			loaded, err := db.Ladder(ctx, draft.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.Weight != ladder.WeightIncreasing || loaded.Rungs != 3 || !loaded.Total.Equal(draft.Total) {
				t.Fatalf("비중 변경에서 초안이 잘못 저장되었습니다: %+v", loaded)
			}
			press(sendButton(uniform))
			rows, err := db.Orders(ctx, draft.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 0 || len(exchange.requests) != 0 {
				t.Fatal("이전 비중의 전송 버튼으로 주문이 생성되었습니다")
			}

			preview, err := a.previewScreen(ctx, loaded)
			if err != nil {
				t.Fatal(err)
			}
			if !mentions(preview, "증가비중") || countRows(preview) != 3 {
				t.Fatal("변경한 비중의 3단계 미리보기가 없습니다")
			}
			press(sendButton(preview))
			if len(exchange.requests) != 3 {
				t.Fatalf("전송 요청 %d건, want 3", len(exchange.requests))
			}
			for i, req := range exchange.requests {
				if side == market.Sell {
					if !req.Quantity.Equal(decimal.NewFromInt(int64(i + 1))) {
						t.Errorf("매도 %d단계 수량 %s", i+1, req.Quantity)
					}
				} else if amount := req.Price.Mul(req.Quantity); amount.Sub(decimal.NewFromInt(int64(i+1) * 10000)).Abs().GreaterThan(dec(t, "0.01")) {
					t.Errorf("매수 %d단계 금액 %s", i+1, amount)
				}
			}
		})
	}
}

func TestWeightedPreviewAlsoChecksInteriorAmountExtreme(t *testing.T) {
	spec := ladder.Spec{
		Venue: market.Upbit, Symbol: "KRW-SOL", Side: market.Sell,
		Base: dec(t, "100000"), EndPct: dec(t, "2"), Rungs: 3,
		Weight: ladder.WeightDecreasing, Total: dec(t, "6"),
	}
	plan, err := ladder.Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	rungs := plan.Rungs
	checks := appendAmountExtremes([]ladder.Rung{rungs[0], rungs[2]}, rungs)
	if len(checks) != 3 || checks[2].Index != 1 {
		t.Fatalf("가운데 단계의 최대 금액이 확인 대상에 없습니다: %+v", checks)
	}
}

func TestSmallerWeightedSplitKeepsTotal(t *testing.T) {
	ctx := context.Background()
	a, db, _ := harness(t)
	draft := draftAt(t, db, "preview")
	draft.Venue, draft.Symbol = market.Toss, "QQQ"
	draft.Weight, draft.Rungs, draft.Total = ladder.WeightDecreasing, 5, dec(t, "6")
	if err := db.SaveLadder(ctx, draft); err != nil {
		t.Fatal(err)
	}
	s, err := a.previewScreen(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	var suggestion string
	for _, row := range s.keyboard {
		for _, button := range row {
			if button["text"] == "4분할로 바꾸기" {
				suggestion, _ = button["callback_data"].(string)
			}
		}
	}
	if suggestion == "" {
		t.Fatalf("같은 비중에서 가능한 4분할 제안이 없습니다: %+v", s.blocks)
	}
	if err := a.onButton(ctx, &telegram.CallbackQuery{
		Data: suggestion, Message: &telegram.Message{MessageID: 1234},
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := db.Ladder(ctx, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Rungs != 4 || loaded.Weight != draft.Weight || !loaded.Total.Equal(draft.Total) {
		t.Fatalf("분할 제안 적용에서 비중 또는 총량이 달라졌습니다: %+v", loaded)
	}
}

// A button drawn before this process started was priced against balances and
// settings that may since have changed, so it must not place an order.
func TestStaleButtonDoesNotSubmit(t *testing.T) {
	a, db, sent := harness(t)
	a.startedAt = a.now().Unix()
	draft := draftAt(t, db, "preview")

	stale := &telegram.Message{MessageID: 1234, Date: a.startedAt - 60}
	if err := a.submitDraft(context.Background(), 1234, compact(draft.ID), "", stale); err != nil {
		t.Fatalf("전송 처리 실패: %v", err)
	}
	rows, err := db.Orders(context.Background(), draft.ID)
	if err != nil {
		t.Fatalf("주문 조회 실패: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("재시작 이전 버튼으로 주문 %d건이 생성되었습니다", len(rows))
	}
	loaded, _ := db.Ladder(context.Background(), draft.ID)
	if loaded.State != ladder.StateDraft {
		t.Errorf("사다리 상태 %s, want DRAFT", loaded.State)
	}
	if len(*sent) == 0 {
		t.Fatal("안내 화면이 표시되지 않았습니다")
	}
	last, _ := json.Marshal((*sent)[len(*sent)-1])
	if !strings.Contains(string(last), "재시작 이전 화면") {
		t.Errorf("안내 문구가 없습니다: %s", last)
	}
}

// Changing an earlier answer must drop the ones that depended on it, so a
// ladder cannot be priced from a mix of old and new choices.
func TestGoingBackClearsTheDependentAnswers(t *testing.T) {
	a, db, _ := harness(t)
	ctx := context.Background()
	draft := draftAt(t, db, "preview")

	if err := a.setField(ctx, 1234, compact(draft.ID), "back", "basis"); err != nil {
		t.Fatalf("되돌리기 실패: %v", err)
	}
	loaded, err := db.Ladder(ctx, draft.ID)
	if err != nil {
		t.Fatalf("조회 실패: %v", err)
	}
	if loaded.Basis != "" || loaded.BasePrice.Sign() != 0 {
		t.Errorf("기준이 남아 있습니다: %s %s", loaded.Basis, loaded.BasePrice)
	}
	if !loaded.StartPct.IsNegative() || !loaded.EndPct.IsNegative() {
		t.Errorf("오프셋이 남아 있습니다: %s %s", loaded.StartPct, loaded.EndPct)
	}
	if loaded.Rungs != 0 || loaded.Total.Sign() != 0 {
		t.Errorf("분할 수와 총량이 남아 있습니다: %d %s", loaded.Rungs, loaded.Total)
	}
	if loaded.Symbol != "KRW-SOL" {
		t.Errorf("종목이 지워졌습니다: %q", loaded.Symbol)
	}
	if loaded.Step() != "basis" {
		t.Errorf("다음 단계 %q, want basis", loaded.Step())
	}
}

// The keypad builds a number one press at a time and only commits on 확인.
func TestKeypadBuildsANumberAndCommitsOnConfirm(t *testing.T) {
	a, db, _ := harness(t)
	ctx := context.Background()
	draft := draftAt(t, db, "total")
	draft.EntryField = "total"
	if err := db.SaveLadder(ctx, draft); err != nil {
		t.Fatalf("초안 저장 실패: %v", err)
	}
	for _, key := range []string{"1", "2", "d", "5", "7", "b"} {
		if err := a.keypad(ctx, 1234, compact(draft.ID), key); err != nil {
			t.Fatalf("%s 입력 실패: %v", key, err)
		}
	}
	loaded, _ := db.Ladder(ctx, draft.ID)
	if loaded.EntryValue != "12.5" {
		t.Errorf("입력값 %q, want 12.5", loaded.EntryValue)
	}
	if loaded.Total.Sign() != 0 {
		t.Error("확인 전에 값이 반영되었습니다")
	}

	if err := a.keypad(ctx, 1234, compact(draft.ID), "o"); err != nil {
		t.Fatalf("확인 실패: %v", err)
	}
	loaded, _ = db.Ladder(ctx, draft.ID)
	if !loaded.Total.Equal(dec(t, "12.5")) {
		t.Errorf("총량 %s, want 12.5", loaded.Total)
	}
	if loaded.EntryField != "" || loaded.EntryValue != "" {
		t.Error("입력 상태가 남아 있습니다")
	}
}

// A pending question must never reach a ladder that has since been sent.
// Resetting a live ladder's symbol would make every working rung look like it
// belonged to a different market and strand the whole venue.
func TestUnansweredSymbolPromptCannotTouchASentLadder(t *testing.T) {
	a, db, _ := harness(t)
	ctx := context.Background()
	draft := draftAt(t, db, "symbol")

	if err := a.askSymbol(ctx, 1234, draft); err != nil {
		t.Fatalf("종목 질문 실패: %v", err)
	}
	// The operator ignores the prompt, finishes with buttons, and sends.
	draft.Symbol, draft.Basis, draft.BasePrice = "KRW-SOL", ladder.BasisQuote, dec(t, "200000")
	draft.StartPct, draft.EndPct, draft.Rungs, draft.Total = dec(t, "0.025"), dec(t, "0.1"), 10, dec(t, "20")
	draft.State = ladder.StateOpen
	if err := db.SaveLadder(ctx, draft); err != nil {
		t.Fatalf("사다리 저장 실패: %v", err)
	}

	// Any later message would otherwise be read as the answer.
	if err := a.onReply(ctx, &telegram.Message{MessageID: 9}, "hello"); err != nil {
		t.Fatalf("답장 처리 실패: %v", err)
	}
	loaded, err := db.Ladder(ctx, draft.ID)
	if err != nil {
		t.Fatalf("조회 실패: %v", err)
	}
	if loaded.Symbol != "KRW-SOL" || loaded.State != ladder.StateOpen {
		t.Errorf("전송된 사다리가 바뀌었습니다: %q %s", loaded.Symbol, loaded.State)
	}
	if loaded.Rungs != 10 || !loaded.Total.Equal(dec(t, "20")) {
		t.Errorf("설정이 초기화되었습니다: %d분할 %s", loaded.Rungs, loaded.Total)
	}
}

// A question is answered once. Whatever happens to the answer, the prompt is
// gone afterwards so a later message lands nowhere.
func TestPromptIsClearedByTheFirstReply(t *testing.T) {
	a, db, _ := harness(t)
	ctx := context.Background()
	draft := draftAt(t, db, "symbol")
	if err := a.askSymbol(ctx, 1234, draft); err != nil {
		t.Fatalf("종목 질문 실패: %v", err)
	}
	if err := a.onReply(ctx, &telegram.Message{MessageID: 9}, "KRW-SOL"); err != nil {
		t.Fatalf("답장 처리 실패: %v", err)
	}
	loaded, _ := db.Ladder(ctx, draft.ID)
	if loaded.Symbol != "KRW-SOL" {
		t.Fatalf("첫 답장이 반영되지 않았습니다: %q", loaded.Symbol)
	}

	var pending prompt
	found, err := db.GetState(ctx, replyPromptKey, &pending)
	if err != nil {
		t.Fatalf("질문 상태 조회 실패: %v", err)
	}
	if found && pending.ID != "" {
		t.Errorf("답장 후에도 질문이 남아 있습니다: %+v", pending)
	}
	if err := a.onReply(ctx, &telegram.Message{MessageID: 10}, "KRW-BTC"); err != nil {
		t.Fatalf("두 번째 답장 처리 실패: %v", err)
	}
	loaded, _ = db.Ladder(ctx, draft.ID)
	if loaded.Symbol != "KRW-SOL" {
		t.Errorf("두 번째 답장이 반영되었습니다: %q", loaded.Symbol)
	}
}
