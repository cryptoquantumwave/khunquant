package triggers

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/calendar"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// The host sleeping is the gateway's own gap, not a source's silence (the owner's laptop
// slept for 26 hours; on wake data_stale was evaluated before the poller had run and said
// "portfolio: nothing received for 1562 min", then "back" 9 seconds later).

const wakeStep = 5 * time.Minute

// sleepRig is a portfolio source that speaks every 15 minutes (a snapshot) while the
// gateway runs: spoke(at) is the source speaking at at.
func sleepRig(t *testing.T, mod func(*PortfolioConfig)) *rig {
	t.Helper()
	r := staleRig(t, mod)
	r.v.src = map[string]perception.SourceHealth{}
	r.v.srcState = map[string]worldmodel.SourceView{}
	return r
}

func (r *rig) spoke(at time.Time) {
	r.v.src["portfolio"] = perception.SourceHealth{LastEventAt: at}
	r.v.srcState["portfolio"] = worldmodel.SourceView{Name: "portfolio", LastEventAt: at, LastOKAt: at}
}

// runAwake runs the gateway from from to to: it evaluates every wakeStep and the source
// speaks every 15 minutes. Any candidate is returned.
func (r *rig) runAwake(from, to time.Time) (got []proactive.Candidate) {
	r.t.Helper()
	for at := from; !at.After(to); at = at.Add(wakeStep) {
		if at.Sub(from)%(15*time.Minute) == 0 {
			r.spoke(at)
		}
		got = append(got, r.eval(events.KindPerceptionClockSession, at)...)
	}
	return got
}

// A 26-hour jump in the evaluator's own time produces no notice, and a source that stays
// silent afterwards is judged normally once it has had its grace.
func TestDataStale_HostSleep26HoursIsNotSilence(t *testing.T) {
	r := sleepRig(t, nil)
	if cs := r.runAwake(noon, noon.Add(time.Hour)); len(cs) != 0 {
		t.Fatalf("a notice while running fine: %v", keys(cs))
	}
	wake := noon.Add(time.Hour + 26*time.Hour)
	// the poller has not run yet: the model's last event is 26 hours old
	if cs := r.eval(events.KindPerceptionClockSession, wake); len(cs) != 0 {
		t.Fatalf("the sleep was counted as the source's silence: %v", keys(cs))
	}
	// still silent: nothing until it has had its expected period plus the grace, and not
	// until the usual limit (3 periods) has passed since the wake
	for at := wake.Add(wakeStep); at.Sub(wake) <= 45*time.Minute; at = at.Add(wakeStep) {
		if cs := r.eval(events.KindPerceptionClockSession, at); len(cs) != 0 {
			t.Fatalf("a notice %v after waking: %v", at.Sub(wake), keys(cs))
		}
	}
	c := mustOne(t, r.eval(events.KindPerceptionClockSession, wake.Add(50*time.Minute)))
	if c.DedupKey != "data_stale:portfolio:stale1" || c.Evidence["reason"] != "quiet" {
		t.Fatalf("%+v", c)
	}
	// and what it says about the silence is the silence since the wake, not the sleep
	if got := c.Evidence["silent_seconds"]; got != int64(50*60) {
		t.Fatalf("silent_seconds = %v, want the 50 minutes since waking", got)
	}
}

// A source that speaks after the wake is never called quiet at all, however long the
// sleep was and however often it repeats; each cycle is a new gap, none an outage.
func TestDataStale_RepeatedSleepsNeverAnnounce(t *testing.T) {
	r := sleepRig(t, nil)
	at := noon
	for cycle := 0; cycle < 4; cycle++ {
		if cs := r.runAwake(at, at.Add(30*time.Minute)); len(cs) != 0 {
			t.Fatalf("cycle %d: %v", cycle, keys(cs))
		}
		at = at.Add(30*time.Minute + (10+time.Duration(cycle)*7)*time.Hour) // sleep
		// wake: evaluated first, the poller speaks a little later
		if cs := r.eval(events.KindPerceptionClockSession, at); len(cs) != 0 {
			t.Fatalf("cycle %d woke into a notice: %v", cycle, keys(cs))
		}
		r.spoke(at.Add(40 * time.Second))
		at = at.Add(time.Minute)
	}
	if cs := r.eval(events.KindPerceptionClockSession, at.Add(time.Minute)); len(cs) != 0 {
		t.Fatalf("%v", keys(cs))
	}
}

