package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges/bitkub"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// A one-shot sell that Bitkub fills, in the answers its documentation shows: it is
// recorded as sold, once, and the owner is told so.
func TestDCAOneShot_BitkubFilled(t *testing.T) {
	const (
		filled   = `{"error":0,"result":{"id":"555","amount":"12.5","rate":0,"fee":0.75,"credit":0.75,"filled":12.5,"total":12.5,"status":"filled","partial_filled":false,"remaining":0,"history":[{"amount":12.5,"rate":23.9,"timestamp":1773230460000}]}}`
		unfilled = `{"error":0,"result":{"id":"555","amount":"12.5","rate":0,"fee":0,"credit":0,"filled":0,"total":12.5,"status":"unfilled","partial_filled":false,"remaining":12.5,"history":[]}}`
	)
	for _, tc := range []struct {
		name    string
		answers []string // to the order-info reads in turn; the last one stays
		thai    bool
		want    string
	}{
		{"filled, english", []string{filled}, false, "DCA plan 1: sold 12.5 SUI (SUI/THB) at 23.9, order 555. Execution 1 of 1. The plan is finished and has turned itself off."},
		{"filled, thai", []string{filled}, true, "แผน DCA 1: ขายแล้ว 12.5 SUI (SUI/THB) ที่ราคา 23.9 หมายเลขคำสั่ง 555 ครั้งที่ 1 จาก 1 แผนนี้ครบแล้วและปิดตัวเองแล้ว"},
		{"unfilled, then filled", []string{unfilled, filled}, false, "DCA plan 1: sold 12.5 SUI (SUI/THB) at 23.9, order 555. Execution 1 of 1. The plan is finished and has turned itself off."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 3, 11, 12, 1, 0, 0, time.UTC)
			tools.SetClock(func() time.Time { return now })
			t.Cleanup(func() { tools.SetClock(nil) })
			sent, reads := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/tradingview/history"):
					var ts []string
					var cs []string
					last := now.Truncate(15 * time.Minute).Add(-15 * time.Minute)
					for i := range 40 {
						ts = append(ts, fmt.Sprint(last.Add(time.Duration(i-39)*15*time.Minute).Unix()))
						cs = append(cs, fmt.Sprint(20+i))
					}
					c := strings.Join(cs, ",")
					fmt.Fprintf(w, `{"s":"ok","t":[%s],"o":[%s],"h":[%s],"l":[%s],"c":[%s],"v":[%s]}`, strings.Join(ts, ","), c, c, c, c, c)
				case strings.HasSuffix(r.URL.Path, "/market/ticker"):
					_, _ = w.Write([]byte(`[{"symbol":"SUI_THB","last":"24"}]`))
				case strings.HasSuffix(r.URL.Path, "/place-ask"):
					sent++
					_, _ = w.Write([]byte(`{"error":0,"result":{"id":"555","typ":"market","amt":12.5,"rat":0,"fee":0.75,"cre":0.75,"rec":300,"ts":"1773230460","ci":""}}`))
				case strings.HasSuffix(r.URL.Path, "/order-info") && r.URL.Query().Get("sd") == "sell":
					_, _ = w.Write([]byte(tc.answers[min(reads, len(tc.answers)-1)]))
					reads++
				case strings.HasSuffix(r.URL.Path, "/order-info"):
					_, _ = w.Write([]byte(`{"error":21}`))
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
			provider := fmt.Sprintf("bitkub-filled-%d", time.Now().UnixNano())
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
			var first *tools.ToolResult
			for i := range 4 {
				res := tool.Execute(ctx, map[string]any{"plan_id": float64(id)})
				if i == 0 {
					first = res
				}
				now = now.Add(15 * time.Minute)
			}

			p, err := store.GetPlan(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if sent != 1 || p.Enabled || p.Done != 1 {
				t.Fatalf("sent %d, enabled %v, done %d: %s", sent, p.Enabled, p.Done, first.ForLLM)
			}
			rows, err := store.GetExecutions(context.Background(), dca.QueryFilter{PlanID: &id})
			if err != nil {
				t.Fatal(err)
			}
			var done []dca.Execution
			for _, e := range rows {
				if e.OrderID != "" {
					done = append(done, e)
				}
			}
			if len(done) != 1 || done[0].Status != "completed" || done[0].FilledQuantity != 12.5 || done[0].FilledPrice != 23.9 {
				t.Fatalf("rows: %+v\n%s", done, first.ForLLM)
			}

			sink := &noticeSink{}
			job := &cron.CronJob{ID: "j", Payload: cron.CronPayload{Channel: "telegram", To: "owner"}}
			dcaGateDeps{pub: sink, thai: func() bool { return tc.thai }}.report(context.Background(), job, config.DefaultConfig(), store, id)
			if got := sink.texts; len(got) != 1 || got[0] != tc.want {
				t.Errorf("receipt: %+v\nwant %s", got, tc.want)
			}
		})
	}
}
