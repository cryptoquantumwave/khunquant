package gateway

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
)

// notices returns the data_stale candidates since the last call.
func (r *partialRun) notices() []proactive.Candidate {
	var out []proactive.Candidate
	for _, c := range r.cands {
		if strings.HasPrefix(c.DedupKey, "data_stale:") {
			out = append(out, c)
		}
	}
	r.cands = nil
	return out
}

type golden struct{ title, detail string }

func wantNotices(t *testing.T, got []proactive.Candidate, want ...golden) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d notices, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Title != w.title || got[i].Detail != w.detail {
			t.Errorf("notice %d:\n title  %q\n detail %q\nwant\n title  %q\n detail %q", i,
				got[i].Title, got[i].Detail, w.title, w.detail)
		}
		spec := got[i]
		if len(spec.Title) > triggers.MaxTitleBytes || len([]rune(spec.Detail)) > proactive.MaxDetailRunes ||
			strings.Count(spec.Detail, "\n")+1 > proactive.MaxDetailLines {
			t.Errorf("notice %d is over the registry's bounds", i)
		}
	}
}

const okxKeyError = "get wallet balances: okx: all wallet balance fetches failed: " +
	`[ccxtError]::[AuthenticationError]::[okx {"msg":"API key doesn't exist","code":"50119"}]`

func TestNotices_OneDeadAccountIsSaidOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		thai            bool
		notice, recover golden
	}{
		"english": {false, golden{
			"I can't read OKX Main (OKX).",
			"• OKX Main (OKX): the API key was refused. Fix: check its expiry and allowed IPs, or save a new key in the console.\n" +
				"I'm still watching your other accounts. Portfolio figures leave this one out.",
		}, golden{"I can read OKX Main (OKX) again.", "Portfolio figures include it again."}},
		"thai": {true, golden{
			"ผมอ่านบัญชี OKX Main (OKX) ไม่ได้ครับ",
			"• OKX Main (OKX): API key ใช้ไม่ได้ วิธีแก้: ตรวจวันหมดอายุและ IP ที่อนุญาต หรือใส่ key ใหม่ในคอนโซล\n" +
				"บัญชีอื่นผมยังดูให้อยู่ครับ ยอดพอร์ตจะไม่รวมบัญชีนี้",
		}, golden{"ผมกลับมาอ่านบัญชี OKX Main (OKX) ได้แล้วครับ", "ยอดพอร์ตรวมบัญชีนี้แล้วครับ"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPartialRun(t, nil, nil)
			r.thai = tc.thai
			r.cycle(2)
			r.fail["okx/OKX Main"], r.errText["okx/OKX Main"] = true, okxKeyError
			r.cycle(2)
			wantNotices(t, r.notices())
			r.cycle(10)
			got := r.notices()
			wantNotices(t, got, tc.notice)
			if got[0].Severity != proactive.SeverityWarning {
				t.Errorf("severity %v", got[0].Severity)
			}
			r.fail["okx/OKX Main"] = false
			r.cycle(5)
			got = r.notices()
			wantNotices(t, got, tc.recover)
			if got[0].Severity != proactive.SeverityInfo {
				t.Errorf("severity %v", got[0].Severity)
			}
		})
	}
}

// Nothing of an exchange's own text reaches a notice.
func TestNotices_NoExchangeTextInANotice(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["okx/OKX Main"] = true
	r.errText["okx/OKX Main"] = "get wallet balances: Get \"https://www.okx.com/api/v5/x?apiKey=FAKEKEY123&signature=DEADBEEF\": " +
		"context deadline exceeded\nsecond line FAKEKEY123"
	r.cycle(5)
	got := r.notices()
	if len(got) != 1 {
		t.Fatalf("%d notices", len(got))
	}
	raw, _ := json.Marshal(got)
	for _, bad := range []string{"FAKEKEY", "DEADBEEF", "http", "second line", "deadline"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("%q in %s", bad, raw)
		}
	}
	if !strings.Contains(got[0].Detail, "the exchange isn't answering") {
		t.Errorf("a timeout is not %q", got[0].Detail)
	}
}

