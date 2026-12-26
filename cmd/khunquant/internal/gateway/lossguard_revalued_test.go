package gateway

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/snapshot"
)

// The day's loss state of a release that counted 5 THB of Webull cash at the 1,000 USD of
// the holdings: baseline 3,000, last 2,980. The next release values the account 1,000 lower.
// That is no loss: nothing trips and no other account is refused. The 20 USD already lost
// stay counted, and losses count again from the new baseline on.
func TestSampler_StateFromBeforeARevaluationIsNoLoss(t *testing.T) {
	const acct, limit = "webull/main", 50.0
	path := filepath.Join(t.TempDir(), "daily_loss.json")
	at := samplerEpoch.Add(-time.Minute).Format(time.RFC3339)
	old := fmt.Sprintf(`{"day":"2026-10-07","zone":"UTC","total_usd":0,"realized_loss_usd":0,"accounts":{%q:{"baseline_usd":3000,"baseline_at":%q,`+
		`"last_usd":2980,"last_sample_at":%q,"signature":"cash,option,stock"},"okx/main":{"baseline_usd":100,"baseline_at":%q,"last_usd":100,`+
		`"last_sample_at":%q,"signature":"spot"}}}`, acct, at, at, at, at)
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	now := samplerEpoch
	tr := &broker.DailyLossTracker{}
	tr.SetClock(func() time.Time { return now })
	tr.SetStorePath(path)
	tr.EnableEquityGuard([]string{acct, "okx/main"}, 15*time.Minute)

	total := 1980.0
	s := newTestSampler(tr, nil)
	s.now = func() time.Time { return now }
	s.collect = fixedCollect(&snapshot.CollectResult{
		AccountTotals: map[string]float64{acct: total, "okx/main": 100},
		AccountWallets: map[string][]string{
			acct: {"cash", "option", "stock", "valued:cash-at-rate"}, "okx/main": {"spot"},
		},
	}, nil)
	refused := 0
	for ; now.Before(samplerEpoch.Add(30 * time.Minute)); now = now.Add(time.Minute) {
		if now.Sub(samplerEpoch)%(5*time.Minute) == 0 {
			s.sampleOnce(context.Background())
		}
		if got := tr.TodayLossUSD(); got != 20 {
			t.Fatalf("+%s: loss today %v, want the 20 of before", now.Sub(samplerEpoch), got)
		}
		if err := tr.CheckDailyLossFor(limit, "okx/main"); err != nil {
			t.Fatalf("+%s: another account is refused: %v", now.Sub(samplerEpoch), err)
		}
		if err := tr.CheckDailyLossFor(limit, acct); err != nil {
			if !errors.Is(err, broker.ErrEquityUnknown) {
				t.Fatalf("+%s: %v", now.Sub(samplerEpoch), err)
			}
			refused++
		}
	}
	if refused >= 5 {
		t.Errorf("orders on the revalued account were refused for %d minutes, want less than one sample interval", refused)
	}
	if e := tr.Snapshot().Accounts[acct]; e.BaselineUSD != total || e.CarriedLossUSD != 20 {
		t.Errorf("account = %+v, want the new baseline and the old loss", e)
	}
	s.collect = fixedCollect(&snapshot.CollectResult{
		AccountTotals:  map[string]float64{acct: total - 40},
		AccountWallets: map[string][]string{acct: {"cash", "option", "stock", "valued:cash-at-rate"}},
	}, nil)
	s.sampleOnce(context.Background())
	if err := tr.CheckDailyLossFor(limit, acct); err == nil || errors.Is(err, broker.ErrEquityUnknown) {
		t.Errorf("60 USD lost today over a limit of 50: err = %v", err)
	}
}
