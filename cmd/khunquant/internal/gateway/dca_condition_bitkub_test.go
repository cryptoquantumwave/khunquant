package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges/bitkub"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// "When SUI's RSI(14) on 15m is above 70, sell 100 THB of BTC once", from the plan
// tool to the order, on the real Bitkub adapter against a fake Bitkub whose market
// list has the form of the public one.
func TestDCAConditionMarket_OnBitkub(t *testing.T) {
	ownOrderLimiter(t)
	now := time.Date(2026, 3, 11, 12, 1, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	prev := processNow
	processNow = clock
	tools.SetClock(clock)
	tools.SetProposalConfig(nil)
	t.Cleanup(func() { processNow = prev; tools.SetClock(nil) })

	rising := map[string]bool{"BTC_THB": true} // the order's market is over the line from the start
	var candlesOf, sold []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/market/symbols"):
			_, _ = io.WriteString(w, `{"error":0,"result":[`+
				`{"base_asset":"BTC","base_asset_scale":8,"buy_price_gap_as_percent":20,"created_at":"2017-10-30T22:16:10+07:00","description":"Thai Baht to Bitcoin","freeze_buy":false,"freeze_cancel":false,"freeze_sell":false,"market_segment":"SPOT","min_quote_size":10,"modified_at":"2025-01-01T00:00:00+07:00","name":"Bitcoin","pairing_id":1,"price_scale":2,"price_step":"0.01","quantity_scale":0,"quantity_step":"1","quote_asset":"THB","quote_asset_scale":2,"sell_price_gap_as_percent":20,"status":"active","symbol":"BTC_THB","source":"exchange"},`+
				`{"base_asset":"SUI","min_quote_size":10,"name":"Sui","quote_asset":"THB","status":"active","symbol":"SUI_THB","source":"exchange"}]}`)
		case strings.HasSuffix(r.URL.Path, "/tradingview/history"):
			symbol := r.URL.Query().Get("symbol")
			candlesOf = append(candlesOf, symbol)
			var ts []int64
			var cs []float64
			last := now.Truncate(15 * time.Minute).Add(-15 * time.Minute)
			for i := range 40 {
				c := 20 + float64(i%2)
				if rising[symbol] {
					c = float64(20 + i)
				}
				ts = append(ts, last.Add(time.Duration(i-39)*15*time.Minute).Unix())
				cs = append(cs, c)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"s": "ok", "t": ts, "o": cs, "h": cs, "l": cs, "c": cs, "v": cs})
		case strings.HasSuffix(r.URL.Path, "/market/ticker"):
			_, _ = io.WriteString(w, `[{"symbol":"BTC_THB","last":"1000000"},{"symbol":"SUI_THB","last":"24"}]`)
		case strings.HasSuffix(r.URL.Path, "/place-ask"):
			var body struct {
				Sym string `json:"sym"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			sold = append(sold, body.Sym)
			_, _ = io.WriteString(w, `{"error":0,"result":{"id":"555","typ":"market","amt":0.0001,"rat":0,"fee":0.25,"cre":0.25,"rec":100,"ts":"1773230460","ci":""}}`)
		case strings.HasSuffix(r.URL.Path, "/order-info") && r.URL.Query().Get("sd") == "sell":
			_, _ = io.WriteString(w, `{"error":0,"result":{"id":"555","amount":"0.0001","rate":0,"fee":0.25,"credit":0.25,"filled":0.0001,"total":0.0001,"status":"filled","partial_filled":false,"remaining":0,"history":[{"amount":0.0001,"rate":1000000,"timestamp":1773230460000}]}}`)
		case strings.HasSuffix(r.URL.Path, "/order-info"):
			_, _ = io.WriteString(w, `{"error":21}`)
		default:
			_, _ = io.WriteString(w, `{"error":0,"result":[]}`)
		}
	}))
	t.Cleanup(srv.Close)
	sandbox.SetGlobalState(true, srv.URL)
	t.Cleanup(func() { sandbox.SetGlobalState(false, "") })
	creds := config.ExchangeAccount{}
	creds.APIKey = *config.NewSecureString("test-key")
	creds.Secret = *config.NewSecureString("test-secret")
	ex, err := bitkub.NewBitkubExchange(creds)
	if err != nil {
		t.Fatal(err)
	}
	const provider = "bitkub-condition"
	broker.RegisterFactory(provider, func(*config.Config) (broker.Provider, error) {
		return &bitkub.BitkubBrokerAdapter{BitkubExchange: ex}, nil
	})
	t.Cleanup(func() { broker.RegisterFactory(provider, nil) })

	ws, cfg := t.TempDir(), config.DefaultConfig()
	store, err := dca.NewStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.SetClock(clock)
	jobs := cron.NewCronService(filepath.Join(ws, "jobs.json"), nil)
	ctx := tools.WithToolContext(tools.WithToolOrigin(context.Background(), tools.OriginRemote), "telegram", "owner")
	create := func(market string, confirm bool) *tools.ToolResult {
		return tools.NewCreateDCAPlanTool(cfg, store, jobs).Execute(ctx, map[string]any{
			"plan_name": "btc on sui", "provider": provider, "symbol": "BTC/THB", "side": "sell", "amount_per_order": float64(100),
			"trigger": map[string]any{"symbol": market, "timeframe": "15m", "expression": "rsi14 > 70",
				"indicators": []any{map[string]any{"alias": "rsi14", "kind": "rsi", "params": map[string]any{"period": float64(14)}}}},
			"guardrails": map[string]any{"max_total_executions": float64(1)}, "confirm": confirm,
		})
	}

	if res := create("SUI/USDT", false); !res.IsError || !strings.Contains(res.ForLLM, "not a market of") {
		t.Fatalf("a pair Bitkub does not list: %s", res.ForLLM)
	}
	if res := create("SUI/THB", false); !strings.Contains(res.ForUser, "RSI(14) of SUI/THB on 15m candles") || !strings.Contains(res.ForUser, "NOT true (SUI/THB") {
		t.Fatalf("preview: %s", res.ForLLM)
	}
	if res := create("SUI/THB", true); res.IsError {
		t.Fatalf("create: %s", res.ForLLM)
	}
	plan, err := store.GetPlan(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}

	sink := &noticeSink{}
	model := &dyingModel{tool: tools.NewExecuteDCAOrderTool(cfg, store).WithCron(jobs), planID: 1}
	cronTool, err := tools.NewCronTool(jobs, model, bus.NewMessageBus(), ws, true, 0, cfg)
	if err != nil {
		t.Fatal(err)
	}
	candlesOf = nil
	check := func() {
		t.Helper()
		if _, err := handleDCAAutoJob(context.Background(), jobs.GetJob(plan.CronJobID), cfg, store, cronTool,
			dcaGateDeps{jobs: jobs, pub: sink, silence: newDCASilence()}); err != nil && model.result == nil {
			t.Fatal(err)
		}
	}
	check()
	if len(sold) != 0 {
		t.Fatalf("sold %v while only BTC is over the line", sold)
	}
	now = now.Add(15 * time.Minute)
	rising["SUI_THB"] = true
	check()
	if len(sold) != 1 || !strings.EqualFold(sold[0], "BTC_THB") {
		t.Fatalf("sold %v, want BTC once: %v", sold, sink.texts)
	}
	for _, s := range candlesOf {
		if s != "SUI_THB" {
			t.Errorf("the condition was judged on candles of %s", s)
		}
	}
	if len(sink.texts) != 1 || !strings.HasPrefix(sink.texts[0], "DCA plan 1: sold 0.0001 BTC (BTC/THB) at 1000000") {
		t.Errorf("the owner got %q", sink.texts)
	}
}