func threeDead(r *partialRun) {
	r.fourth = true
	r.fail["okx/OKX Main"], r.errText["okx/OKX Main"] = true, okxKeyError
	r.fail["settrade/SET Main"] = true
	r.errText["settrade/SET Main"] = "get wallet balances: settrade: login: settrade: POST /x: OA-LOGIN-003 — user not allowed"
	r.fail["okx/b"] = true
	r.errText["okx/b"] = "get wallet balances: exchange session needs re-authentication"
}

func TestNotices_ThreeDeadAccountsAreOneMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		thai bool
		want golden
	}{
		"english": {false, golden{
			"I can't read 3 accounts: OKX Main (OKX), b (OKX), SET Main (Settrade).",
			"• OKX Main (OKX): the API key was refused. Fix: check its expiry and allowed IPs, or save a new key in the console.\n" +
				"• b (OKX): the login has expired. Fix: sign in to this account again.\n" +
				"• SET Main (Settrade): access is refused for this user. Fix: ask the exchange or broker to allow API access.\n" +
				"I'm still watching your other accounts. Portfolio figures leave these out.",
		}},
		"thai": {true, golden{
			"ผมอ่าน 3 บัญชีไม่ได้ครับ: OKX Main (OKX), b (OKX), SET Main (Settrade)",
			"• OKX Main (OKX): API key ใช้ไม่ได้ วิธีแก้: ตรวจวันหมดอายุและ IP ที่อนุญาต หรือใส่ key ใหม่ในคอนโซล\n" +
				"• b (OKX): การเข้าสู่ระบบหมดอายุ วิธีแก้: เข้าสู่ระบบบัญชีนี้ใหม่\n" +
				"• SET Main (Settrade): ผู้ใช้นี้ไม่ได้รับอนุญาต วิธีแก้: ติดต่อกระดานเทรดหรือโบรกเกอร์ให้เปิดสิทธิ์ใช้ API\n" +
				"บัญชีอื่นผมยังดูให้อยู่ครับ ยอดพอร์ตจะไม่รวมบัญชีเหล่านี้",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPartialRun(t, nil, nil)
			r.thai = tc.thai
			threeDead(r)
			r.cycle(12)
			wantNotices(t, r.notices(), tc.want)
		})
	}
}

func TestNotices_ARestartDoesNotRepeat(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["okx/OKX Main"] = true
	r.cycle(5)
	if len(r.notices()) != 1 {
		t.Fatal("no notice")
	}
	r2 := newPartialRun(t, nil, r.clock)
	r2.states = r.states
	r2.fail["okx/OKX Main"] = true
	r2.cycle(5)
	wantNotices(t, r2.notices())
}

func TestNotices_AFlappingAccountIsNotRepeated(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	flap := func(down bool) []string {
		r.fail["okx/OKX Main"] = down
		r.cycle(4)
		var titles []string
		for _, c := range r.notices() {
			titles = append(titles, c.Title)
		}
		return titles
	}
	if got := flap(true); len(got) != 1 {
		t.Fatalf("first outage: %v", got)
	}
	if got := flap(false); len(got) != 1 {
		t.Fatalf("first recovery: %v", got)
	}
	if got := flap(true); len(got) != 0 {
		t.Fatalf("second outage within a day: %v", got)
	}
	// Its recovery is not said either: the outage was not.
	if got := flap(false); len(got) != 0 {
		t.Fatalf("second recovery: %v", got)
	}
	r.fail["okx/OKX Main"] = true
	r.cycle(100) // past 24 h since the first announcement
	if got := r.notices(); len(got) != 1 {
		t.Fatalf("an outage still on after a day: %+v", got)
	}
}

// An account the owner removes is not "back".
func TestNotices_ARemovedAccountIsNotBack(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["okx/OKX Main"] = true
	r.cycle(5)
	r.notices()
	r.fail["okx/OKX Main"] = false
	r.removed = "okx/OKX Main"
	r.cycle(5)
	wantNotices(t, r.notices())
}

