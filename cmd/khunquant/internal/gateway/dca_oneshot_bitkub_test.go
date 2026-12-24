package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges/bitkub"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// A capped plan on the real Bitkub adapter against a fake Bitkub: a documented
// refusal gives the execution back and counts to three; a failure that does not
// say the order was not made keeps it, and nothing is sent again.
func TestDCAOneShot_Bitkub(t *testing.T) {
	for _, tc := range []struct {
		code, sent int
		turnedOff  string
	}{
		{18, 3, "not enough balance (InsufficientFunds)"},
		{19, 1, ""},
	} {
		t.Run(strconv.Itoa(tc.code), func(t *testing.T) {
			now := time.Date(2026, 3, 11, 12, 1, 0, 0, time.UTC)
			tools.SetClock(func() time.Time { return now })
			t.Cleanup(func() { tools.SetClock(nil) })
			sent := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/tradingview/history"):
					var ts []int64
					var cs []float64
					last := now.Truncate(15 * time.Minute).Add(-15 * time.Minute)
					for i := range 40 {
						ts = append(ts, last.Add(time.Duration(i-39)*15*time.Minute).Unix())
						cs = append(cs, float64(20+i))
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"s": "ok", "t": ts, "o": cs, "h": cs, "l": cs, "c": cs, "v": cs})
				case strings.HasSuffix(r.URL.Path, "/market/ticker"):
					_, _ = w.Write([]byte(`[{"symbol":"SUI_THB","last":"24"}]`))
				case strings.HasSuffix(r.URL.Path, "/place-ask"):
					sent++
					fmt.Fprintf(w, `{"error":%d}`, tc.code)
				default:
					_, _ = w.Write([]byte(`{"error":0,"result":[]}`))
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
			// A name of its own for every run: the order rate limiter is process-wide
			// and counts by provider.
			provider := fmt.Sprintf("bitkub-fake-%d-%d", tc.code, time.Now().UnixNano())
			broker.RegisterFactory(provider, func(*config.Config) (broker.Provider, error) {
				return &bitkub.BitkubBrokerAdapter{BitkubExchange: ex}, nil
			})
			t.Cleanup(func() { broker.RegisterFactory(provider, nil) })

			store, err := dca.NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { store.Close() })
			store.SetClock(func() time.Time { return now })
			id, err := store.SavePlan(context.Background(), &dca.Plan{
				Name: "once", Provider: provider, Symbol: "SUI/THB", Side: "sell", AmountPerOrder: 300,
				FrequencyExpr: "1 * * * *", Timezone: "UTC", Enabled: true, MaxTotalExec: 1,
				StartDate: now, CreatedAt: now, UpdatedAt: now,
				Trigger: &dca.Trigger{Timeframe: "15m", Expression: "close >= 30"},
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx := tools.WithAutomationScope(tools.WithToolOrigin(context.Background(), tools.OriginCron),
				tools.AutomationScope{JobName: "dca:1:once", DCAPlanID: id})
			tool := tools.NewExecuteDCAOrderTool(config.DefaultConfig(), store)

			var res *tools.ToolResult
			for i := range 4 {
				r := tool.Execute(ctx, map[string]any{"plan_id": float64(id)})
				if i < tc.sent {
					res = r
				}
				now = now.Add(15 * time.Minute)
			}
			p, err := store.GetPlan(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if sent != tc.sent || p.Enabled {
				t.Fatalf("orders sent = %d, want %d; enabled = %v; %s", sent, tc.sent, p.Enabled, res.ForLLM)
			}
			if tc.turnedOff != "" {
				if p.Done != 0 || !strings.Contains(res.ForLLM, "turned itself off after 3") || !strings.Contains(res.ForLLM, tc.turnedOff) {
					t.Errorf("done = %d: %s", p.Done, res.ForLLM)
				}
			} else if p.Done != 1 || !strings.Contains(res.ForLLM, "OUTCOME UNKNOWN") {
				t.Errorf("done = %d: %s", p.Done, res.ForLLM)
			}
		})
	}
}