// An outage announced before the sleep is neither repeated nor declared over by the wake
// (the "back" 9 seconds later); it is cleared only when the source really speaks.
func TestDataStale_OutageAcrossSleepIsNotClearedOnNoNews(t *testing.T) {
	r := sleepRig(t, nil)
	r.spoke(noon)
	r.eval(events.KindPerceptionClockSession, noon)
	r.runAwake(noon.Add(wakeStep), noon.Add(30*time.Minute)) // speaks at +15, +30 ... re-stamp below
	r.v.src["portfolio"] = perception.SourceHealth{LastEventAt: noon.Add(5 * time.Minute)}
	r.v.srcState["portfolio"] = worldmodel.SourceView{Name: "portfolio", LastEventAt: noon.Add(5 * time.Minute), LastOKAt: noon.Add(5 * time.Minute)}
	var stale []proactive.Candidate
	for at := noon.Add(35 * time.Minute); at.Before(noon.Add(56 * time.Minute)); at = at.Add(wakeStep) {
		stale = append(stale, r.eval(events.KindPerceptionClockSession, at)...)
	}
	c := mustOne(t, stale)
	if c.DedupKey != "data_stale:portfolio:stale1" {
		t.Fatalf("%+v", c)
	}
	wake := noon.Add(20 * time.Hour)
	for i := 0; i < 5; i++ {
		if cs := r.eval(events.KindPerceptionClockSession, wake.Add(time.Duration(i)*wakeStep)); len(cs) != 0 {
			t.Fatalf("the wake changed the outage: %v", keys(cs))
		}
	}
	r.spoke(wake.Add(6 * time.Minute))
	c = mustOne(t, r.eval(events.KindPerceptionPortfolioSnapshot, wake.Add(6*time.Minute)))
	if c.DedupKey != "data_stale:portfolio:ok1" {
		t.Fatalf("%+v", c)
	}
}

// A degraded source after a resume: no notice inside the grace (so an outage that ends
// inside it is never announced), and one once the grace has passed, with the last error.
func TestDataStale_UnreadableAfterResumeWaitsForTheGrace(t *testing.T) {
	r := sleepRig(t, func(c *PortfolioConfig) {
		c.StaleSources = func() []StaleSource {
			return []StaleSource{{Name: "portfolio", ExpectedEvery: 15 * time.Minute, Market: calendar.Crypto}}
		}
	})
	r.runAwake(noon, noon.Add(15*time.Minute))
	last := noon.Add(15 * time.Minute)
	degraded := func(at time.Time) {
		r.v.src["portfolio"] = perception.SourceHealth{LastEventAt: at, LastError: "okx/main: timeout", LastErrorAt: at}
		r.v.srcState["portfolio"] = worldmodel.SourceView{
			Name: "portfolio", Degraded: true, Reason: "okx/main: timeout", LastEventAt: at, LastOKAt: last,
			LastErrorAt: at, ConsecutiveDegraded: 5,
		}
	}
	wake := last.Add(9 * time.Hour)
	degraded(last.Add(time.Minute))
	if cs := r.eval(events.KindPerceptionClockSession, wake); len(cs) != 0 {
		t.Fatalf("an unreadable notice on the wake: %v", keys(cs))
	}
	// inside the grace (15 min + 2 min): nothing, and an outage that ends here is never announced
	if cs := r.eval(events.KindPerceptionClockSession, wake.Add(10*time.Minute)); len(cs) != 0 {
		t.Fatalf("%v", keys(cs))
	}
	r.v.srcState["portfolio"] = worldmodel.SourceView{Name: "portfolio", LastEventAt: wake.Add(12 * time.Minute), LastOKAt: wake.Add(12 * time.Minute)}
	r.v.src["portfolio"] = perception.SourceHealth{LastEventAt: wake.Add(12 * time.Minute)}
	if cs := r.eval(events.KindPerceptionClockSession, wake.Add(20*time.Minute)); len(cs) != 0 {
		t.Fatalf("an outage that ended inside the grace was announced: %v", keys(cs))
	}

	// the same, but still degraded when the grace is over
	r2 := sleepRig(t, nil)
	r2.runAwake(noon, noon.Add(15*time.Minute))
	r2.v.src["portfolio"] = perception.SourceHealth{LastEventAt: last.Add(time.Minute), LastError: "okx/main: timeout", LastErrorAt: last.Add(time.Minute)}
	r2.v.srcState["portfolio"] = worldmodel.SourceView{
		Name: "portfolio", Degraded: true, Reason: "okx/main: timeout", LastEventAt: last.Add(time.Minute), LastOKAt: last,
		ConsecutiveDegraded: 5,
	}
	r2.eval(events.KindPerceptionClockSession, wake)
	if cs := r2.eval(events.KindPerceptionClockSession, wake.Add(16*time.Minute)); len(cs) != 0 {
		t.Fatalf("inside the expected period and grace: %v", keys(cs))
	}
	c := mustOne(t, r2.eval(events.KindPerceptionClockSession, wake.Add(18*time.Minute)))
	if c.Evidence["reason"] != "unreadable" || c.Evidence["last_error"] != "okx/main: timeout" {
		t.Fatalf("%+v", c)
	}
}

