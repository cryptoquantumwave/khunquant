package triggers

import (
	"fmt"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

func wantTold(t *testing.T, cs []proactive.Candidate, title, facts string, already bool) {
	t.Helper()
	if len(cs) != 1 {
		t.Fatalf("%d candidates, want 1", len(cs))
	}
	c := cs[0]
	if c.Title != title {
		t.Errorf("title %q\n want %q", c.Title, title)
	}
	if c.Facts != facts {
		t.Errorf("facts %q\n want %q", c.Facts, facts)
	}
	if got, _ := c.Evidence["already"].(bool); got != already {
		t.Errorf("already = %v, want %v", got, already)
	}
}

// An alert set when its condition holds fires at once and says that it already held.
func TestPriceCross_FirstObservationSaysAlready(t *testing.T) {
	for _, tc := range []struct{ lang, dir, title, facts string }{
		{
			"en", DirAbove, "BTC/USDT is already above your 60,000 line on OKX — it's at 60,500 now.",
			"BTC/USDT · 60,500 · already above line 60,000 · OKX",
		},
		{
			"th", DirAbove, "BTC/USDT อยู่เหนือระดับ 60,000 ที่คุณตั้งไว้บน OKX อยู่แล้วครับ ตอนนี้อยู่ที่ 60,500",
			"BTC/USDT · 60,500 · อยู่เหนือเส้น 60,000 อยู่แล้ว · OKX",
		},
		{
			"en", DirBelow, "BTC/USDT is already below your 61,000 line on OKX — it's at 60,500 now.",
			"BTC/USDT · 60,500 · already below line 61,000 · OKX",
		},
		{
			"th", DirBelow, "BTC/USDT อยู่ต่ำกว่าระดับ 61,000 ที่คุณตั้งไว้บน OKX อยู่แล้วครับ ตอนนี้อยู่ที่ 60,500",
			"BTC/USDT · 60,500 · อยู่ต่ำกว่าเส้น 61,000 อยู่แล้ว · OKX",
		},
	} {
		t.Run(tc.lang+" "+tc.dir, func(t *testing.T) {
			ce := newCrossEnv(t)
			ce.lang = tc.lang
			thr := map[string]float64{DirAbove: 60000, DirBelow: 61000}[tc.dir]
			ce.add("a", KindPriceCross, ModeLive, priceParams(tc.dir, thr, ""))
			wantTold(t, ce.at(noon).tick(60500), tc.title, tc.facts, true)
		})
	}
}

// A crossing the cooldown held back was not a moment ago either.
func TestPriceCross_FiringWhenTheCooldownEndsSaysAlready(t *testing.T) {
	ce := newCrossEnv(t)
	ce.add("a", KindPriceCross, ModeLive, priceParams("above", 60000, `"recurring":true,"cooldown_minutes":10`))
	ce.at(noon).tick(59000)
	const crossed = "BTC/USDT just crossed above your 60,000 line on OKX — it's at 60,500 now."
	wantTold(t, ce.at(noon.Add(time.Minute)).tick(60500), crossed, "BTC/USDT · 60,500 · line 60,000 · OKX", false)
	ce.at(noon.Add(2 * time.Minute)).tick(59000)
	if cs := ce.at(noon.Add(3 * time.Minute)).tick(60500); len(cs) != 0 {
		t.Fatalf("fired inside the cooldown: %+v", cs)
	}
	wantTold(t, ce.at(noon.Add(11*time.Minute)).tick(60700),
		"BTC/USDT is already above your 60,000 line on OKX — it's at 60,700 now.", "BTC/USDT · 60,700 · already above line 60,000 · OKX", true)
}

// The bar before says whether the first bar an indicator alert sees is the one that crossed:
// on a long timeframe the first bar to close after the alert was set often is.
func TestIndicatorCross_FirstObservation(t *testing.T) {
	above, below := []float64{122, 122, 122}, []float64{88, 88, 88}
	crossing := []float64{100, 100, 122} // SMA(2): 100, then 111
	for _, tc := range []struct {
		name, lang, dir string
		thr             float64
		closes          []float64
		title, facts    string
		already         bool
	}{
		{
			"over since before", "en", DirAbove, 105, above, "SMA(2) 15m of SUI/THB is already above your ฿105 line on Bitkub — it's at ฿122 now.",
			"SUI/THB · SMA(2) 15m ฿122 · already above line ฿105 · Bitkub", true,
		},
		{
			"over since before, thai", "th", DirAbove, 105, above, "SMA(2) 15m ของ SUI/THB อยู่เหนือระดับ ฿105 ที่คุณตั้งไว้บน Bitkub อยู่แล้วครับ ตอนนี้อยู่ที่ ฿122",
			"SUI/THB · SMA(2) 15m ฿122 · อยู่เหนือเส้น ฿105 อยู่แล้ว · Bitkub", true,
		},
		{
			"under since before", "en", DirBelow, 95, below, "SMA(2) 15m of SUI/THB is already below your ฿95 line on Bitkub — it's at ฿88 now.",
			"SUI/THB · SMA(2) 15m ฿88 · already below line ฿95 · Bitkub", true,
		},
		{
			"under since before, thai", "th", DirBelow, 95, below, "SMA(2) 15m ของ SUI/THB อยู่ต่ำกว่าระดับ ฿95 ที่คุณตั้งไว้บน Bitkub อยู่แล้วครับ ตอนนี้อยู่ที่ ฿88",
			"SUI/THB · SMA(2) 15m ฿88 · อยู่ต่ำกว่าเส้น ฿95 อยู่แล้ว · Bitkub", true,
		},
		{
			"crossed on this bar", "en", DirAbove, 105, crossing, "SMA(2) 15m of SUI/THB just crossed above your ฿105 line on Bitkub — it's at ฿111 now.",
			"SUI/THB · SMA(2) 15m ฿111 · line ฿105 · Bitkub", false,
		},
		{
			"nothing before it", "en", DirAbove, 105, above[:2], "SMA(2) 15m of SUI/THB is already above your ฿105 line on Bitkub — it's at ฿122 now.",
			"SUI/THB · SMA(2) 15m ฿122 · already above line ฿105 · Bitkub", true,
		},
	} {
		for _, dated := range []bool{true, false} { // whether the event says when its bars closed
			t.Run(fmt.Sprintf("%s/dated=%v", tc.name, dated), func(t *testing.T) {
				ce := newCrossEnvWith(t, CrossConfig{Language: func() string { return tc.lang }})
				ce.add("a", KindIndicatorCross, ModeLive, fmt.Sprintf(`{"provider":"bitkub","symbol":"SUI/THB","timeframe":"15m",`+
					`"indicator":"sma","period":2,"direction":%q,"threshold":%v}`, tc.dir, tc.thr))
				var cs []proactive.Candidate
				if dated {
					cs = ce.read(tc.closes, 1, 0)
				} else {
					cs = ce.barOf("bitkub", "SUI/THB", "15m", tc.closes, ce.now, ce.now)
				}
				wantTold(t, cs, tc.title, tc.facts, tc.already)
			})
		}
	}
}

// Over the line when the alert was set and back before the read: it was above, and nobody
// knows when it crossed.
func TestIndicatorCross_AlreadyOverAndGoneBackSaysWas(t *testing.T) {
	for lang, want := range map[string][2]string{
		"en": {
			"SMA(2) 15m of SUI/THB was above your ฿105 line on Bitkub at 10 Mar 11:45 +07 — it's at ฿101 now.",
			"SUI/THB · SMA(2) 15m ฿101 · line ฿105 · was above it 10 Mar 11:45 +07 · Bitkub",
		},
		"th": {
			"SMA(2) 15m ของ SUI/THB อยู่เหนือระดับ ฿105 ที่คุณตั้งไว้บน Bitkub เมื่อ 10 มี.ค. 11:45 น. +07 ตอนนี้อยู่ที่ ฿101 ครับ",
			"SUI/THB · SMA(2) 15m ฿101 · เส้น ฿105 · อยู่เหนือเส้นเมื่อ 10 มี.ค. 11:45 น. +07 · Bitkub",
		},
	} {
		ce := lateEnv(t, lang, "")
		wantTold(t, ce.read([]float64{122, 122, 122, 80}, 2, 0), want[0], want[1], true)
	}
}
