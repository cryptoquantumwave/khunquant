package gateway

import (
	"errors"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// TestLegacyAlerts_TemplateTexts: what a price or an indicator alert of the cron path says
// when code writes it, byte for byte.
func TestLegacyAlerts_TemplateTexts(t *testing.T) {
	prov := &alertTestProvider{ohlcv: risingBars(120), monitorSpotProvider: monitorSpotProvider{tickerPrice: 98600.5}}
	registerAlertProvider(t, prov)
	one := func(name string, mb *bus.MessageBus, want string) {
		t.Helper()
		if msgs := drainOutbound(mb); len(msgs) != 1 || msgs[0].Content != want || msgs[0].Channel != alertTestChannel || msgs[0].ChatID != alertTestChatID {
			t.Errorf("%s: messages = %+v\nwant %q", name, msgs, want)
		}
	}
	for _, c := range []struct {
		p    tools.PriceAlertPayload
		want string
	}{
		{tools.PriceAlertPayload{Threshold: 98500}, "🔔 Price Alert: BTC/USDT is above 98500 (current: 98600.5) on mockspot"},
		{tools.PriceAlertPayload{Threshold: 100000, Condition: "below"}, "🔔 Price Alert: BTC/USDT is below 100000 (current: 98600.5) on mockspot"},
		{tools.PriceAlertPayload{Threshold: 98500, AlertMsg: "sell half\nthen rest"}, "sell half\nthen rest\nBTC/USDT 98500 (current: 98600.5)"},
	} {
		cs, mb := newAlertCron(t), bus.NewMessageBus()
		if _, err := runPrice(t, cs, priceJob(t, cs, c.p, alertTestChannel, alertTestChatID).ID, mb); err != nil {
			t.Fatal(err)
		}
		one("price", mb, c.want)
	}
	for _, c := range []struct {
		p    tools.IndicatorAlertPayload
		want string
	}{
		{tools.IndicatorAlertPayload{Indicator: "SMA", Period: 5, Condition: "above", Threshold: 1}, "🔔 Indicator Alert: BTC/USDT SMA(5)(1h) is above 1 (current: 118) on mockspot"},
		{tools.IndicatorAlertPayload{Indicator: "MACD", Condition: "above", Threshold: -1, AlertMsg: "hm"}, "hm\nBTC/USDT MACD(1h): 7"},
	} {
		cs, mb := newAlertCron(t), bus.NewMessageBus()
		if _, err := runIndicator(t, cs, indicatorJob(t, cs, c.p, alertTestChannel, alertTestChatID).ID, mb); err != nil {
			t.Fatal(err)
		}
		one("indicator", mb, c.want)
	}

	prov.tickerErr = errors.New("exchange unreachable")
	cs, mb := newAlertCron(t), bus.NewMessageBus()
	job := priceJob(t, cs, tools.PriceAlertPayload{Threshold: 1, Recurring: true}, alertTestChannel, alertTestChatID)
	for range 3 {
		_, _ = runPrice(t, cs, job.ID, mb)
	}
	one("broken", mb, "Alert 'price_alert:mockspot:BTC/USDT:above:100' cannot fetch BTC/USDT from mockspot: FetchTicker BTC/USDT: exchange unreachable. It will keep retrying.")
}
