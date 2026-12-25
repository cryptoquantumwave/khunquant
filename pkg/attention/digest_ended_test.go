package attention

import (
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
)

func staleCand(key, title string, accountsKey string, accounts ...string) proactive.Candidate {
	c := cand(key, info)
	c.Subject, c.Title = "source:portfolio", title
	if accountsKey != "" {
		c.Evidence = map[string]any{accountsKey: accounts}
	}
	return c
}

var (
	outage   = staleCand("data_stale:portfolio:stale1", "Portfolio data can't be read.", "")
	restored = staleCand("data_stale:portfolio:ok1", "Portfolio data is back.", "")
	twoOut   = staleCand("data_stale:accounts:out1", "I can't read 2 accounts.", "accounts_out", "okx/a", "okx/b")
	oneBack  = staleCand("data_stale:accounts:back2", "I can read a again.", "accounts_back", "okx/a")
	restBack = staleCand("data_stale:accounts:back3", "I can read b again.", "accounts_back", "okx/b")
)

func TestDigest_OnlyEndedOutagesIsNotSent(t *testing.T) {
	for name, cs := range map[string][]proactive.Candidate{
		"outage and recovery":      {outage, restored},
		"recovery alone":           {restored},
		"accounts all back":        {twoOut, oneBack, restBack},
		"an account recovery only": {oneBack},
		"account back with its source": {
			twoOut, restBack, staleCand("data_stale:portfolio:ok1", "Portfolio data is back.", "accounts_back", "okx/a"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPrimed(t)
			var ds []Decision
			for _, c := range cs {
				ds = append(ds, e.submit(c))
			}
			e.tickAt(bkkAt(1, 8, 0))
			if n := len(e.del.messages()); n != 0 {
				t.Fatalf("sent %d: %+v", n, e.del.messages()[0])
			}
			for _, d := range ds {
				if n := e.count(`SELECT COUNT(*) FROM attention_decisions
					WHERE id = ? AND delivered = 0 AND disposition = 'drop' AND reason = ?`, d.ID, ReasonEndedBeforeDigest); n != 1 {
					t.Fatalf("decision %s is not closed", d.Candidate.DedupKey)
				}
			}
			if n := e.count(`SELECT COUNT(*) FROM attention_digest_queue WHERE flushed_ms IS NULL`); n != 0 {
				t.Fatalf("%d items left in the queue", n)
			}
			if n := e.count(`SELECT COUNT(*) FROM attention_state`); n != 0 {
				t.Fatalf("%d items recorded as said", n)
			}
			e.tickAt(bkkAt(2, 8, 0))
			if n := len(e.del.messages()); n != 0 {
				t.Fatalf("came back the next day: %d", n)
			}
		})
	}
}

func TestDigest_WithAnythingElseIsSentWhole(t *testing.T) {
	price := cand("price_cross:bitkub:SUI/THB:above:30", info)
	for name, cs := range map[string][]proactive.Candidate{
		"ended outage and a price alert": {outage, restored, price},
		"an outage still going on":       {outage},
		"one account still out":          {twoOut, oneBack},
		"an outage after its recovery":   {restored, staleCand("data_stale:portfolio:stale2", "again", "")},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPrimed(t)
			for _, c := range cs {
				e.submit(c)
			}
			e.tickAt(bkkAt(1, 8, 0))
			dgs := e.digests()
			if len(dgs) != 1 || len(dgs[0].Decisions) != len(cs) {
				t.Fatalf("digests = %+v", dgs)
			}
		})
	}
}

// The recovery need not be in the queue: it may have been told already.
func TestDigest_OutageEndedByADecisionOutsideTheQueue(t *testing.T) {
	e := newPrimed(t)
	e.submit(outage)
	back := restored
	back.Severity = proactive.SeverityNotice
	e.send(back)
	sent := len(e.del.messages())
	e.tickAt(bkkAt(1, 8, 0))
	if n := len(e.digests()); n != 0 {
		t.Fatalf("%d digests (%d messages before)", n, sent)
	}
}

