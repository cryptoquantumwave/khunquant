package attention

import (
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
)

// ownersLabel is how the gateway names an account key.
func ownersLabel(key string) string {
	return map[string]string{
		"okx/OKX Main": "OKX Main (OKX)", "settrade/SET Main": "SET Main (Settrade)", "webull/main": "main (Webull)",
	}[key]
}

func acct(name string, h proactive.DataHealth, since, seen time.Time) proactive.DataState {
	return proactive.DataState{Account: true, Name: name, Health: h, Current: true, Since: since, Seen: seen}
}

func src(name string, h proactive.DataHealth, since, seen time.Time) proactive.DataState {
	return proactive.DataState{Name: name, Health: h, Current: true, Since: since, Seen: seen}
}

func dataView(states ...proactive.DataState) proactive.DataView {
	return proactive.DataView{States: states, Label: ownersLabel}
}

// The digest the owner got at 08:00: an alert of 22:25 the evening before told as if it had
// just happened, OKX under "can't read" ten hours after it came back, and Webull said to be
// back when it had failed again. The candidates are as that build queued them, with no Facts
// and the accounts that stay out only as a sentence.
func TestDigest_IsTrueWhenItIsRead(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		thai                           bool
		rsi, facts, source, still, web string
		want                           string
	}{
		{
			name:   "english",
			rsi:    "RSI(14) 15m of SUI/THB just crossed above your 50 line on Bitkub — it's at 63.6 now.",
			source: "Portfolio data is back.",
			still:  "Still can't read: OKX Main (OKX), SET Main (Settrade), main (Webull).",
			web:    "I can read main (Webull) again.",
			want: "SUI/THB\n" +
				"• 22:25 · RSI(14) 15m of SUI/THB crossed above your 50 line on Bitkub — it was at 63.6.\n" +
				"Data sources\n" +
				"• Portfolio data: back to normal at 20:00\n" +
				"• Can't read: SET Main (Settrade) (as of 07:55), main (Webull) since 01:40\n" +
				"• Can read again: OKX Main (OKX) since 22:00",
		},
		{
			name: "thai", thai: true,
			rsi:    "RSI(14) 15m ของ SUI/THB ขึ้นทะลุระดับ 50 ที่คุณตั้งไว้บน Bitkub แล้วครับ ตอนนี้อยู่ที่ 63.6",
			source: "ข้อมูลพอร์ต กลับมาแล้วครับ",
			still:  "ยังอ่านไม่ได้: OKX Main (OKX), SET Main (Settrade), main (Webull) ครับ",
			web:    "ผมกลับมาอ่านบัญชี main (Webull) ได้แล้วครับ",
			want: "SUI/THB\n" +
				"• 22:25 · RSI(14) 15m ของ SUI/THB ขึ้นทะลุระดับ 50 ที่คุณตั้งไว้บน Bitkub แล้ว ตอนนั้นอยู่ที่ 63.6 ครับ\n" +
				"แหล่งข้อมูล\n" +
				"• ข้อมูลพอร์ต: กลับมาปกติตอน 20:00\n" +
				"• อ่านไม่ได้: SET Main (Settrade) (ณ 07:55), main (Webull) ตั้งแต่ 01:40\n" +
				"• กลับมาอ่านได้แล้ว: OKX Main (OKX) ตั้งแต่ 22:00",
		},
		{
			name:   "with facts",
			rsi:    "RSI(14) 15m of SUI/THB just crossed above your 50 line on Bitkub — it's at 63.6 now.",
			facts:  "SUI/THB · RSI(14) 15m 63.64 · line 50 · Bitkub",
			source: "Portfolio data is back.",
			still:  "Still can't read: OKX Main (OKX), SET Main (Settrade), main (Webull).",
			web:    "I can read main (Webull) again.",
			want: "SUI/THB\n" +
				"• 22:25 · RSI(14) 15m 63.64 · line 50 · Bitkub\n" +
				"Data sources\n" +
				"• Portfolio data: back to normal at 20:00\n" +
				"• Can't read: SET Main (Settrade) (as of 07:55), main (Webull) since 01:40\n" +
				"• Can read again: OKX Main (OKX) since 22:00",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPrimed(t)
			if tc.thai {
				e.prof.set(func(p *intent.Profile) { p.Language = intent.LanguageThai })
			}
			submitAt := func(at time.Time, c proactive.Candidate) {
				e.clock.Set(at)
				c.At = at
				expectDigest(t, e.submit(c))
			}
			back := staleCand(triggers.StaleClearKey("portfolio", 4), tc.source, "")
			back.Evidence = map[string]any{"still_line": tc.still}
			submitAt(bkkAt(0, 20, 0), back)
			submitAt(bkkAt(0, 21, 30), staleCand(triggers.StaleAccountsBackKey(7), tc.web, "accounts_back", "webull/main"))
			rsi := cand("indicator_cross:bitkub:SUI/THB:15m:rsi14:above:50", notice)
			rsi.Subject, rsi.Title, rsi.Facts = "SUI/THB", tc.rsi, tc.facts
			submitAt(bkkAt(0, 22, 25), rsi)
			read := bkkAt(1, 7, 55)
			e.ob.SetDataView(func() proactive.DataView {
				return dataView(
					src("portfolio", proactive.DataOK, time.Time{}, read),
					acct("okx/OKX Main", proactive.DataOK, bkkAt(0, 22, 0), read),
					acct("settrade/SET Main", proactive.DataUnreadable, time.Time{}, read),
					acct("webull/main", proactive.DataUnreadable, bkkAt(1, 1, 40), read),
				)
			})
			e.tickAt(bkkAt(1, 8, 0))
			dgs := e.digests()
			if len(dgs) != 1 || len(dgs[0].Decisions) != 3 {
				t.Fatalf("digests = %+v", dgs)
			}
			if dgs[0].Body != tc.want {
				t.Fatalf("body =\n%s\nwant\n%s", dgs[0].Body, tc.want)
			}
			for _, bad := range []string{"just", " now", "เพิ่ง", "ตอนนี้"} {
				if strings.Contains(dgs[0].Body, bad) {
					t.Errorf("body says %q", bad)
				}
			}
		})
	}
}