func TestNotices_AllDeadThenOneReturns(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["bitkub/1"], r.fail["okx/OKX Main"], r.fail["okx/b"] = true, true, true
	r.errText["okx/OKX Main"] = okxKeyError
	r.errText["bitkub/1"] = `get wallet balances: spot: HTTP 401: {"error":3}`
	r.cycle(5)
	wantNotices(t, r.notices(), golden{
		"Portfolio data can't be read: it keeps reporting an error.",
		"• 1 (Bitkub): the API key was refused. Fix: check its expiry and allowed IPs, or save a new key in the console.\n" +
			"• OKX Main (OKX): the API key was refused. Fix: check its expiry and allowed IPs, or save a new key in the console.\n" +
			"• b (OKX): the reason isn't clear. Fix: look in the gateway log.\n" +
			"It hasn't been read successfully since I started.\n" +
			"Alerts that rely on it aren't being checked until it's back.",
	})
	r.fail["bitkub/1"] = false
	r.cycle(12)
	wantNotices(t, r.notices(), golden{"Portfolio data is back.", "Still can't read: OKX Main (OKX), b (OKX)."})
}

// An announced account that returns together with the source is named in the
// source's own "is back", so that the digest can tell its outage is over.
func TestNotices_SourceRecoveryCarriesTheAccountsThatReturned(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.thai = true
	r.fail["okx/OKX Main"] = true
	r.cycle(5)
	r.fail["bitkub/1"], r.fail["okx/b"] = true, true
	r.cycle(5)
	r.cands = nil
	r.fail["okx/OKX Main"] = false
	r.cycle(12)
	got := r.notices()
	wantNotices(t, got, golden{"ข้อมูลพอร์ต กลับมาแล้วครับ", "ยังอ่านไม่ได้: 1 (Bitkub), b (OKX) ครับ"})
	if back, _ := got[0].Evidence["accounts_back"].([]string); !slices.Equal(back, []string{"okx/OKX Main"}) {
		t.Fatalf("accounts_back = %v", got[0].Evidence["accounts_back"])
	}
	// The sentences the digest prints.
	for key, want := range map[string]string{
		"back_line":  "ผมกลับมาอ่านบัญชี OKX Main (OKX) ได้แล้วครับ",
		"still_line": "ยังอ่านไม่ได้: 1 (Bitkub), b (OKX) ครับ",
	} {
		if got[0].Evidence[key] != want {
			t.Errorf("%s = %v", key, got[0].Evidence[key])
		}
	}
}

func TestNotices_AllDeadInThai(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.thai = true
	r.fail["bitkub/1"], r.fail["okx/OKX Main"], r.fail["okx/b"] = true, true, true
	r.errText["okx/OKX Main"] = okxKeyError
	r.errText["bitkub/1"] = "get wallet balances: HTTP 429: slow down"
	r.errText["okx/b"] = "get wallet balances: exchange session needs re-authentication"
	r.cycle(5)
	wantNotices(t, r.notices(), golden{
		"ข้อมูลพอร์ต อ่านไม่ได้ครับ รายงานข้อผิดพลาดต่อเนื่อง",
		"• 1 (Bitkub): เรียกใช้ถี่เกินไป วิธีแก้: ปิดโปรแกรมอื่นที่ใช้ API key เดียวกัน\n" +
			"• OKX Main (OKX): API key ใช้ไม่ได้ วิธีแก้: ตรวจวันหมดอายุและ IP ที่อนุญาต หรือใส่ key ใหม่ในคอนโซล\n" +
			"• b (OKX): การเข้าสู่ระบบหมดอายุ วิธีแก้: เข้าสู่ระบบบัญชีนี้ใหม่\n" +
			"ยังไม่เคยอ่านได้สำเร็จตั้งแต่เริ่มระบบครับ\n" +
			"การแจ้งเตือนที่ใช้ข้อมูลนี้จะยังไม่ถูกตรวจจนกว่าจะกลับมาครับ",
	})
}