func TestRenderDigest_AnOldOutageShowsItsDate(t *testing.T) {
	at, now := bkkAt(-1, 4, 59), bkkAt(0, 8, 0) // 9 March, seen on 10 March
	source := Decision{Candidate: outage, At: at}
	accounts := Decision{Candidate: staleCand("data_stale:accounts:out1", "I can't read OKX Main (OKX).", "accounts_out", "okx/OKX Main"), At: at}
	live := dataView(src("portfolio", proactive.DataQuiet, at, at), acct("okx/OKX Main", proactive.DataUnreadable, at, now))
	render := func(d Decision, thai bool) string {
		_, body, _ := (&Digest{Items: []Decision{d}, Thai: thai, Now: now}).render(live)
		return body
	}
	for _, tc := range []struct {
		thai bool
		d    Decision
		want string
	}{
		{false, source, "Data sources\n• Portfolio data: paused since 9 Mar 04:59"},
		{true, source, "แหล่งข้อมูล\n• ข้อมูลพอร์ต: ไม่มีข้อมูลเข้าตั้งแต่ 9 มี.ค. 04:59"},
		{false, accounts, "Data sources\n• Can't read: OKX Main (OKX) since 9 Mar 04:59"},
		{true, accounts, "แหล่งข้อมูล\n• อ่านไม่ได้: OKX Main (OKX) ตั้งแต่ 9 มี.ค. 04:59"},
	} {
		if body := render(tc.d, tc.thai); body != tc.want {
			t.Errorf("body %q\nwant %q", body, tc.want)
		}
	}
	// Today's shows only the hour.
	source.At = bkkAt(0, 4, 59)
	if body := render(source, false); body != "Data sources\n• Portfolio data: paused since 04:59" {
		t.Errorf("body %q", body)
	}
}

// An owner who was told of an outage is told that it ended, once.
func TestDigest_TheEndOfAToldOutageIsSent(t *testing.T) {
	told := func(c proactive.Candidate) proactive.Candidate {
		c.Severity = notice
		return c
	}
	sourceWithAccounts := staleCand("data_stale:portfolio:stale1", "Portfolio data can't be read.", "accounts_out", "okx/b")
	for name, tc := range map[string]struct{ told, queued []proactive.Candidate }{
		"a source outage":             {[]proactive.Candidate{told(outage)}, []proactive.Candidate{restored}},
		"an account among those told": {[]proactive.Candidate{told(twoOut)}, []proactive.Candidate{oneBack}},
		"an account back with its source": {
			[]proactive.Candidate{told(twoOut)},
			[]proactive.Candidate{staleCand("data_stale:portfolio:ok7", "back", "accounts_back", "okx/a")},
		},
		"an account the source's notice listed": {[]proactive.Candidate{told(sourceWithAccounts)}, []proactive.Candidate{restBack}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPrimed(t)
			for _, c := range tc.told {
				e.send(c)
			}
			for _, c := range tc.queued {
				e.submit(c)
			}
			e.tickAt(bkkAt(1, 8, 0))
			dgs := e.digests()
			if len(dgs) != 1 || len(dgs[0].Decisions) != len(tc.queued) {
				t.Fatalf("digests = %+v", dgs)
			}
			e.tickAt(bkkAt(2, 8, 0))
			if n := len(e.digests()); n != 1 {
				t.Fatalf("%d digests after the next day", n)
			}
		})
	}
}

// Once the end of an account's told outage has been delivered, a later recovery
// of an outage that was not told is not news.
func TestDigest_ARecoveryAlreadyToldIsNotToldAgain(t *testing.T) {
	e := newPrimed(t)
	out := twoOut
	out.Severity = notice
	e.send(out)
	e.submit(oneBack)
	e.tickAt(bkkAt(1, 8, 0))
	if n := len(e.digests()); n != 1 {
		t.Fatalf("%d digests", n)
	}
	e.clock.Set(bkkAt(1, 9, 0))
	e.submit(staleCand("data_stale:accounts:back9", "I can read a again.", "accounts_back", "okx/a"))
	e.tickAt(bkkAt(2, 8, 0))
	if n := len(e.digests()); n != 1 {
		t.Fatalf("%d digests", n)
	}
}

