package triggers

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/deltaneutral/planhealth"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// The facts line of each kind, in both languages: what stands under the agent's own words in
// place of the sentence. Two of the cross kinds are in the gateway's owner alert tests.
func TestFacts_OfEachKind(t *testing.T) {
	at := noon
	pf := worldmodel.PortfolioView{TotalUSD: 9480, ByClass: map[string]float64{"crypto": 5877.6}, DayDate: "2026-03-10"}
	held := heldAsset{name: "BTC", class: "crypto", value: 1700}
	hit := moveHit{window: "24h", ret: -0.0525, refP: 98512, refTime: at.Add(-24 * time.Hour), sigmaW: 0.021, tier: 2}
	pos := worldmodel.FuturesView{
		Symbol: "ETH/USDT:USDT", Side: "long", Contracts: 3, ContractSize: 0.1, ContractSizeKnown: true,
		MarkPrice: 3450, LiqPrice: 3170, NotionalUSD: 1035, NotionalKnown: true, UnrealizedPnl: -42.5, UnrealizedKnown: true,
	}
	news := perception.NewsItem{Asset: "SOL", EventType: "hack", Direction: perception.NewsDown, Magnitude: perception.NewsHigh}
	for _, tc := range []struct {
		name   string
		build  func(lang func() string) proactive.Candidate
		en, th string
	}{
		{"price", func(l func() string) proactive.Candidate {
			tr := &priceCross{p: PriceCrossParams{Provider: "bitkub", Symbol: "BTC/THB", Direction: DirAbove, Threshold: 3e6}, cfg: CrossConfig{Language: l}}
			return tr.candidate(3065440, crossed{}, proactive.TrustExchange, crossView{now: at})
		}, "BTC/THB · ฿3,065,440 · line ฿3,000,000 · Bitkub", "BTC/THB · ฿3,065,440 · เส้น ฿3,000,000 · Bitkub"},
		{"standing order", func(l func() string) proactive.Candidate {
			tr := &priceCross{p: PriceCrossParams{Provider: "okx", Symbol: "SOL/USDT", Direction: DirBelow, Threshold: 150}, cfg: CrossConfig{Language: l}, intent: intentRef{id: "I1", order: true}}
			return tr.candidate(149.5, crossed{}, proactive.TrustExchange, crossView{now: at})
		}, "SOL/USDT · 149.5 · line 150 · OKX · standing order", "SOL/USDT · 149.5 · เส้น 150 · OKX · คำสั่งประจำ"},
		{"move", func(l func() string) proactive.Candidate {
			tr := &moveVsVol{p: DefaultMoveParams(), cfg: PortfolioConfig{Language: l}}
			return tr.candidate(held, hit, 93340, 0.17, 0.179, false, proactive.TrustExchange, at)
		}, "BTC · -5.2% (24h) · 98,512 → 93,340 USD · 17.9% → 17.0% of your portfolio (1,700 USD) · 2.5x its usual swing",
			"BTC · -5.2% (24h) · 98,512 → 93,340 USD · 17.9% → 17.0% ของพอร์ต (1,700 USD) · 2.5 เท่าของการแกว่งปกติ"},
		{"drawdown", func(l func() string) proactive.Candidate {
			tr := &drawdown{cfg: PortfolioConfig{Language: l}}
			return tr.candidate(drawRefDay, 1, 5.2, 5, time.Hour, 10000, pf, proactive.TrustExchange, at)
		}, "Portfolio · -5.2% since the start of the day · 10,000 → 9,480 USD", "พอร์ต · -5.2% จากต้นวัน · 10,000 → 9,480 USD"},
		{"drift", func(l func() string) proactive.Candidate {
			tr := &allocDrift{p: DefaultDriftParams(), cfg: PortfolioConfig{Language: l}}
			return tr.candidate("crypto", 62, 50, 12, pf, proactive.TrustExchange, at)
		}, "crypto · 62.0% of your portfolio · target 50.0% · 5,878 of 9,480 USD", "crypto · 62.0% ของพอร์ต · เป้า 50.0% · 5,878 จาก 9,480 USD"},
		{"liquidation", func(l func() string) proactive.Candidate {
			tr := &liquidation{p: DefaultLiquidationParams(), cfg: PortfolioConfig{Language: l}}
			return tr.candidate("okx/main", pos, liqTierWarning, true, 8.1, true, 55, proactive.TrustExchange, at)
		}, "ETH/USDT:USDT long · okx/main · 8.1% from liquidation · mark 3,450, liquidation 3,170 · margin ratio 55.0% · 3 contracts x 0.1 · 1,035 USD · unrealized P&L -42.5",
			"ETH/USDT:USDT long · okx/main · 8.1% ถึงจุดล้างพอร์ต · ราคามาร์ก 3,450 ราคาล้างพอร์ต 3,170 · อัตรามาร์จิน 55.0% · 3 สัญญา x 0.1 · 1,035 USD · กำไร/ขาดทุนที่ยังไม่รับรู้ -42.5"},
		{"plan health", func(l func() string) proactive.Candidate {
			tr := &dnHealth{p: DNHealthParams{PlanID: 12, Symbol: "BTC/USDT"}, cfg: DNHealthConfig{Language: l}}
			return tr.candidate(planhealth.CodeFundingNegative, planhealth.Health{Score: 40}, proactive.TrustExchange, at)
		}, "delta-neutral plan 12 · BTC/USDT · the funding rate has turned negative", "แผน delta-neutral 12 · BTC/USDT · ฟันดิ้งเรตติดลบ"},
		{"news", func(l func() string) proactive.Candidate {
			return proactive.Candidate{Title: "x", Facts: newsFacts(l() == "th", news)}
		}, "News on SOL · a hack · looks negative · high impact", "ข่าว SOL · เหตุแฮ็ก · ดูเป็นลบ · ผลกระทบสูง"},
	} {
		for lang, want := range map[string]string{"en": tc.en, "th": tc.th} {
			c := tc.build(func() string { return lang })
			if c.Facts != want {
				t.Errorf("%s, %s:\n got %q\nwant %q", tc.name, lang, c.Facts, want)
			}
			if utf8.RuneCountInString(c.Facts) > proactive.MaxFactsRunes || strings.Contains(c.Facts, "\n") {
				t.Errorf("%s: the line is not one the registry takes: %q", tc.name, c.Facts)
			}
		}
	}
}

// A line that would be too long is given up whole, never cut inside a number.
func TestFactsLine_TooLongIsEmpty(t *testing.T) {
	if got := factsLine(strings.Repeat("A", proactive.MaxFactsRunes), "98,512"); got != "" {
		t.Errorf("got %q", got)
	}
	c := (intentRef{id: "I", order: true}).shape(KindPriceCross, "X/Y", false, proactive.Candidate{Title: "t"})
	if c.Facts != "" {
		t.Errorf("a facts line out of nothing: %q", c.Facts)
	}
}