// A collection that read some account does not make the source unreadable, however
// the failures fall; if snapshots really stop, the silence rule says so.
func TestNotices_CountingAccountsIsNotAnOutage(t *testing.T) {
	step := func(r *partialRun, a, b bool) {
		r.fail["okx/OKX Main"], r.fail["okx/b"] = a, b
		r.clock.Advance(5 * time.Minute)
		_ = r.src.Reconcile(t.Context(), r)
	}
	t.Run("one starts after the other", func(t *testing.T) {
		r := newPartialRun(t, nil, nil)
		r.cycle(1)
		step(r, true, false)
		for range 3 {
			step(r, true, true)
		}
		for _, c := range r.notices() {
			if c.Subject == "source:portfolio" && strings.Contains(c.Title, "can't be read:") {
				t.Fatalf("false outage: %s", c.Title)
			}
		}
	})
	t.Run("in turns", func(t *testing.T) {
		r := newPartialRun(t, nil, nil)
		r.cycle(1)
		for i := range 4 {
			step(r, i%2 == 0, i%2 == 1)
		}
		wantNotices(t, r.notices())
		for i := range 10 {
			step(r, i%2 == 0, i%2 == 1)
		}
		got := r.notices()
		if len(got) != 1 || got[0].DedupKey != triggers.StaleKey("portfolio", 1) ||
			!strings.Contains(got[0].Title, "has gone quiet") {
			t.Fatalf("%+v", got)
		}
	})
}

// A rebase that comes from accounts dropping out says so, and the figures say what
// they leave out.
func TestNotices_AccountFlappingIsNamedAsTheCauseOfRebasing(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.cycle(1)
	for i := range 6 {
		r.fail["okx/b"] = i%2 == 0
		r.cycle(3)
	}
	for _, c := range r.cands {
		if strings.HasPrefix(c.DedupKey, "drawdown:rebase:") {
			if !strings.Contains(c.Title, "which accounts I can read keeps changing") {
				t.Fatalf("title %q", c.Title)
			}
			return
		}
	}
	t.Fatalf("no rebase notice in %v", r.keys)
}

