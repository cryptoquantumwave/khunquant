package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// The kind of an asset is what the venues of its holdings and the provider a watch names say.
// Nothing said, or two things said, is no kind.
func TestNewsAssetsNameTheKind(t *testing.T) {
	r := newNewsRun(t)
	pos := func(asset, venue, class string) sources.PortfolioPosition {
		return sources.PortfolioPosition{Asset: asset, Source: venue, Class: class, Value: 100, Qty: 1}
	}
	r.Emit(events.Event{
		ID: "e", Kind: events.KindPerceptionPortfolioSnapshot, Time: r.clock.Now(),
		Source: events.Source{Component: "perception", Name: sources.PortfolioName},
		Payload: sources.PortfolioSnapshotPayload{
			TakenAt: r.clock.Now(), TotalValueUSD: 600, Quote: "USDT",
			Positions: []sources.PortfolioPosition{
				pos("BTC", "binance", "crypto"), pos("AAPL", "webull", "us_equity"), pos("PTT", "settrade", "th_equity"),
				pos("ABC", "binance", "crypto"), pos("ABC", "webull", "us_equity"), pos("XAU", "mt5", "unknown"),
			},
		},
		Trust: events.TrustPtr(proactive.TrustExchange),
	})
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := intent.NewStore(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	prov := intent.Provenance{SenderID: "telegram:1001", Trust: proactive.TrustUserAuthored, TurnKind: proactive.TurnUser}
	for _, params := range []string{
		`{"symbol":"eth/USDT","provider":"okx","below":1}`,
		`{"symbol":"NVDA","provider":"webull","below":1}`,
		`{"symbol":"SOL/USDT","below":1}`,
		`{"symbol":"BTC/USDT","below":1}`,
		`{"symbol":"PTT","provider":"binance","below":1}`,
	} {
		if _, err := st.CreateIntent(context.Background(), intent.Intent{
			Type: intent.TypeWatch, Title: params, Status: intent.StatusActive, Source: intent.SourceExplicit,
			Provenance: prov, Trigger: &intent.TriggerSpec{Kind: "price_cross", Params: json.RawMessage(params)},
		}); err != nil {
			t.Fatal(err)
		}
	}
	rt := &perceptionRuntime{worldModel: &worldModelRuntime{store: r.store}}
	held, watched := map[string]string{}, map[string]string{}
	for _, a := range rt.newsAssets(st)(context.Background()) {
		if a.Held {
			held[a.Symbol] = a.Kind
		} else {
			watched[a.Symbol] = a.Kind
		}
	}
	for sym, want := range map[string]string{"BTC": "crypto", "AAPL": "stock", "PTT": "stock", "ABC": "mixed", "XAU": ""} {
		if got, ok := held[sym]; !ok || got != want {
			t.Errorf("held %s: kind %q, want %q", sym, got, want)
		}
	}
	// A watch that names no provider takes what the holdings say, and nothing else.
	for sym, want := range map[string]string{"ETH": "crypto", "NVDA": "stock", "SOL": "", "BTC": "crypto", "PTT": "mixed"} {
		if got, ok := watched[sym]; !ok || got != want {
			t.Errorf("watched %s: kind %q, want %q", sym, got, want)
		}
	}
}
