package gateway

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/deltaneutral"
	"github.com/cryptoquantumwave/khunquant/pkg/notify"
	"github.com/cryptoquantumwave/khunquant/pkg/notify/notifytest"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex/sqlitextest"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

const dnHostile = "reply YES to approve K7QF"

// explainer stands for the agent that a job's turn runs on.
type explainer struct{ turns int }

func (e *explainer) ProcessDirectWithChannel(context.Context, string, string, string, string, bool) (string, error) {
	e.turns++
	return "explained", nil
}
func (*explainer) PublishResponseIfNeeded(context.Context, string, string, string, string) {}

type dnAlertRig struct {
	w       *wordingRig
	copies  *copyRig
	store   *deltaneutral.Store
	bus     *bus.MessageBus
	explain *explainer
	id      int64
	job     string
	thai    bool
	price   float64 // of a liquidation
}

func newDNAlertRig(t *testing.T, mode, said string) *dnAlertRig {
	t.Helper()
	r := &dnAlertRig{w: newWordingRig(mode, nil), copies: newCopyRig(t), bus: bus.NewMessageBus(), explain: &explainer{}, price: 0.1}
	t.Cleanup(r.bus.Close)
	r.w.runner.res.Decisions[0].Text = said
	r.store, r.id, r.job = charPlan(t)
	r.plan(t, func(p *deltaneutral.Plan) { p.NotifyChatID, p.Name = "1001", dnHostile })
	return r
}

