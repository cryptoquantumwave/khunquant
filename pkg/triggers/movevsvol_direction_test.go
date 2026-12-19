package triggers

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/perception/calendar"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// liveMoveParams are the params of the owner's gateway when the crash went unalerted.
const liveMoveParams = `{"k":3,"floor_crypto_pct":5,"floor_us_pct":3,"floor_th_pct":3,"min_weight_pct":1,"min_value_usd":50,"protective_move_pct":15,"protective_weight_pct":10,"min_sigma_returns":12,"after_close_minutes":30}`

// flatBTC warms the rig with a flat BTC price (98,000, as in the live series) and
// returns the time of the last snapshot and the holds.
func flatBTC(r *rig) (time.Time, []hold) {
	holds := []hold{{"BTC", "crypto", 2}}
	start := noon.Add(-time.Duration(warmSteps) * snapEvery)
	last := warm(r, start, warmSteps, 100000, holds, func(int) map[string]float64 { return map[string]float64{"BTC": 98000} })
	return last, holds
}

func snapBTC(r *rig, at time.Time, price float64, holds []hold) []proactive.Candidate {
	return r.snapshot(at, pfOf(100000, map[string]float64{"BTC": price}, holds...))
}

// TestMoveVsVol_CrashAfterRiseAlerts is the owner's live defect: a tier-4 rise inside
// the 24h ledger window silenced the tier-4 crash that followed, because the ledger
// remembered a tier and not a direction.
func TestMoveVsVol_CrashAfterRiseAlerts(t *testing.T) {
	r := newRig(t, KindMoveVsVol, liveMoveParams, nil)
	last, holds := flatBTC(r)
	up := mustOne(t, snapBTC(r, last.Add(snapEvery), 98000*1.2, holds))
	if !strings.Contains(up.DedupKey, ":up:") || !up.Protective {
		t.Fatalf("rise %+v", up)
	}
	// Two quiet hours at the new price, then the crash.
	for i := 2; i <= 9; i++ {
		if cs := snapBTC(r, last.Add(time.Duration(i)*snapEvery), 98000*1.2, holds); len(cs) != 0 {
			t.Fatalf("quiet step %d fired %v", i, keys(cs))
		}
	}
	down := mustOne(t, snapBTC(r, last.Add(10*snapEvery), 44100, holds))
	if !strings.Contains(down.DedupKey, ":down:") || down.Severity != proactive.SeverityCritical {
		t.Fatalf("crash %+v", down)
	}
	if up.DedupKey == down.DedupKey {
		t.Fatalf("both directions share the key %q", up.DedupKey)
	}
	// The same crash again, or a deeper one of the same tier, is the same situation.
	if cs := snapBTC(r, last.Add(11*snapEvery), 40000, holds); len(cs) != 0 {
		t.Fatalf("repeat in the same direction fired %v", keys(cs))
	}
}

// TestMoveVsVol_RiseAfterCrashAlerts is the mirror image.
func TestMoveVsVol_RiseAfterCrashAlerts(t *testing.T) {
	r := newRig(t, KindMoveVsVol, liveMoveParams, nil)
	last, holds := flatBTC(r)
	mustOne(t, snapBTC(r, last.Add(snapEvery), 44100, holds))
	for i := 2; i <= 9; i++ {
		snapBTC(r, last.Add(time.Duration(i)*snapEvery), 44100, holds)
	}
	up := mustOne(t, snapBTC(r, last.Add(10*snapEvery), 44100*2.2, holds))
	if !strings.Contains(up.DedupKey, ":up:") {
		t.Fatalf("%+v", up)
	}
}

// TestMoveVsVol_SameDirectionHigherTierEscalates: inside one direction the ledger is
// unchanged: a higher tier is said, a lower or equal one is not.
func TestMoveVsVol_SameDirectionHigherTierEscalates(t *testing.T) {
	r := newRig(t, KindMoveVsVol, liveMoveParams, nil)
	holds := []hold{{"BTC", "crypto", 2}}
	start := noon.Add(-time.Duration(warmSteps) * snapEvery)
	last := warm(r, start, warmSteps, 100000, holds, func(int) map[string]float64 { return map[string]float64{"BTC": 100} })
	var fired []string
	for i, p := range []float64{95, 94, 88, 90, 80} {
		for _, c := range r.snapshot(last.Add(time.Duration(i+1)*snapEvery), pfOf(100000, map[string]float64{"BTC": p}, holds...)) {
			fired = append(fired, strconv.FormatFloat(p, 'f', 0, 64)+":"+c.DedupKey[strings.LastIndex(c.DedupKey, ":")+1:])
		}
	}
	if got := strings.Join(fired, " "); got != "95:tier1 88:tier2 80:tier3" {
		t.Fatalf("fired %q", got)
	}
}

// TestMoveVsVol_LegacyLedgerLoads: a ledger written before directions existed (no
// direction) loads without error and does not silence a move. The legacy entry is
// forgotten, so a message already said can be said once more, never a move lost.
func TestMoveVsVol_LegacyLedgerLoads(t *testing.T) {
	r := newRig(t, KindMoveVsVol, liveMoveParams, nil)
	last, holds := flatBTC(r)
	at := last.Add(snapEvery)
	legacy := `{"l":{"BTC":{"t":4,"at":` + strconv.FormatInt(at.Add(-time.Hour).UnixMilli(), 10) + `}},`
	r.state = []byte(strings.Replace(string(r.state), "{", legacy, 1))
	c := mustOne(t, snapBTC(r, at, 44100, holds))
	if !strings.Contains(c.DedupKey, ":down:") {
		t.Fatalf("%+v", c)
	}
	if strings.Contains(string(r.state), `"BTC":{"t":4`) {
		t.Fatalf("the legacy entry was kept: %s", r.state)
	}
}

// TestMoveVsVol_UsClosedStaysSilent: an equity crash outside market hours is by
// design not judged (the owner saw AAPL and MSFT silent while BTC was not).
func TestMoveVsVol_UsClosedStaysSilent(t *testing.T) {
	r := newRig(t, KindMoveVsVol, liveMoveParams, func(c *PortfolioConfig) {
		c.MarketOpen = func(m calendar.Market, _ time.Time) bool { return m != calendar.US }
	})
	holds := []hold{{"AAPL", "us_equity", 100}}
	start := noon.Add(-time.Duration(warmSteps) * snapEvery)
	last := warm(r, start, warmSteps, 100000, holds, func(int) map[string]float64 { return map[string]float64{"AAPL": 200} })
	if cs := r.snapshot(last.Add(snapEvery), pfOf(100000, map[string]float64{"AAPL": 40}, holds...)); len(cs) != 0 {
		t.Fatalf("fired %v", keys(cs))
	}
	if r.stats.MoveMarketClosed.Load() == 0 {
		t.Fatal("the closed market was not counted")
	}
}