func TestNotices_AMoveSaysWhatItLeavesOut(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["okx/OKX Main"] = true
	r.cycle(8)
	r.cands = nil
	r.btc, r.eth = 60000*0.92, 3000*0.92
	r.cycle(1)
	var seen int
	for _, c := range r.cands {
		if strings.HasPrefix(c.DedupKey, "drawdown:") || strings.HasPrefix(c.DedupKey, "move_vs_vol:") {
			seen++
			if !strings.HasSuffix(c.Detail, "That leaves out 1 account that can't be read.") {
				t.Errorf("%s detail %q", c.DedupKey, c.Detail)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no candidate")
	}
}

// A source that still reports a failure is not "back", whatever the count of its
// reports has come to since a restart.
func TestNotices_AFailingSourceIsNotBack(t *testing.T) {
	allDead := func(r *partialRun) {
		r.fail["bitkub/1"], r.fail["okx/OKX Main"], r.fail["okx/b"] = true, true, true
	}
	r := newPartialRun(t, nil, nil)
	allDead(r)
	r.cycle(5)
	if len(r.notices()) != 1 {
		t.Fatal("no notice")
	}
	r2 := newPartialRun(t, nil, r.clock)
	r2.states = r.states
	allDead(r2)
	r2.cycle(1)
	wantNotices(t, r2.notices())
	// Nor when the first collection after a restart reads some account.
	r3 := newPartialRun(t, nil, r.clock)
	r3.states = r.states
	r3.fail["okx/b"] = true
	r3.cycle(1)
	wantNotices(t, r3.notices())
}

const (
	setMain      = "settrade/SET Main"
	marketClosed = "cash wallet: settrade: login: settrade: SET market is closed — " +
		"Settrade auth service is only available during trading hours"
	oaLogin003 = "cash wallet: settrade: login: settrade: POST /login: OA-LOGIN-003 — user not allowed"
)

// setDay is a SET trading day from 08:00 in Bangkok to the next morning, in
// quarters of an hour: whether the market is open in each stretch.
var setDay = []struct {
	open     bool
	quarters int
}{
	{false, 8}, {true, 10}, {false, 6}, {true, 10}, {false, 62}, {true, 10},
}

// runSetDay collects through setDay with the Settrade account failing while the
// market is closed, and returns every candidate but the allocation ones.
func runSetDay(r *partialRun) []string {
	r.errText[setMain] = marketClosed
	for _, part := range setDay {
		r.fail[setMain] = !part.open
		r.cycle(part.quarters)
	}
	return slices.DeleteFunc(r.take(), func(k string) bool { return strings.HasPrefix(k, "allocation_drift:") })
}

func TestNotices_AClosedMarketIsNotNews(t *testing.T) {
	for name, only := range map[string]string{"among other accounts": "", "the only account": setMain} {
		t.Run(name, func(t *testing.T) {
			r := newPartialRun(t, nil, nil)
			r.fourth, r.only = true, only
			if got := runSetDay(r); len(got) != 0 {
				t.Fatalf("over a SET day: %v", got)
			}
			// Closed again, and then refused during trading hours.
			r.fail[setMain] = true
			r.cycle(6)
			r.errText[setMain] = oaLogin003
			r.cycle(6)
			got := r.notices()
			if len(got) != 1 || !strings.Contains(got[0].Detail, "• SET Main (Settrade): access is refused") {
				t.Fatalf("after OA-LOGIN-003: %+v", got)
			}
		})
	}
}

// Nothing collects for hours while the only account's market is closed: that is
// not silence either.
func TestNotices_AClosedMarketIsNotSilence(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fourth, r.only = true, setMain
	r.cycle(2)
	r.fail[setMain], r.errText[setMain] = true, marketClosed
	r.cycle(1)
	for range 20 {
		r.clock.Advance(15 * time.Minute)
		r.deliver(events.Event{Kind: events.KindPerceptionClockSession, Time: r.clock.Now()})
	}
	wantNotices(t, r.notices())
}

// Accounts that keep leaving only because their market closes do not make the
// portfolio changes unjudgeable.
func TestNotices_AClosingMarketIsNotARebaseNotice(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fourth, r.errText[setMain] = true, marketClosed
	r.cycle(1)
	for i := range 10 {
		r.fail[setMain] = i%2 == 0
		r.cycle(3)
	}
	for _, k := range r.take() {
		if strings.HasPrefix(k, "drawdown:rebase:") || strings.HasPrefix(k, "data_stale:") {
			t.Fatalf("%s", k)
		}
	}
}

func TestNotices_NothingReadableWithAClosedMarketAmongIt(t *testing.T) {
	for _, tc := range []struct {
		thai bool
		line string
	}{
		{false, "• SET Main (Settrade): the market is closed. It will be read again when it opens."},
		{true, "• SET Main (Settrade): ตลาดปิดอยู่ จะอ่านได้อีกครั้งเมื่อตลาดเปิด"},
	} {
		r := newPartialRun(t, nil, nil)
		r.thai, r.fourth = tc.thai, true
		r.fail["bitkub/1"], r.fail["okx/OKX Main"], r.fail["okx/b"], r.fail[setMain] = true, true, true, true
		r.errText[setMain] = marketClosed
		r.cycle(5)
		got := r.notices()
		if len(got) != 1 || !strings.Contains(got[0].Detail, "\n"+tc.line+"\n") {
			t.Fatalf("thai=%v: %+v", tc.thai, got)
		}
	}
}

func TestNotices_SeveralAccountsReturnInOneMessage(t *testing.T) {
	for _, tc := range []struct {
		thai bool
		want golden
	}{
		{false, golden{
			"I can read 2 accounts again: OKX Main (OKX), b (OKX).", "Portfolio figures include them again.",
		}},
		{true, golden{
			"ผมกลับมาอ่าน 2 บัญชีได้แล้วครับ: OKX Main (OKX), b (OKX)", "ยอดพอร์ตรวมบัญชีเหล่านี้แล้วครับ",
		}},
	} {
		r := newPartialRun(t, nil, nil)
		r.thai = tc.thai
		r.fail["okx/OKX Main"], r.fail["okx/b"] = true, true
		r.cycle(5)
		r.notices()
		r.fail["okx/OKX Main"], r.fail["okx/b"] = false, false
		r.cycle(2)
		wantNotices(t, r.notices(), tc.want)
	}
}