func expectDigest(t *testing.T, d Decision) {
	t.Helper()
	if d.Disposition != proactive.DispDigest {
		t.Fatalf("%s is %s/%s, not a digest item", d.Candidate.DedupKey, d.Disposition, d.Reason)
	}
}

// Each account once, in the state it is in when the digest is written.
func TestDigestAccounts_OneStateEach(t *testing.T) {
	const okx = "okx/OKX Main"
	now := bkkAt(1, 8, 0)
	read := bkkAt(1, 7, 50)
	out := func(n int, at time.Time) Decision {
		c := staleCand(triggers.StaleAccountsKey(n), "I can't read OKX Main (OKX).", "accounts_out", okx)
		return Decision{ID: "out" + at.String(), Candidate: c, At: at}
	}
	back := func(n int, at time.Time) Decision {
		c := staleCand(triggers.StaleAccountsBackKey(n), "I can read OKX Main (OKX) again.", "accounts_back", okx)
		return Decision{ID: "back" + at.String(), Candidate: c, At: at}
	}
	source := func(at time.Time, still any, line string) Decision {
		c := staleCand(triggers.StaleClearKey("portfolio", 1), "Portfolio data is back.", "")
		c.Evidence = map[string]any{"accounts_still": still}
		if line != "" {
			c.Evidence["still_line"] = line
		}
		return Decision{ID: "source", Candidate: c, At: at}
	}
	old := func(s proactive.DataState) proactive.DataState { s.Current = false; return s }
	evening, night := bkkAt(0, 19, 0), bkkAt(0, 23, 0)
	var none time.Time
	for _, tc := range []struct {
		name    string
		items   []Decision
		notices []Decision // decided, and not in the digest
		live    []proactive.DataState
		en, th  string
	}{
		{
			"still out", []Decision{out(1, evening)}, nil,
			[]proactive.DataState{acct(okx, proactive.DataUnreadable, bkkAt(1, 7, 0), read)},
			"• Can't read: OKX Main (OKX) since 19:00", "• อ่านไม่ได้: OKX Main (OKX) ตั้งแต่ 19:00",
		},
		{
			"out, back and out again with no notice", []Decision{out(1, evening), back(2, night)}, nil,
			[]proactive.DataState{acct(okx, proactive.DataUnreadable, bkkAt(1, 6, 10), read)},
			"• Can't read: OKX Main (OKX) since 06:10", "• อ่านไม่ได้: OKX Main (OKX) ตั้งแต่ 06:10",
		},
		{
			"back with no notice", []Decision{out(1, evening)}, nil,
			[]proactive.DataState{acct(okx, proactive.DataOK, night, read)},
			"• Can read again: OKX Main (OKX) since 23:00", "• กลับมาอ่านได้แล้ว: OKX Main (OKX) ตั้งแต่ 23:00",
		},
		{
			"back, and nobody saw when", []Decision{out(1, evening)}, nil,
			[]proactive.DataState{acct(okx, proactive.DataOK, none, read)},
			"• Can read again: OKX Main (OKX) (as of 07:50)", "• กลับมาอ่านได้แล้ว: OKX Main (OKX) (ณ 07:50)",
		},
		{
			"back from an outage of the whole portfolio, which no snapshot shows",
			[]Decision{out(1, bkkAt(1, 2, 0)), back(2, bkkAt(1, 6, 0))}, nil,
			[]proactive.DataState{acct(okx, proactive.DataOK, night, read)},
			"• Can read again: OKX Main (OKX) since 06:00", "• กลับมาอ่านได้แล้ว: OKX Main (OKX) ตั้งแต่ 06:00",
		},
		{
			"nothing known now", []Decision{out(1, evening), back(2, night)}, nil, nil,
			"• Last known: OKX Main (OKX) readable at 23:00", "• ทราบล่าสุด: OKX Main (OKX) อ่านได้เมื่อ 23:00",
		},
		{
			"nothing known now, and its second outage was sent as a message",
			[]Decision{back(2, night)}, []Decision{out(1, evening), back(2, night), out(3, bkkAt(1, 7, 10))}, nil,
			"• Last known: OKX Main (OKX) unreadable at 07:10", "• ทราบล่าสุด: OKX Main (OKX) อ่านไม่ได้เมื่อ 07:10",
		},
		{
			"the last read is from before the gateway stopped", []Decision{out(1, evening)}, nil,
			[]proactive.DataState{old(acct(okx, proactive.DataUnreadable, evening, bkkAt(0, 21, 0)))},
			"• Last known: OKX Main (OKX) unreadable at 21:00", "• ทราบล่าสุด: OKX Main (OKX) อ่านไม่ได้เมื่อ 21:00",
		},
		{
			"its market is shut", []Decision{out(1, bkkAt(0, 15, 0))}, nil,
			[]proactive.DataState{acct(okx, proactive.DataClosed, none, read)},
			"• Last known: OKX Main (OKX) unreadable at 10 Mar 15:00 (market closed)",
			"• ทราบล่าสุด: OKX Main (OKX) อ่านไม่ได้เมื่อ 10 มี.ค. 15:00 (ตลาดปิด)",
		},
		{
			"named by the source's recovery", []Decision{source(evening, []any{okx}, "")}, nil,
			[]proactive.DataState{acct(okx, proactive.DataOK, night, read)},
			"• Portfolio data: back to normal at 19:00\n• Can read again: OKX Main (OKX) since 23:00",
			"• ข้อมูลพอร์ต: กลับมาปกติตอน 19:00\n• กลับมาอ่านได้แล้ว: OKX Main (OKX) ตั้งแต่ 23:00",
		},
		{
			"failed after the source came back", []Decision{source(evening, nil, "")}, nil,
			[]proactive.DataState{acct(okx, proactive.DataUnreadable, night, read)},
			"• Portfolio data: back to normal at 19:00\n• Can't read: OKX Main (OKX) since 23:00",
			"• ข้อมูลพอร์ต: กลับมาปกติตอน 19:00\n• อ่านไม่ได้: OKX Main (OKX) ตั้งแต่ 23:00",
		},
		{
			"an older notice with a sentence only, and nothing known now",
			[]Decision{source(evening, nil, "Still can't read: OKX Main (OKX).")}, nil, nil,
			"• Portfolio data: back to normal at 19:00\n• Still can't read: OKX Main (OKX). (19:00)",
			"• ข้อมูลพอร์ต: กลับมาปกติตอน 19:00\n• Still can't read: OKX Main (OKX). (19:00)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for thai, want := range map[bool]string{false: "Data sources\n" + tc.en, true: "แหล่งข้อมูล\n" + tc.th} {
				dg := &Digest{Items: tc.items, Notices: tc.notices, Thai: thai, Now: now}
				if _, body, _ := dg.render(dataView(tc.live...)); body != want {
					t.Errorf("thai=%v body =\n%s\nwant\n%s", thai, body, want)
				}
			}
		})
	}
}