// Items that have all ended are closed unless what they are about is down again when the
// digest is due: an outage too soon after the last notice makes no item of its own.
func TestDigest_EndedItemsAreSentWhenDownAgain(t *testing.T) {
	const okx = "okx/OKX Main"
	read, again := bkkAt(1, 7, 55), bkkAt(1, 5, 0)
	old := func(s proactive.DataState) *proactive.DataState { s.Current = false; return &s }
	state := func(s proactive.DataState) *proactive.DataState { return &s }
	accounts := []proactive.Candidate{
		staleCand("data_stale:accounts:out1", "I can't read OKX Main (OKX).", "accounts_out", okx),
		staleCand("data_stale:accounts:back2", "I can read OKX Main (OKX) again.", "accounts_back", okx),
	}
	source := []proactive.Candidate{outage, restored}
	for _, tc := range []struct {
		name  string
		items []proactive.Candidate
		live  *proactive.DataState // nil: no view at all
		want  string               // "": nothing is sent
	}{
		{"the account is down again", accounts, state(acct(okx, proactive.DataUnreadable, again, read)), "• Can't read: OKX Main (OKX) since 05:00"},
		{"the source is down again", source, state(src("portfolio", proactive.DataUnreadable, again, read)), "• Portfolio data: paused 23:00–01:00; unreadable since 05:00"},
		{"readable", accounts, state(acct(okx, proactive.DataOK, bkkAt(1, 1, 0), read)), ""},
		{"the source works", source, state(src("portfolio", proactive.DataOK, again, read)), ""},
		{"market closed", accounts, state(acct(okx, proactive.DataClosed, again, read)), ""},
		{"not current", accounts, old(acct(okx, proactive.DataUnreadable, again, read)), ""},
		{"the source, not current", source, old(src("portfolio", proactive.DataUnreadable, again, read)), ""},
		{"silence nobody announced", source, state(src("portfolio", proactive.DataQuiet, again, again)), ""},
		{"another account", accounts, state(acct("webull/main", proactive.DataUnreadable, again, read)), ""},
		{"no view", accounts, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPrimed(t)
			if tc.live != nil {
				e.ob.SetDataView(func() proactive.DataView { return dataView(*tc.live) })
			}
			for i, at := range []time.Time{bkkAt(0, 23, 0), bkkAt(1, 1, 0)} {
				e.clock.Set(at)
				c := tc.items[i]
				c.At = at
				expectDigest(t, e.submit(c))
			}
			e.tickAt(bkkAt(1, 8, 0))
			dgs := e.digests()
			if tc.want == "" {
				if len(dgs) != 0 || e.count(`SELECT COUNT(*) FROM attention_digest_queue WHERE flushed_ms IS NULL`) != 0 {
					t.Fatalf("sent or left queued: %+v", dgs)
				}
				return
			}
			if len(dgs) != 1 || dgs[0].Body != "Data sources\n"+tc.want {
				t.Fatalf("digests = %+v\nwant one with %q", dgs, tc.want)
			}
			// Once: neither again that day, nor the next day with nothing new queued.
			e.tickAt(bkkAt(1, 9, 0))
			e.tickAt(bkkAt(2, 8, 0))
			if n := len(e.digests()); n != 1 {
				t.Fatalf("%d digests", n)
			}
		})
	}
}

// A second notice of the outage that is on says the same thing: the account is there once.
func TestDigest_ASecondOutageNoticeIsNotSaidTwice(t *testing.T) {
	const okx = "okx/OKX Main"
	e := newPrimed(t)
	e.ob.SetDataView(func() proactive.DataView {
		return dataView(acct(okx, proactive.DataUnreadable, bkkAt(1, 5, 0), bkkAt(1, 7, 55)))
	})
	for i, at := range []time.Time{bkkAt(0, 23, 0), bkkAt(1, 1, 0), bkkAt(1, 5, 1)} {
		e.clock.Set(at)
		c := staleCand(triggers.StaleAccountsKey(i+1), "I can't read OKX Main (OKX).", "accounts_out", okx)
		if i == 1 {
			c = staleCand(triggers.StaleAccountsBackKey(i+1), "I can read OKX Main (OKX) again.", "accounts_back", okx)
		}
		c.At = at
		expectDigest(t, e.submit(c))
	}
	e.tickAt(bkkAt(1, 8, 0))
	dgs := e.digests()
	if len(dgs) != 1 || dgs[0].Body != "Data sources\n• Can't read: OKX Main (OKX) since 05:00" {
		t.Fatalf("digests = %+v", dgs)
	}
}
