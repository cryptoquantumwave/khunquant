package triggers

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/ta"
)

func bangkok(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Bangkok")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// lateEnv is a cross environment with a 15m SMA(2) alert above 105, so that the value
// of each bar is the mean of its close and the one before.
func lateEnv(t *testing.T, lang, extra string) *crossEnv {
	t.Helper()
	loc := bangkok(t)
	ce := newCrossEnvWith(t, CrossConfig{
		Language: func() string { return lang },
		Location: func() *time.Location { return loc },
	})
	ce.add("a", KindIndicatorCross, ModeLive, `{"provider":"bitkub","symbol":"SUI/THB","timeframe":"15m",`+
		`"indicator":"sma","period":2,"direction":"above","threshold":105`+extra+`}`)
	return ce
}

// read evaluates one event in which the last n of closes are new, the newest of them
// closed age ago.
func (ce *crossEnv) read(closes []float64, n int, age time.Duration) []proactive.Candidate {
	ce.t.Helper()
	c := perception.CandleClose{
		Provider: "bitkub", Symbol: "SUI/THB", Timeframe: "15m", Closes: closes, At: ce.now,
		BarLength: 15 * time.Minute,
	}
	newest := ce.now.Add(-age)
	for i := n - 1; i >= 0; i-- {
		c.ClosedAt = append(c.ClosedAt, newest.Add(-time.Duration(i)*15*time.Minute))
	}
	d := exchangeDiff(events.KindPerceptionMarketCandleClosed, ce.now)
	d.Payload = testCandle(c)
	cs, err := ce.r.Evaluate(context.Background(), crossView{now: ce.now}, d)
	if err != nil {
		ce.t.Fatal(err)
	}
	ce.r.Committed(context.Background(), idsOf(cs))
	return cs
}

func TestIndicatorCross_MiddleBarOfACatchUpReadFiresOnceWithItsTime(t *testing.T) {
	for lang, want := range map[string]string{
		"en": "SMA(2) 15m of SUI/THB crossed above your ฿105 line on Bitkub at 10 Mar 11:45 +07 — it's at ฿101 now.",
		"th": "SMA(2) 15m ของ SUI/THB ขึ้นทะลุระดับ ฿105 ที่คุณตั้งไว้บน Bitkub เมื่อ 10 มี.ค. 11:45 น. +07 ตอนนี้อยู่ที่ ฿101 ครับ",
	} {
		t.Run(lang, func(t *testing.T) {
			ce := lateEnv(t, lang, `,"recurring":true`)
			ce.read([]float64{100, 100}, 1, 0)
			// values of the three new bars: 100, 111, 101.
			cs := ce.read([]float64{100, 100, 122, 80}, 3, 0)
			if len(cs) != 1 {
				t.Fatalf("%d candidates, want 1", len(cs))
			}
			if cs[0].Title != want {
				t.Fatalf("title = %q\nwant    %q", cs[0].Title, want)
			}
			ev := cs[0].Evidence
			if ev["value"] != 101.0 || ev["crossed_value"] != 111.0 || ev["crossed_at"] == nil {
				t.Fatalf("evidence = %+v", ev)
			}
		})
	}
}

func TestIndicatorCross_LateBelowTitle(t *testing.T) {
	for lang, want := range map[string]string{
		"en": "SMA(2) 15m of SUI/THB fell below your ฿95 line on Bitkub at 10 Mar 11:45 +07 — it's at ฿99 now.",
		"th": "SMA(2) 15m ของ SUI/THB ลงต่ำกว่าระดับ ฿95 ที่คุณตั้งไว้บน Bitkub เมื่อ 10 มี.ค. 11:45 น. +07 ตอนนี้อยู่ที่ ฿99 ครับ",
	} {
		t.Run(lang, func(t *testing.T) {
			loc := bangkok(t)
			ce := newCrossEnvWith(t, CrossConfig{Language: func() string { return lang }, Location: func() *time.Location { return loc }})
			ce.add("b", KindIndicatorCross, ModeLive, `{"provider":"bitkub","symbol":"SUI/THB","timeframe":"15m",`+
				`"indicator":"sma","period":2,"direction":"below","threshold":95}`)
			ce.read([]float64{100, 100}, 1, 0)
			cs := ce.read([]float64{100, 100, 78, 120}, 3, 0)
			if len(cs) != 1 || cs[0].Title != want {
				t.Fatalf("got %+v\nwant %q", cs, want)
			}
		})
	}
}

func TestIndicatorCross_NewestBarOfACatchUpReadSaysNow(t *testing.T) {
	ce := lateEnv(t, "en", "")
	ce.read([]float64{100, 100}, 1, 0)
	cs := ce.read([]float64{100, 100, 100, 100, 122}, 3, 0)
	if len(cs) != 1 || cs[0].Title != "SMA(2) 15m of SUI/THB just crossed above your ฿105 line on Bitkub — it's at ฿111 now." {
		t.Fatalf("got %+v", cs)
	}
}

func TestIndicatorCross_OneFiringPerRead(t *testing.T) {
	ce := lateEnv(t, "en", `,"recurring":true,"cooldown_minutes":1`)
	ce.read([]float64{100, 100}, 1, 0)
	// values: 111, 90, 111: two crossings in one read.
	if cs := ce.read([]float64{100, 100, 122, 58, 164}, 3, 0); len(cs) != 1 {
		t.Fatalf("%d candidates, want 1", len(cs))
	}
}

func TestIndicatorCross_OldBarsMoveTheStateAndDoNotFire(t *testing.T) {
	// a 10 hour gap: 40 bars, the crossing at the start of it, over and done.
	closes := []float64{100, 100, 122}
	for i := 0; i < 39; i++ {
		closes = append(closes, 80)
	}
	ce := lateEnv(t, "en", "")
	ce.read([]float64{100, 100}, 1, 0)
	if cs := ce.read(closes, 40, 0); len(cs) != 0 {
		t.Fatalf("an old crossing fired: %+v", cs)
	}
	if mode, _, _ := ce.row("a"); mode != ModeLive {
		t.Fatalf("a one-shot alert was used up by an old crossing: %s", mode)
	}
	// it is still armed.
	ce.now = ce.now.Add(15 * time.Minute)
	if cs := ce.read(append(closes, 140), 1, 0); len(cs) != 1 {
		t.Fatalf("the next crossing: %d candidates", len(cs))
	}
}

func TestIndicatorCross_StillOverTheLineAfterAGapFollowsTheAlertsRules(t *testing.T) {
	over := []float64{100, 100, 122}
	for i := 0; i < 39; i++ {
		over = append(over, 130)
	}
	t.Run("armed before the gap", func(t *testing.T) {
		ce := lateEnv(t, "en", "")
		ce.read([]float64{100, 100}, 1, 0)
		// it went over 9 h 45 min before the newest bar, and the message says so.
		const want = "SMA(2) 15m of SUI/THB crossed above your ฿105 line on Bitkub at 10 Mar 02:15 +07 — it's at ฿130 now."
		if cs := ce.read(over, 40, 0); len(cs) != 1 || cs[0].Title != want {
			t.Fatalf("got %+v\nwant %q", cs, want)
		}
	})
	t.Run("first observation, fire_if_already false", func(t *testing.T) {
		ce := lateEnv(t, "en", `,"fire_if_already":false`)
		if cs := ce.read(over, 40, 0); len(cs) != 0 {
			t.Fatalf("fired: %+v", cs)
		}
	})
	t.Run("first observation, fire_if_already", func(t *testing.T) {
		ce := lateEnv(t, "en", "")
		// nobody saw it cross, so neither a time nor a crossing is claimed.
		const want = "SMA(2) 15m of SUI/THB is already above your ฿105 line on Bitkub — it's at ฿130 now."
		if cs := ce.read(over, 40, 0); len(cs) != 1 || cs[0].Title != want {
			t.Fatalf("got %+v\nwant %q", cs, want)
		}
	})
	t.Run("already fired before the gap", func(t *testing.T) {
		ce := lateEnv(t, "en", `,"recurring":true`)
		if cs := ce.read([]float64{130, 130}, 1, 0); len(cs) != 1 {
			t.Fatal("setup")
		}
		ce.now = ce.now.Add(10 * time.Hour)
		if cs := ce.read(over, 40, 0); len(cs) != 0 {
			t.Fatalf("fired again without a retreat: %+v", cs)
		}
	})
}

func TestIndicatorCross_AgeLimit(t *testing.T) {
	for _, tc := range []struct {
		age  time.Duration
		want int
	}{{59 * time.Minute, 1}, {61 * time.Minute, 0}} {
		ce := lateEnv(t, "en", "")
		ce.read([]float64{100, 100}, 1, 0)
		if cs := ce.read([]float64{100, 100, 122}, 1, tc.age); len(cs) != tc.want {
			t.Errorf("a bar closed %s ago: %d candidates, want %d", tc.age, len(cs), tc.want)
		}
	}
}

// The owner's case: a 15m RSI alert, read late enough to hold several bars. RSI is over
// 70 at the 04:30 close only.
func TestIndicatorCross_RSICrossingThatReversesIsStillTold(t *testing.T) {
	closes := []float64{100}
	for i := 0; i < 99; i++ { // a gentle fall with small bounces: RSI well under 70
		closes = append(closes, closes[len(closes)-1]+[]float64{-1, 0.5}[i%2])
	}
	base := len(closes)
	last := closes[len(closes)-1]
	closes = append(closes, last+20, last-10, last-12, last-14)
	rsi := func(end int) float64 { s := ta.RSI(closes[end-100:end], 14); return s[len(s)-1] }
	if rsi(base+1) <= 70 || rsi(len(closes)) >= 70 {
		t.Fatalf("fixture: RSI %v then %v", rsi(base+1), rsi(len(closes)))
	}
	ce := newCrossEnv(t)
	ce.add("r", KindIndicatorCross, ModeLive, `{"provider":"bitkub","symbol":"SUI/THB","timeframe":"15m",`+
		`"indicator":"rsi","period":14,"direction":"above","threshold":70}`)
	ce.read(closes[base-100:base], 1, 0)
	cs := ce.read(closes[base-99:], 4, 0) // lookback + 3, as the source sends it
	if len(cs) != 1 {
		t.Fatalf("%d candidates, want 1", len(cs))
	}
	if got := cs[0].Evidence["crossed_value"].(float64); got != rsi(base+1) {
		t.Errorf("value at the crossing = %v, want %v as a read at that bar would give", got, rsi(base+1))
	}
}

// The DCA gate keeps and judges the newest closes of a catch-up event, as of any other.
func TestDCADue_JudgesTheNewestClosesOfACatchUpEvent(t *testing.T) {
	d := newDCAEnv(t, dcaGate1d())
	closes := rising(203) // the gate's 200 and three more behind the first new bar
	d.candles(closes, lastBar(), proactive.TrustExchange)
	if cs := d.due(7, health(dcaSlot)); len(cs) != 1 {
		t.Fatalf("%d candidates", len(cs))
	}
	if got := d.gate.closes[0]; len(got) != 200 || got[199] != closes[202] || got[0] != closes[3] {
		t.Fatalf("the gate saw %d closes from %v to %v", len(got), got[0], got[len(got)-1])
	}
}

// The longest late title, with the standing-order prefix, is not clipped.
func TestCrossTitle_LateOneFitsATitle(t *testing.T) {
	symbol := strings.Repeat("W", maxAlertTokenLen)
	when := whenText(true, noon.AddDate(-1, 0, 0), noon)
	got := "คำสั่งประจำ: " + crossTitle(true, "MACD signal 15m ของ "+symbol, false, "settrade",
		"-12345.12345678", "-12345.12345678", crossed{already: true, when: when})
	if len(got) > MaxTitleBytes || strings.HasSuffix(got, "…") {
		t.Fatalf("%d bytes: %s", len(got), got)
	}
}