// A source's line ends in the state it is in when the digest is written.
func TestDigestSources_EndInTheStateTheyAreIn(t *testing.T) {
	now, read := bkkAt(1, 8, 0), bkkAt(1, 7, 58)
	down := func(n int, at time.Time) Decision { return quiet("market", n, at, "quiet") }
	up := func(n int, at time.Time) Decision { return back("b"+at.String(), "market", n, at) }
	a, b, c := bkkAt(0, 19, 0), bkkAt(0, 21, 0), bkkAt(1, 6, 0)
	var none time.Time
	for _, tc := range []struct {
		name    string
		items   []Decision
		notices []Decision
		live    []proactive.DataState
		en, th  string
	}{
		{"still quiet", []Decision{down(1, a)}, nil, []proactive.DataState{src("market", proactive.DataQuiet, a, a)},
			"paused since 19:00", "ไม่มีข้อมูลเข้าตั้งแต่ 19:00"},
		{"not known now", []Decision{down(1, a)}, nil, nil,
			"paused when last known, at 19:00", "ไม่มีข้อมูลเข้า ทราบล่าสุดเมื่อ 19:00"},
		{"over with no notice", []Decision{down(1, a)}, nil, []proactive.DataState{src("market", proactive.DataOK, none, read)},
			"paused at 19:00, back to normal by 07:58", "ไม่มีข้อมูลเข้าตอน 19:00 กลับมาปกติแล้วเมื่อดูตอน 07:58"},
		{"a read from before the outage does not end it", []Decision{down(1, a)}, nil,
			[]proactive.DataState{src("market", proactive.DataOK, none, a.Add(-time.Minute))},
			"paused when last known, at 19:00", "ไม่มีข้อมูลเข้า ทราบล่าสุดเมื่อ 19:00"},
		{"over", []Decision{down(1, a), up(1, b)}, nil, []proactive.DataState{src("market", proactive.DataOK, none, read)},
			"paused 19:00–21:00, back to normal", "ไม่มีข้อมูลเข้า 19:00–21:00 แล้วกลับมาปกติ"},
		{"down, up and down again", []Decision{down(1, a), up(1, b), down(2, c)}, nil,
			[]proactive.DataState{src("market", proactive.DataQuiet, c, c)},
			"paused 19:00–21:00; paused since 06:00", "ไม่มีข้อมูลเข้า 19:00–21:00; ไม่มีข้อมูลเข้าตั้งแต่ 06:00"},
		{"its second outage was sent as a message", []Decision{up(1, b)}, []Decision{down(1, a), up(1, b), down(2, c)},
			[]proactive.DataState{src("market", proactive.DataQuiet, c, c)},
			"paused since 06:00", "ไม่มีข้อมูลเข้าตั้งแต่ 06:00"},
		{"failing again with no notice", []Decision{up(1, b)}, nil,
			[]proactive.DataState{src("market", proactive.DataUnreadable, c, read)},
			"unreadable since 06:00", "อ่านไม่ได้ตั้งแต่ 06:00"},
		{"failing again, and nobody saw when", []Decision{up(1, b)}, nil,
			[]proactive.DataState{src("market", proactive.DataUnreadable, none, read)},
			"unreadable as of 07:58", "อ่านไม่ได้ (ณ 07:58)"},
		{"silence alone does not undo a recovery", []Decision{up(1, b)}, nil,
			[]proactive.DataState{src("market", proactive.DataQuiet, b, b)},
			"back to normal at 21:00", "กลับมาปกติตอน 21:00"},
		{"an outage over two days", []Decision{down(1, bkkAt(-1, 14, 0)), up(1, bkkAt(0, 9, 0))}, nil, nil,
			"paused 9 Mar 14:00–10 Mar 09:00, back to normal", "ไม่มีข้อมูลเข้า 9 มี.ค. 14:00–10 มี.ค. 09:00 แล้วกลับมาปกติ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for thai, want := range map[bool]string{false: "Data sources\n• Market data: " + tc.en, true: "แหล่งข้อมูล\n• ข้อมูลตลาด: " + tc.th} {
				dg := &Digest{Items: tc.items, Notices: tc.notices, Thai: thai, Now: now}
				if _, body, _ := dg.render(dataView(tc.live...)); body != want {
					t.Errorf("thai=%v body =\n%s\nwant\n%s", thai, body, want)
				}
			}
		})
	}
}