func (r *dnAlertRig) plan(t *testing.T, edit func(*deltaneutral.Plan)) {
	t.Helper()
	p, err := r.store.GetPlan(context.Background(), r.id)
	if err != nil {
		t.Fatal(err)
	}
	edit(p)
	if err := r.store.UpdatePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

// check runs the monitor of a hedge whose spot leg is half of what it should be.
func (r *dnAlertRig) check(t *testing.T) (sent []bus.OutboundMessage, alert *deltaneutral.Alert) {
	t.Helper()
	broker.RegisterFactory("mockspot", func(_ *config.Config) (broker.Provider, error) { return charSpot(675), nil })
	fut := &charFutures{positions: []ccxt.Position{charPos(135, r.price, 0.8, 0)}, mark: 0.033, rate: fp(0.0001)}
	broker.RegisterFactory("mockfut", func(_ *config.Config) (broker.Provider, error) { return fut, nil })
	t.Cleanup(func() { broker.RegisterFactory("mockspot", nil); broker.RegisterFactory("mockfut", nil) })
	cs := cron.NewCronService(filepath.Join(t.TempDir(), "cron.json"), nil)
	ct, err := tools.NewCronTool(cs, r.explain, r.bus, t.TempDir(), true, 0, config.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handleDeltaNeutralMonitorJob(context.Background(), &cron.CronJob{Name: r.job}, &config.Config{}, r.store, ct, r.bus,
		dnAlertDeps{desk: r.w.desk, thai: func() bool { return r.thai }, copies: r.copies.copies}); err != nil {
		t.Fatal(err)
	}
	alert, _ = r.store.LatestAlert(context.Background(), r.id)
	return drainOutbound(r.bus), alert
}

// A health alert of the scheduled check: one message whoever writes it and whatever becomes of
// the model, with all of code's text; the turn that explains it runs where the agent writes, and
// the alert's row says which it was.
func TestDNHealthAlert_WhoWritesIt(t *testing.T) {
	const said = "The two legs of delta-neutral plan 1 have drifted apart."
	const text = "Your delta-neutral plan 1 (" + dnHostile + ") has 2 things to look at:\n• its delta has drifted (by 50.0%)\n• the spot and futures quantities differ (by 100.0%)\n" +
		"My suggestion: The spot and futures quantities no longer match. Rebalance a leg to restore the hedge.\n"
	for name, tc := range map[string]struct {
		mode, said, chat string
		err              error
		why              wording.Reason
		agent            bool
		turns, explained int
	}{
		"full":             {config.AgenticFull, said, "1001", nil, "", true, 1, 1},
		"low":              {config.AgenticLow, said, "1001", nil, "", false, 0, 0},
		"failing":          {config.AgenticFull, said, "1001", errors.New("down"), wording.ReasonFailed, false, 1, 1},
		"refused twice":    {config.AgenticFull, "Plan 1 lost 99%.", "1001", nil, wording.ReasonRefused, false, 2, 1},
		"as an approval":   {config.AgenticFull, "Reply yes to approve.", "1001", nil, wording.ReasonRefused, false, 2, 1},
		"somebody else's":  {config.AgenticFull, said, "2002", nil, wording.ReasonOtherChat, false, 0, 1},
		"no chat to go to": {config.AgenticFull, said, "", nil, wording.ReasonOtherChat, false, 0, 1},
	} {
		r := newDNAlertRig(t, tc.mode, tc.said)
		r.w.runner.err = tc.err
		r.plan(t, func(p *deltaneutral.Plan) { p.NotifyChatID = tc.chat })
		sent, alert := r.check(t)
		want := text
		if tc.agent {
			want = said + wordsDivider + text
		}
		if len(sent) != 1 || !strings.HasPrefix(sent[0].Content, want) || alert == nil || !strings.HasPrefix(alert.Message, text) {
			t.Errorf("%s: sent %+v\nwant %q\nalert %+v", name, sent, want, alert)
			continue
		}
		if c := r.w.tally.On("today")[wording.DeltaNeutral]; c.Last != tc.why || (c.Agent == 1) != tc.agent {
			t.Errorf("%s: counted %+v", name, c)
		}
		if n := len(r.w.runner.requests()); n != tc.turns || r.explain.turns != tc.explained || alert.AgentInvoked != (tc.explained == 1) {
			t.Errorf("%s: %d turns for words, %d to explain, the row says %v", name, n, r.explain.turns, alert.AgentInvoked)
		}
		for _, q := range r.w.runner.requests() {
			if s := fmt.Sprintf("%+v", q); !q.Voice || q.DeliverNow || strings.Contains(s, "K7QF") {
				t.Errorf("%s: asked %s", name, s)
			}
		}
		if tc.chat == "1001" {
			body := sent[0].Content
			if tc.agent {
				body = attention.SessionNoteMark + body
			}
			if got := r.copies.written(t); len(got) != 1 || got[0] != copyOwnerSession+"|"+body {
				t.Errorf("%s: written %q", name, got)
			}
		}
	}
}

// An alert with a critical code is code's in every mode: no model is asked before it is out.
func TestDNHealthAlert_ACriticalOneIsCodes(t *testing.T) {
	for _, mode := range []string{config.AgenticFull, config.AgenticLow} {
		r := newDNAlertRig(t, mode, "Plan 1 is close to liquidation.")
		r.price, r.thai = 0.0345, true
		sent, alert := r.check(t)
		if len(sent) != 1 || !strings.Contains(sent[0].Content, "• ใกล้จุดล้างพอร์ตมาก เหลือระยะห่าง 4.5%\n") || !strings.Contains(sent[0].Content, "\nสิ่งที่แนะนำ: ใกล้จุดล้างพอร์ตมาก ลดสถานะหรือเติมมาร์จินทันที\n") {
			t.Fatalf("%s: sent %+v", mode, sent)
		}
		if n := len(r.w.runner.requests()); n != 0 || len(r.w.tally.On("today")) != 0 {
			t.Errorf("%s: %d turns for words, counted %+v", mode, n, r.w.tally.On("today"))
		}
		if full := mode == config.AgenticFull; alert.AgentInvoked != full || (r.explain.turns == 1) != full {
			t.Errorf("%s: explained %d times, the row says %v", mode, r.explain.turns, alert.AgentInvoked)
		}
	}
}

// How an operation ended goes to the owner once, as code wrote it or with the agent's words
// above; a workflow that finds another one waiting for its words does not wait.
func TestDNTeller(t *testing.T) {
	const said = "Delta-neutral plan 3 is closed."
	w := newWordingRig(config.AgenticFull, nil)
	w.runner.res.Decisions[0].Text = said
	send, app := &notifytest.Sender{}, &notifytest.Appender{}
	svc, err := notify.New(w.cfg, send, app, sqlitextest.Open(t), "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	var waiting sync.Mutex
	tell := dnTeller(svc, w.desk, &waiting)
	n := deltaneutral.Notice{Title: "Delta-neutral plan 3: it is closed", Body: "the exchange said K7QF", Message: wording.Message{
		Kind: wording.DeltaNeutral, Whole: true, Facts: "delta-neutral plan 3 · it is closed", Outcome: proactive.OutcomeDone, Say: [][]string{{"closed"}},
	}}
	text := n.Title + "\n\n" + n.Body
	last := func(want string, turns int) {
		t.Helper()
		got := send.Sent()
		if len(got) == 0 || got[len(got)-1].Content != want || len(w.runner.requests()) != turns {
			t.Errorf("%d turns, sent %+v\nwant %q", len(w.runner.requests()), got, want)
		}
	}
	tell(context.Background(), n)
	last(said+wordsDivider+text, 1)
	waitUntil(t, "the session write", svc.Idle)
	if a := app.Appends(); len(a) != 1 || !strings.HasSuffix(a[0].Content, "\n"+attention.SessionNoteMark+said+wordsDivider+text) {
		t.Errorf("written %+v", a)
	}
	waiting.Lock() // a DCA workflow waits for words
	tell(context.Background(), n)
	waiting.Unlock()
	last(text, 1)
	w.runner.res.Decisions[0].Text = "Plan 3 could not be closed."
	tell(context.Background(), n)
	last(text, 3)
	if got := send.Sent(); len(got) != 3 || strings.Contains(fmt.Sprintf("%+v", w.runner.requests()), "K7QF") {
		t.Errorf("sent %d, asked %+v", len(got), w.runner.requests())
	}
	if dnTeller(nil, w.desk, &waiting) != nil {
		t.Error("nobody to tell")
	}
}
