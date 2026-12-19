package deltaneutral

import (
	"context"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"
)

// cadenceFutures reports a funding interval and serves a history of rows settlements stepH
// hours apart, cut to the row limit the monitor asks for (as an adapter does).
type cadenceFutures struct {
	*fakeFutures
	interval string
	stepH    int
	rows     int
	asked    int
}

func (f *cadenceFutures) FetchFuturesFundingRate(context.Context, string) (ccxt.FundingRate, error) {
	r, iv := f.rate, f.interval
	return ccxt.FundingRate{FundingRate: &r, Interval: &iv}, nil
}

func (f *cadenceFutures) FetchPublicFundingRateHistory(_ context.Context, _ string, _ *int64, limit int) ([]ccxt.FundingRateHistory, error) {
	f.asked = limit
	now := time.Now()
	var out []ccxt.FundingRateHistory
	for i := 0; i < f.rows && i < limit; i++ {
		ts, r := now.Add(-time.Duration(4+f.stepH*i)*time.Hour).UnixMilli(), 0.0001
		out = append(out, ccxt.FundingRateHistory{Timestamp: &ts, FundingRate: &r})
	}
	return out, nil
}

// The monitor sizes its history fetch by the symbol's cadence, so a 4h symbol's 12M window is
// covered (a limit sized for 8h would stop at 183 days and leave it nil), and an 8h one asks
// the 1100-odd rows it always did.
func TestMonitorCheck_HistoryRowsFollowTheCadence(t *testing.T) {
	for _, c := range []struct {
		interval string
		stepH    int
		wantRows int
	}{{"8h", 8, 1107}, {"4h", 4, 2214}} {
		fut := &cadenceFutures{
			fakeFutures: &fakeFutures{positions: []ccxt.Position{shortPos("CHZ/USDT:USDT", "short", 135, 10)}, mark: 0.033, rate: 0.0003},
			interval:    c.interval, stepH: c.stepH, rows: 4000,
		}
		spot := &fakeSpot{0.033, 1350}
		m := &Monitor{Providers: ProviderResolverFunc(func(providerID, _ string) (any, error) {
			if providerID == "spot" {
				return spot, nil
			}
			return fut, nil
		})}
		res, err := m.Check(context.Background(), monitorPlan())
		if err != nil {
			t.Fatal(err)
		}
		if fut.asked != c.wantRows {
			t.Errorf("%s: asked %d rows, want %d", c.interval, fut.asked, c.wantRows)
		}
		if s := res.Snapshot; s.Funding180dAPYPct == nil || s.Funding365dAPYPct == nil {
			t.Errorf("%s: 6M/12M must be covered with a year of history: %v %v", c.interval, s.Funding180dAPYPct, s.Funding365dAPYPct)
		}
	}
}
