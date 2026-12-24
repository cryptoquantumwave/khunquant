package triggers

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive/engine"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// oneShotEnv runs price alerts through the real engine and the real governor, one tick at a
// time. A message counts as delivered at once.
type oneShotEnv struct {
	*crossEnv
	gov   *attention.Governor
	clock *perceptiontest.Clock
	eng   *engine.Engine
	price float64
	said  []string // the titles that went out
}

func newOneShotEnv(t *testing.T) *oneShotEnv {
	t.Helper()
	o := &oneShotEnv{crossEnv: newCrossEnv(t), clock: perceptiontest.NewClock(noon)}
	gov, err := attention.New(o.db, staticProfile{}, config.AttentionConfig{DailyBudget: 3, DedupWindowHours: 24}, "live", o.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	o.gov = gov
	o.eng = engine.New(engine.Options{WorldModel: o, Evaluator: stage{r: o.r}, Attention: gov, Dispatcher: o, Clock: o.clock})
	return o
}

func (o *oneShotEnv) Apply(_ context.Context, ev events.Event) (engine.Diff, error) {
	return worldmodel.Diff{Event: ev, At: ev.Time}, nil
}

func (o *oneShotEnv) View() engine.View {
	now := o.clock.Now()
	return crossView{now: now, prices: map[[2]string]crossPrice{{"okx", "BTC/USDT"}: {o.price, now, proactive.TrustExchange}}}
}

func (o *oneShotEnv) Dispatch(ctx context.Context, ds []attention.Decision) error {
	for _, d := range ds {
		if d.Disposition != proactive.DispNotify {
			continue
		}
		o.said = append(o.said, d.Candidate.Title)
		if err := o.gov.MarkDelivered(ctx, d, attention.Delivery{Delivered: true}); err != nil {
			return err
		}
	}
	return nil
}

// tickAt is a tick at the price after minutes from noon.
func (o *oneShotEnv) tickAfter(minutes int, price float64) {
	o.t.Helper()
	at := noon.Add(time.Duration(minutes) * time.Minute)
	o.clock.Advance(at.Sub(o.clock.Now()))
	o.at(at)
	o.price = price
	if err := o.eng.Step(context.Background(), events.Event{
		ID: "tick", Kind: events.KindPerceptionMarketTick, Time: at,
		Source: events.Source{Component: "perception", Name: "market"}, Trust: events.TrustPtr(proactive.TrustExchange),
	}); err != nil {
		o.t.Fatal(err)
	}
}

func (o *oneShotEnv) wantSaid(want ...string) {
	o.t.Helper()
	if len(o.said) != len(want) {
		o.t.Fatalf("said %q, want %q", o.said, want)
	}
	for i := range want {
		if o.said[i] != want[i] {
			o.t.Fatalf("said %q, want %q", o.said, want)
		}
	}
}

func (o *oneShotEnv) mode(id string) string { m, _, _ := o.row(id); return m }

const (
	saidCrossed = "BTC/USDT just crossed above your 60,000 line on OKX — it's at 60,500 now."
	saidAlready = "BTC/USDT is already above your 60,000 line on OKX — it's at 60,700 now."
)

// A one-shot alert whose line is crossed while the owner has it muted says nothing then, and
// is not used up: when the mute is over it says what still holds.
func TestOneShot_CrossedWhileMutedWaitsForTheMuteToEnd(t *testing.T) {
	o := newOneShotEnv(t)
	addOrigin(t, o.crossEnv, "a", KindPriceCross, ModeLive, OriginSetPriceAlert, priceParams("above", 60000, ""))
	o.tickAfter(0, 59000)
	if err := o.gov.Mute(context.Background(), "price_cross:", noon.Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	for m := 1; m < 60; m++ {
		o.tickAfter(m, 60500)
	}
	o.wantSaid()
	if o.mode("a") != ModeLive {
		t.Fatal("the alert was used up while it was muted")
	}
	// A muted alert does not write a row a minute.
	var rows int
	if err := o.db.QueryRow(`SELECT COUNT(*) FROM attention_decisions WHERE reason = 'muted'`).Scan(&rows); err != nil || rows < 1 || rows > 7 {
		t.Fatalf("%d muted rows in an hour, %v", rows, err)
	}
	for m := 60; m < 75; m++ {
		o.tickAfter(m, 60700)
	}
	o.wantSaid(saidAlready)
	if o.mode("a") != ModeOff {
		t.Fatal("a told one-shot is still on")
	}
}

// If the price went back meanwhile there is nothing to say, and the next crossing is one.
func TestOneShot_AfterAMuteTheNextCrossingIsNew(t *testing.T) {
	o := newOneShotEnv(t)
	addOrigin(t, o.crossEnv, "a", KindPriceCross, ModeLive, OriginSetPriceAlert, priceParams("above", 60000, ""))
	o.tickAfter(0, 59000)
	if err := o.gov.Mute(context.Background(), "price_cross:", noon.Add(5*time.Minute), ""); err != nil {
		t.Fatal(err)
	}
	o.tickAfter(1, 60500)
	o.tickAfter(5, 59900)
	o.wantSaid()
	o.tickAfter(6, 60500) // within the wait of the muted one
	o.wantSaid(saidCrossed)
}

// An alert set again after its last notice is a new request: the first message is not the
// answer to it. Set twice at once, the owner is told once.
func TestOneShot_SetAgainAfterItsNoticeSpeaksAgain(t *testing.T) {
	o := newOneShotEnv(t)
	add := func(id string) {
		addOrigin(t, o.crossEnv, id, KindPriceCross, ModeLive, OriginSetPriceAlert, priceParams("above", 60000, ""))
	}
	add("a")
	add("twin")
	o.tickAfter(0, 59000)
	o.tickAfter(1, 60500)
	o.wantSaid(saidCrossed)
	if o.mode("a") != ModeOff || o.mode("twin") != ModeOff {
		t.Fatal("an alert the owner has been told about is still on")
	}
	o.tickAfter(5, 59000)
	add("b")
	o.tickAfter(6, 59000)
	o.tickAfter(7, 60500)
	o.wantSaid(saidCrossed, saidCrossed)
}

// A rehearsal is not the owner being told: an alert that is live, and crosses while all
// triggers are in shadow, speaks when they are live again.
func TestOneShot_CrossedInGlobalShadowIsNotUsedUp(t *testing.T) {
	o := newOneShotEnv(t)
	addOrigin(t, o.crossEnv, "a", KindPriceCross, ModeLive, OriginSetPriceAlert, priceParams("above", 60000, ""))
	o.tickAfter(0, 59000)
	o.setGlobal(ModeShadow)
	o.tickAfter(1, 60500)
	o.wantSaid()
	o.setGlobal(ModeLive)
	o.tickAfter(12, 60700)
	o.wantSaid(saidAlready)
}

// A standing order's notice can be inhibited; it is not used up by that either. And a
// firing nobody was told of is not counted against the intent.
func TestOneShot_InhibitedStandingOrderWaits(t *testing.T) {
	o := newOneShotEnv(t)
	var fired int
	o.r.SetFireObserver(func(Firing) { fired++ })
	if _, err := o.r.Add(context.Background(), Spec{
		ID: "01HORDER", Kind: KindPriceCross, Mode: ModeLive, Origin: IntentOrderOrigin("01HORDER"), IntentID: "01HORDER",
		Params: json.RawMessage(priceParams("above", 60000, "")),
	}); err != nil {
		t.Fatal(err)
	}
	o.tickAfter(0, 59000)
	d, err := o.gov.Decide(context.Background(), proactive.Candidate{
		DedupKey: "dn_health:1:leg", TriggerID: "dn_health:1", Subject: "BTC/USDT", Severity: proactive.SeverityWarning, Title: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.gov.MarkDelivered(context.Background(), d, attention.Delivery{Delivered: true}); err != nil {
		t.Fatal(err)
	}
	o.tickAfter(1, 60500)
	o.wantSaid()
	if fired != 0 {
		t.Fatal("a firing the owner was not told of was counted")
	}
	for m := 2; m < 75; m++ {
		o.tickAfter(m, 60700)
	}
	o.wantSaid("Standing order: " + saidAlready)
	if fired != 1 {
		t.Fatalf("%d firings, want 1", fired)
	}
}