// A real outage while the gateway keeps running is reported exactly as before: once, at
// the limit (3 periods), and the notice says how long.
func TestDataStale_RealTwoHourSilenceIsStillReported(t *testing.T) {
	r := sleepRig(t, nil)
	r.runAwake(noon, noon.Add(time.Hour)) // the last word is at +60m
	var got []proactive.Candidate
	firstAt := time.Duration(0)
	for at := noon.Add(time.Hour + wakeStep); at.Before(noon.Add(3 * time.Hour)); at = at.Add(wakeStep) {
		cs := r.eval(events.KindPerceptionClockSession, at)
		if len(cs) > 0 && firstAt == 0 {
			firstAt = at.Sub(noon.Add(time.Hour))
		}
		got = append(got, cs...)
	}
	c := mustOne(t, got)
	if c.DedupKey != "data_stale:portfolio:stale1" || c.Evidence["reason"] != "quiet" {
		t.Fatalf("%+v", c)
	}
	if firstAt != 50*time.Minute { // the first evaluation past 3 x 15 min
		t.Fatalf("reported %v after the last word", firstAt)
	}
	if !strings.Contains(c.Title, "nothing has come through for 50 min") {
		t.Fatalf("%q", c.Title)
	}
}

// The monotonic clock tells the truth when there is one: two readings that both carry it
// and agree are a gateway that was awake the whole time, however long the gap.
func TestSuspendedFor(t *testing.T) {
	a := time.Now()
	if !hasMono(a) {
		t.Skip("this platform's clock has no monotonic reading")
	}
	if d := suspendedFor(a, a.Add(26*time.Hour), 15*time.Minute); d != 0 {
		t.Fatalf("an awake 26-hour gap read as a suspension of %v", d)
	}
	// no monotonic reading on either side: the gap decides
	w1, w2 := a.Round(0), a.Round(0).Add(26*time.Hour)
	if d := suspendedFor(w1, w2, 15*time.Minute); d != 26*time.Hour {
		t.Fatalf("got %v", d)
	}
	if d := suspendedFor(w1, w1.Add(40*time.Minute), 15*time.Minute); d != 0 {
		t.Fatalf("40 min with a 15 min source is three periods or fewer: %v", d)
	}
	if d := suspendedFor(w1, w1.Add(50*time.Minute), 15*time.Minute); d == 0 {
		t.Fatal("a gap of more than 3 periods is not a gateway that was running")
	}
	// one side has it and the other has not (a restored time): the gap decides
	if d := suspendedFor(w1, a.Add(26*time.Hour), time.Minute); d <= 0 {
		t.Fatal("mixed clocks")
	}
}

func thaiRig(t *testing.T) *rig {
	t.Helper()
	r := sleepRig(t, func(c *PortfolioConfig) { c.Language = func() string { return "th" } })
	return r
}

// "Unreadable" is reported after N failures, with the last error, when it last worked and
// a next step; in English and in Thai.
func TestDataStale_UnreadableNoticeCarriesWhatToDo(t *testing.T) {
	for _, lang := range []string{"en", "th"} {
		r := sleepRig(t, func(c *PortfolioConfig) { c.Language = func() string { return lang } })
		lastOK := noon.Add(-95 * time.Minute)
		set := func(n int) {
			r.v.src["portfolio"] = perception.SourceHealth{LastEventAt: noon, LastError: "okx/main: request timeout", LastErrorAt: noon}
			r.v.srcState["portfolio"] = worldmodel.SourceView{
				Name: "portfolio", Degraded: true, Reason: "okx/main: request timeout", LastEventAt: noon, LastOKAt: lastOK,
				LastErrorAt: noon, ConsecutiveDegraded: n,
			}
		}
		set(1)
		r.eval(events.KindPerceptionSourceHealth, noon)
		set(2)
		if cs := r.eval(events.KindPerceptionSourceHealth, noon.Add(time.Minute)); len(cs) != 0 {
			t.Fatalf("%s: reported after 2 failures: %v", lang, keys(cs))
		}
		set(3)
		c := mustOne(t, r.eval(events.KindPerceptionSourceHealth, noon.Add(2*time.Minute)))
		if c.Evidence["reason"] != "unreadable" || c.Evidence["last_error"] != "okx/main: request timeout" {
			t.Fatalf("%s: %+v", lang, c.Evidence)
		}
		if c.Compose != proactive.ComposeTemplate || c.Trust != proactive.TrustSystem {
			t.Fatalf("%s: %+v", lang, c)
		}
		want := []string{"okx/main: request timeout", "10:25", "khunquant status"}
		if lang == "th" {
			want = append(want, "อ่านไม่ได้ครับ", "ข้อผิดพลาดล่าสุดที่รายงานคือ:", "ทำงานได้ล่าสุดเมื่อ 10:25 ครับ", "สิ่งที่ลองทำได้:", "การแจ้งเตือนที่ใช้ข้อมูลนี้จะยังไม่ถูกตรวจ")
		} else {
			want = append(want, "can't be read", "The last error it reported was:", "It last worked at 10:25.", "What to try:", "Alerts that rely on it aren't being checked")
		}
		text := c.Title + "\n" + c.Detail
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: %q is missing from:\n%s", lang, w, text)
			}
		}
		t.Logf("%s:\n%s\n%s", lang, c.Title, c.Detail)
	}
}

