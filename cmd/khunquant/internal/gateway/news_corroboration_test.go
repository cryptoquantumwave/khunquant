package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// newsToTrigger hands what the news source emits to the news_relevant trigger.
type newsToTrigger struct {
	t     *testing.T
	store *worldmodel.Store
	tr    triggers.Trigger
	cands []proactive.Candidate
}

func (p *newsToTrigger) Emit(ev events.Event) {
	d, err := p.store.Apply(context.Background(), ev)
	if err != nil {
		p.t.Fatal(err)
	}
	if ev.Kind != events.KindPerceptionNewsItem {
		return
	}
	cs, err := p.tr.Evaluate(context.Background(), p.store.View(), d, &triggers.State{})
	if err != nil {
		p.t.Fatal(err)
	}
	p.cands = append(p.cands, cs...)
}
func (p *newsToTrigger) EmitLatest(ev events.Event)           { p.Emit(ev) }
func (p *newsToTrigger) EmitNonBlocking(ev events.Event) bool { p.Emit(ev); return true }

type pageText struct{}

func (pageText) Fetch(context.Context, string, int) (string, error) {
	return "the exchange was hacked", nil
}

// One site in the search for the asset, a second in the follow-up search: the trigger
// fires once, with both. With the same site in both searches it does not.
func TestNewsCorroboration_TheFollowUpReachesTheTrigger(t *testing.T) {
	const first = "https://wire-one.example.com/a"
	for name, c := range map[string]struct {
		second string
		want   int
	}{
		"a second site":  {"https://wire-two.sample.org/b", 1},
		"the same again": {"https://news.example.com/b", 0},
	} {
		t.Run(name, func(t *testing.T) {
			clock := perceptiontest.NewClock(partialStart)
			store, err := worldmodel.NewStore(context.Background(), nil, clock)
			if err != nil {
				t.Fatal(err)
			}
			tr, err := triggers.NewsRelevantFactory(triggers.Spec{ID: triggers.NewsSpecID, Kind: triggers.KindNewsRelevant})
			if err != nil {
				t.Fatal(err)
			}
			out := &newsToTrigger{t: t, store: store, tr: tr}
			reply := `{"asset":"BTC","relevant":true,"direction":"down","magnitude":"high","event_type":"hack",` +
				`"published_at":"` + partialStart.Add(-time.Hour).Format(time.RFC3339) + `","summary":"Hacked."}`
			sources.NewNews(sources.NewsOptions{
				Search: searchFunc(func(_ context.Context, q string, _ int) ([]string, error) {
					if q == "BTC hack news" {
						return []string{first, c.second}, nil
					}
					return []string{first}, nil
				}),
				Fetch: pageText{}, Complete: &recordingCompleter{reply: reply},
				Seen: &memNewsSeen{seen: map[string]bool{}}, Clock: clock,
				Assets: func(context.Context) []sources.NewsAsset {
					return []sources.NewsAsset{{Symbol: "BTC", Watched: true}}
				},
				MaxParsesPerRun: 3, MaxParsesPerDay: 12,
			}).Run(context.Background(), out)
			if len(out.cands) != c.want {
				t.Fatalf("%d candidates, want %d: %+v", len(out.cands), c.want, out.cands)
			}
			if c.want == 1 && out.cands[0].Evidence["corroboration"] != 2 {
				t.Errorf("evidence %+v", out.cands[0].Evidence)
			}
			if c.want == 1 && (out.cands[0].Trust != proactive.TrustUntrusted || out.cands[0].Subject != "BTC") {
				t.Errorf("candidate %+v", out.cands[0])
			}
		})
	}
}
