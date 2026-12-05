package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox/simclock"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex/sqlitextest"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// langPriceView is the slice of the world a price_cross trigger reads.
type langPriceView struct {
	worldmodel.View
	now time.Time
	p   float64
}

func (v langPriceView) Now() time.Time { return v.now }
func (v langPriceView) Fresh(at time.Time, maxAge time.Duration) bool {
	return !at.IsZero() && v.now.Sub(at) <= maxAge
}
func (v langPriceView) Price(string, string) (float64, time.Time, bool) { return v.p, v.now, true }
func (v langPriceView) PriceTrust(string, string) (proactive.Trust, bool) {
	return proactive.TrustExchange, true
}

func ownerLangDeps(t *testing.T, clk simclock.Clock) (assemblyDeps, *intent.Store, *sharedResources) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	shared := newSharedResources()
	shared.Clock = clk
	t.Cleanup(func() { _ = shared.Close() })
	d := assemblyDeps{Cfg: cfg, Shared: shared}
	db, err := proactiveDB(d)
	if err != nil {
		t.Fatal(err)
	}
	st, err := intent.NewStore(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return d, st, shared
}

func putLang(t *testing.T, st *intent.Store, lang string) {
	t.Helper()
	p := intent.DefaultProfile()
	p.Language = lang
	if _, err := st.PutProfile(context.Background(), p, "test", proactive.TrustUserAuthored); err != nil {
		t.Fatalf("put profile %s: %v", lang, err)
	}
}

func isThaiTitle(s string) bool {
	return strings.Contains(s, "ขึ้นทะลุระดับ") && !strings.Contains(s, "crossed above")
}

// A profile change made while the gateway runs reaches the alert titles within the
// cache window, with no restart: the trigger is built once, from the wiring, at
// language en, and a later crossing is titled in Thai.
func TestOwnerLanguage_ProfileChangeAppliesWithoutRestart(t *testing.T) {
	clk := simclock.NewSim(time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC))
	d, st, _ := ownerLangDeps(t, clk)
	putLang(t, st, intent.LanguageEnglish)
	ctx := context.Background()

	reg, err := triggers.NewRegistry(ctx, sqlitextest.Open(t), func() string { return triggers.ModeLive },
		alertTriggerFactories(d), triggers.WithClock(clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Add(ctx, triggers.Spec{ID: "a1", Kind: triggers.KindPriceCross, Mode: triggers.ModeLive, Origin: "test",
		Params: json.RawMessage(`{"provider":"okx","symbol":"BTC/USDT","direction":"above","threshold":60000,"recurring":true,"cooldown_minutes":1}`)}); err != nil {
		t.Fatal(err)
	}

	tick := func(price float64) []proactive.Candidate {
		t.Helper()
		diff := worldmodel.Diff{Event: events.Event{ID: "ev", Kind: events.KindPerceptionMarketTick, Trust: events.TrustPtr(proactive.TrustExchange)}, At: clk.Now()}
		cs, err := reg.Evaluate(ctx, langPriceView{now: clk.Now(), p: price}, diff)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(cs))
		for _, c := range cs {
			ids = append(ids, c.ID)
		}
		reg.Committed(ctx, ids)
		return cs
	}
	step := func(dt time.Duration) {
		t.Helper()
		if _, err := clk.Advance(ctx, clk.Now().Add(dt), nil); err != nil {
			t.Fatal(err)
		}
	}
	// cross takes the price below the line and then above it, a minute apart, and
	// returns the title of the crossing.
	cross := func() string {
		t.Helper()
		if cs := tick(59000); len(cs) != 0 {
			t.Fatalf("below the line fired: %+v", cs)
		}
		step(time.Minute)
		cs := tick(61000)
		if len(cs) != 1 {
			t.Fatalf("the crossing produced %d candidates, want 1", len(cs))
		}
		step(2 * time.Minute) // past the cooldown
		return cs[0].Title
	}

	if got := cross(); !strings.Contains(got, "crossed above") {
		t.Fatalf("English title = %q", got)
	}

	putLang(t, st, intent.LanguageThai)

	if got := cross(); !isThaiTitle(got) {
		t.Fatalf("title after the window is not Thai: %q", got)
	}
}

// The language is cached for the window (no read per evaluation) and read again after it.
func TestOwnerLanguage_CachesForTheWindow(t *testing.T) {
	clk := simclock.NewSim(time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC))
	d, st, _ := ownerLangDeps(t, clk)
	putLang(t, st, intent.LanguageEnglish)
	lang := newOwnerLanguage(d, ownerLanguageTTL)
	putLang(t, st, intent.LanguageThai)
	adv := func(dt time.Duration) {
		t.Helper()
		if _, err := clk.Advance(context.Background(), clk.Now().Add(dt), nil); err != nil {
			t.Fatal(err)
		}
	}
	adv(ownerLanguageTTL - time.Second)
	if got := lang(); got != intent.LanguageEnglish {
		t.Fatalf("inside the window the language is %q, want the cached en", got)
	}
	adv(time.Second)
	if got := lang(); got != intent.LanguageThai {
		t.Fatalf("after the window the language is %q, want th", got)
	}
}

// A read that fails keeps the last good value; with no configuration the language is
// English.
func TestOwnerLanguage_ErrorKeepsLastGood(t *testing.T) {
	clk := simclock.NewSim(time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC))
	d, st, shared := ownerLangDeps(t, clk)
	putLang(t, st, intent.LanguageThai)
	lang := newOwnerLanguage(d, time.Second)
	if got := lang(); got != intent.LanguageThai {
		t.Fatalf("language = %q, want th", got)
	}
	// Every later read fails: the shared database is closed under the store.
	if err := shared.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := clk.Advance(context.Background(), clk.Now().Add(time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	if got := lang(); got != intent.LanguageThai {
		t.Fatalf("after a failed read the language is %q, want the last good th", got)
	}
	if got := newOwnerLanguage(assemblyDeps{}, time.Second)(); got != intent.LanguageEnglish {
		t.Fatalf("no config: %q, want en", got)
	}
}