// A quiet source names when it last spoke (today: the time; another day: with the date),
// has no error line when it reported none, and says so when it never worked.
func TestDataStale_QuietNoticeLastWorkedAndNoError(t *testing.T) {
	r := thaiRig(t)
	r.spoke(noon.Add(-30 * time.Hour))
	r.eval(events.KindPerceptionClockSession, noon)
	for at := noon.Add(wakeStep); at.Sub(noon) <= 40*time.Minute; at = at.Add(wakeStep) {
		r.eval(events.KindPerceptionClockSession, at)
	}
	c := mustOne(t, r.eval(events.KindPerceptionClockSession, noon.Add(50*time.Minute)))
	if strings.Contains(c.Detail, "ข้อผิดพลาดล่าสุด") || !strings.Contains(c.Detail, "ทำงานได้ล่าสุดเมื่อ 9 Mar 06:00 ครับ") {
		t.Fatalf("%s", c.Detail)
	}

	r = sleepRig(t, nil)
	r.eval(events.KindPerceptionClockSession, noon)
	var c2 proactive.Candidate
	for at := noon.Add(wakeStep); at.Sub(noon) <= time.Hour; at = at.Add(wakeStep) {
		if cs := r.eval(events.KindPerceptionClockSession, at); len(cs) > 0 {
			c2 = cs[0]
		}
	}
	if !strings.Contains(c2.Detail, "It hasn't been read successfully since I started.") {
		t.Fatalf("%q", c2.Detail)
	}
}

// The last error is system text from outside: one line, bounded, with secrets out.
func TestCleanNoticeText_OneLineBoundedRedacted(t *testing.T) {
	logger.RegisterSecret("hunter2-registered-secret")
	in := "okx 401:\n\t  apikey=AKIA123456 failed,\r\n  Authorization: Bearer abc.def.ghi  token=\"x y z\" " +
		"hunter2-registered-secret " + strings.Repeat("é", 300)
	out := cleanNoticeText(in, staleErrRunes)
	if strings.ContainsAny(out, "\n\r\t") || strings.Contains(out, "  ") {
		t.Fatalf("not one line: %q", out)
	}
	for _, leak := range []string{"AKIA123456", "abc.def.ghi", "x y z", "hunter2-registered-secret"} {
		if strings.Contains(out, leak) {
			t.Fatalf("%q leaked in %q", leak, out)
		}
	}
	if n := utf8.RuneCountInString(out); n > staleErrRunes+1 {
		t.Fatalf("%d runes", n)
	}
	if !strings.HasSuffix(out, "…") || !utf8.ValidString(out) {
		t.Fatalf("%q", out)
	}
	if got := cleanNoticeText("  rate limited  ", staleErrRunes); got != "rate limited" {
		t.Fatalf("%q", got)
	}
}

// And the notice itself carries the cleaned text, in the detail and the evidence.
func TestDataStale_NoticeErrorIsCleaned(t *testing.T) {
	r := sleepRig(t, nil)
	dirty := "okx 401\napi_key=AKIAXYZ " + strings.Repeat("z", 400)
	r.v.src["portfolio"] = perception.SourceHealth{LastEventAt: noon, LastError: dirty, LastErrorAt: noon}
	r.v.srcState["portfolio"] = worldmodel.SourceView{Name: "portfolio", Degraded: true, Reason: dirty, LastEventAt: noon, ConsecutiveDegraded: 3}
	c := mustOne(t, r.eval(events.KindPerceptionSourceHealth, noon))
	if strings.Contains(c.Detail, "AKIAXYZ") || strings.Count(c.Detail, "\n") != 3 {
		t.Fatalf("%q", c.Detail)
	}
	if e, _ := c.Evidence["last_error"].(string); e == "" || strings.Contains(e, "AKIAXYZ") || utf8.RuneCountInString(e) > staleErrRunes+1 {
		t.Fatalf("%q", e)
	}
}
