package attention

import (
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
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
	thaiAccounts := accounts
	thaiAccounts.Candidate.Title = "ผมอ่านบัญชี OKX Main (OKX) ไม่ได้ครับ"
	for _, tc := range []struct {
		thai bool
		d    Decision
		want string
	}{
		{false, source, "Data sources\n• Portfolio data: paused since 9 Mar 04:59"},
		{true, source, "แหล่งข้อมูล\n• ข้อมูลพอร์ต: ไม่มีข้อมูลเข้าตั้งแต่ 9 มี.ค. 04:59"},
		{false, accounts, "Data sources\n• I can't read OKX Main (OKX), since 9 Mar 04:59"},
		{true, thaiAccounts, "แหล่งข้อมูล\n• ผมอ่านบัญชี OKX Main (OKX) ไม่ได้ครับ ตั้งแต่ 9 มี.ค. 04:59"},
	} {
		if _, body, _ := renderDigestAt([]Decision{tc.d}, tc.thai, now); body != tc.want {
			t.Errorf("body %q\nwant %q", body, tc.want)
		}
	}
	// Today's shows only the hour.
	source.At = bkkAt(0, 4, 59)
	if _, body, _ := renderDigestAt([]Decision{source}, false, now); body != "Data sources\n• Portfolio data: paused since 04:59" {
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

// A source's "is back" names the accounts that returned with it, and those it still
// cannot read: without them the line says more than is true.
func TestDigest_ASourceRecoveryNamesItsAccounts(t *testing.T) {
	for _, tc := range []struct {
		thai              bool
		back, still, body string
	}{
		{
			false, "I can read OKX Main (OKX) again.", "Still can't read: b (OKX).",
			"Data sources\n• Portfolio data: back to normal at 12:00\n• I can read OKX Main (OKX) again.\n" +
				"• Still can't read: b (OKX).",
		},
		{
			true, "ผมกลับมาอ่านบัญชี OKX Main (OKX) ได้แล้วครับ", "ยังอ่านไม่ได้: b (OKX) ครับ",
			"แหล่งข้อมูล\n• ข้อมูลพอร์ต: กลับมาปกติตอน 12:00\n• ผมกลับมาอ่านบัญชี OKX Main (OKX) ได้แล้วครับ\n" +
				"• ยังอ่านไม่ได้: b (OKX) ครับ",
		},
	} {
		c := staleCand("data_stale:portfolio:ok1", "Portfolio data is back.", "accounts_back", "okx/OKX Main")
		c.Evidence["back_line"], c.Evidence["still_line"] = tc.back, tc.still
		_, body, _ := renderDigestAt([]Decision{{Candidate: c, At: bkkAt(0, 12, 0)}}, tc.thai, bkkAt(0, 13, 0))
		if body != tc.body {
			t.Errorf("thai=%v: body %q\nwant %q", tc.thai, body, tc.body)
		}
	}
}
