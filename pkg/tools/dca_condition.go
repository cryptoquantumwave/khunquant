package tools

// dca_condition.go: the condition of a DCA plan in words, and the check that the
// market it names can be judged.

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

const dcaTriggerSymbolHelp = "Market the condition is about, when it is not the plan's symbol (e.g. 'SUI/THB' for \"when SUI's RSI ..., sell BTC\"). " +
	"Same provider and account. All indicators and bar variables of the expression are of this one market. " +
	"It must be the market the user named: ask when unsure."

// dcaBarVariable matches a candle value named in an expression, not a field of an
// indicator ("m.close").
var dcaBarVariable = regexp.MustCompile(`(^|[^.\w])(close|open|high|low|volume)(_prev)?\b`)

// dcaConditionText is the plan's condition in words: the expression, what each name
// in it stands for, and always the market and candles it is judged on.
func dcaConditionText(p *dca.Plan, th bool) string {
	t := p.Trigger
	if t.Unreadable() {
		return dcaSay(th, "cannot be read by this version, so the plan does not trade: set it again",
			"เวอร์ชันนี้อ่านเงื่อนไขไม่ได้ แผนจึงไม่ส่งคำสั่ง กรุณาตั้งเงื่อนไขใหม่")
	}
	var names []string
	for _, ind := range t.Indicators {
		keys := make([]string, 0, len(ind.Params))
		for k := range ind.Params {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			if k == "period" && len(keys) == 1 {
				parts = append(parts, fmt.Sprint(ind.Params[k]))
				continue
			}
			parts = append(parts, fmt.Sprintf("%s=%v", k, ind.Params[k]))
		}
		name := ind.Alias + " = " + strings.ToUpper(ind.Kind)
		if len(parts) > 0 {
			name += "(" + strings.Join(parts, ", ") + ")"
		}
		names = append(names, name)
	}
	out := t.Expression
	if len(names) > 0 {
		out += dcaSay(th, ", where ", " โดย ") + strings.Join(names, ", ")
	}
	of := dcaSay(th, " of %s on %s candles", " ของ %s บนแท่ง %s")
	if len(names) != 1 || dcaBarVariable.MatchString(t.Expression) {
		of = dcaSay(th, ", all values of %s on %s candles", " ทุกค่าของ %s บนแท่ง %s")
	}
	return out + fmt.Sprintf(of, p.ConditionSymbol(), t.Timeframe)
}

// dcaConditionMarketRefusal says why a condition on another market than the plan's
// cannot be used: the exchange does not trade it, or its candles cannot be judged
// now. "" when it can, and for a condition on the plan's own market.
func dcaConditionMarketRefusal(ctx context.Context, md broker.MarketDataProvider, p *dca.Plan) string {
	symbol := p.ConditionSymbol()
	if symbol == p.Symbol {
		return ""
	}
	const ask = " Nothing was saved. Ask the user which market the condition is about; do not use another one in its place."
	if strings.Contains(symbol, ":") {
		return fmt.Sprintf("trigger.symbol %s is a contract (futures/swap) market; a condition is judged on a spot market.", symbol) + ask
	}
	if md == nil {
		return fmt.Sprintf("the candles of trigger.symbol %s cannot be read: no market data for %s.", symbol, p.Provider) + ask
	}
	// Not every exchange can list its markets; the candles below are then the proof.
	if markets, err := md.LoadMarkets(ctx); err == nil && len(markets) > 0 {
		m, ok := markets[symbol]
		if !ok {
			return fmt.Sprintf("trigger.symbol %q is not a market of %s; give the exact pair, as in symbol.", symbol, p.Provider) + ask
		}
		if m.Active != nil && !*m.Active {
			return fmt.Sprintf("trigger.symbol %s is not trading on %s.", symbol, p.Provider) + ask
		}
	}
	j, err := dca.EvaluatePlanTrigger(ctx, p, md, dcaNow())
	if err != nil {
		return fmt.Sprintf("the condition cannot be judged on trigger.symbol %s: %v.", symbol, err) + ask
	}
	if !j.Judged && j.Snapshot.Bars == 0 {
		return fmt.Sprintf("the condition cannot be judged on trigger.symbol %s: it has no closed %s candle.", symbol, p.Trigger.Timeframe) + ask
	}
	return ""
}