func TestStamp(t *testing.T) {
	morning, evening := bkkAt(1, 8, 0), bkkAt(1, 20, 0)
	for _, tc := range []struct {
		at, now  time.Time
		en, thai string
	}{
		{bkkAt(1, 7, 5), morning, "07:05", "07:05"},
		{bkkAt(0, 22, 25), morning, "22:25", "22:25"},
		{bkkAt(0, 18, 0), morning, "18:00", "18:00"},
		{bkkAt(0, 17, 59), morning, "10 Mar 17:59", "10 มี.ค. 17:59"},
		{bkkAt(-1, 22, 25), morning, "9 Mar 22:25", "9 มี.ค. 22:25"},
		{bkkAt(0, 22, 25), evening, "10 Mar 22:25", "10 มี.ค. 22:25"},
		{bkkAt(0, 9, 0), time.Time{}, "09:00", "09:00"},
	} {
		if got := stamp(tc.at, tc.now, false); got != tc.en {
			t.Errorf("%v at %v: %q, want %q", tc.at, tc.now, got, tc.en)
		}
		if got := stamp(tc.at, tc.now, true); got != tc.thai {
			t.Errorf("%v at %v: %q, want %q", tc.at, tc.now, got, tc.thai)
		}
	}
}

// What a line says of an event, by what the item has.
func TestDigestLine_WordsThatStayTrue(t *testing.T) {
	const cross = "price_cross:binance:BTC/USDT:above:98500"
	for _, tc := range []struct {
		name, key, subject, title, facts string
		evidence                         map[string]any
		want                             string
	}{
		{"facts", cross, "BTC/USDT", "BTC/USDT just crossed above your 98,500 line on Binance — it's at 98,600 now.",
			"BTC/USDT · 98,600 · line 98,500 · Binance", nil, "22:25 · 98,600 · line 98,500 · Binance"},
		{"already", cross, "BTC/USDT", "BTC/USDT is already above your 98,500 line on Binance — it's at 98,600 now.", "", nil,
			"22:25 · BTC/USDT was already above your 98,500 line on Binance — it was at 98,600."},
		{"standing order", cross, "BTC/USDT", "Standing order: BTC/USDT just fell below your 98,500 line on Binance — it's at 98,400 now.", "", nil,
			"22:25 · Standing order: BTC/USDT fell below your 98,500 line on Binance — it was at 98,400."},
		{"already, in Thai", cross, "BTC/USDT", "BTC/USDT อยู่เหนือระดับ 98,500 ที่คุณตั้งไว้บน Binance อยู่แล้วครับ ตอนนี้อยู่ที่ 98,600", "", nil,
			"22:25 · BTC/USDT อยู่เหนือระดับ 98,500 ที่คุณตั้งไว้บน Binance อยู่แล้ว ตอนนั้นอยู่ที่ 98,600 ครับ"},
		// It says when it crossed; the item's own time is when that was noticed.
		{"seen late", "indicator_cross:x", "BTC/USDT", "t", "BTC/USDT · RSI(14) 1h 71 · line 70 · crossed 10 Mar 16:00 ICT · Binance",
			map[string]any{"crossed_at": "2026-03-10T16:00:00+07:00"}, "RSI(14) 1h 71 · line 70 · crossed 10 Mar 16:00 ICT · Binance"},
		{"a reminder", "time_at:i:1", "", "Here's your reminder, set for 10 Mar 22:25 ICT.", "Reminder · set for 10 Mar 22:25 ICT", nil,
			"Reminder · set for 10 Mar 22:25 ICT"},
		{"a day of its own", "drawdown:rebase:2026-03-10", "portfolio", "t", "Portfolio · change alerts are unreliable today", nil,
			"22:25 · Portfolio · change alerts were unreliable that day"},
		{"a day of its own, in Thai", "drawdown:rebase:2026-03-10", "portfolio", "t", "พอร์ต · การแจ้งเตือนการเปลี่ยนแปลงยังไม่แน่นอนวันนี้", nil,
			"22:25 · พอร์ต · การแจ้งเตือนการเปลี่ยนแปลงยังไม่แน่นอนวันนั้น"},
		// Not a sentence the code wrote: it is shown as it is, under its time.
		{"a model's text", "heartbeat:btc", "", "BTC just crossed above 98,500 — it's at 98,600 now.", "", nil,
			"22:25 · BTC just crossed above 98,500 — it's at 98,600 now."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := item("1", tc.key, tc.title, tc.subject, notice, 0.5, bkkAt(0, 22, 25), ReasonBudget)
			d.Candidate.Facts, d.Candidate.Evidence = tc.facts, tc.evidence
			_, body, _ := (&Digest{Items: []Decision{d}, Now: bkkAt(1, 8, 0)}).render(proactive.DataView{})
			if _, line, _ := strings.Cut(body, "\n"); line != "• "+tc.want {
				t.Errorf("line  %q\nwant  %q", line, "• "+tc.want)
			}
		})
	}
}

// Two alerts of one pair stay under one heading, and the same words said twice are one line.
func TestDigest_OnePairIsOneSubject(t *testing.T) {
	mk := func(id, facts string, at time.Time) Decision {
		d := item(id, "indicator_cross:"+id, "t", "SUI/THB", notice, 0.5, at, ReasonBudget)
		d.Candidate.Facts = facts
		return d
	}
	items := []Decision{
		mk("1", "SUI/THB · RSI(14) 15m 63.64 · line 50 · Bitkub", bkkAt(0, 22, 25)),
		mk("2", "SUI/THB · 121.5 · line 120 · Bitkub", bkkAt(1, 7, 5)),
		mk("3", "SUI/THB · RSI(14) 15m 63.64 · line 50 · Bitkub", bkkAt(1, 7, 30)),
	}
	_, body, _ := (&Digest{Items: items, Now: bkkAt(1, 8, 0)}).render(proactive.DataView{})
	want := "SUI/THB\n• 22:25–07:30 · RSI(14) 15m 63.64 · line 50 · Bitkub (×2)\n• 07:05 · 121.5 · line 120 · Bitkub"
	if body != want {
		t.Fatalf("body =\n%s\nwant\n%s", body, want)
	}
}
