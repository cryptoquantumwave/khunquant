package dashboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
)

func (g *rig) notices(f NoticeFilter) ([]Notice, bool) {
	g.t.Helper()
	if f.Limit == 0 {
		f.Limit = 20
	}
	out, more, err := g.r.RecentNotices(context.Background(), f)
	if err != nil {
		g.t.Fatal(err)
	}
	return out, more
}

// keyed gives the newest planted decision a dedup key and a base asset of its own.
func (g *rig) keyed(id, key, base string) {
	g.t.Helper()
	g.exec(`UPDATE attention_decisions SET dedup_key = ?, base_asset = NULLIF(?, '') WHERE id = ?`, key, base, id)
}

func TestRecentNotices_WhatBecameOfEach(t *testing.T) {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for name, tc := range map[string]struct {
		d              dec
		sql            string // run on the row afterwards
		f              NoticeFilter
		outcome, whyIn string
		sent           bool
	}{
		"sent": {d: dec{at: ago(time.Hour), disp: "notify", reason: attention.ReasonTemplate, delivered: ago(time.Hour)}, outcome: "sent", sent: true},
		"sent at night, the owner's alert": {d: dec{at: ago(time.Hour), disp: "escalate", reason: attention.ReasonOwnerAlertQuiet, delivered: ago(time.Hour)},
			outcome: "sent", whyIn: "alert the owner set", sent: true},
		"being sent": {d: dec{at: ago(time.Minute), disp: "notify", reason: attention.ReasonTemplate}, outcome: "being sent"},
		"nobody knows": {d: dec{at: ago(3 * time.Hour), disp: "notify", reason: attention.ReasonTemplate},
			outcome: "not confirmed as sent", whyIn: "stopped before it was sent"},
		"given up": {d: dec{at: ago(3 * time.Hour), disp: "notify", reason: attention.ReasonProtective}, sql: `UPDATE attention_decisions SET delivered_at_ms = at_ms + 1`,
			outcome: "not sent", whyIn: "could not be reached"},
		"waiting": {d: dec{at: ago(time.Hour), disp: "digest", reason: attention.ReasonQuietHours}, outcome: "waiting for the next digest", whyIn: "quiet hours"},
		"sent in a digest": {d: dec{at: ago(9 * time.Hour), disp: "digest", reason: attention.ReasonBudget, delivered: ago(time.Hour)},
			outcome: "sent in a digest", whyIn: "limit of messages", sent: true},
		"no digest to wait for": {d: dec{at: ago(time.Hour), disp: "digest", reason: attention.ReasonBudget}, f: NoticeFilter{NoDigest: true},
			outcome: "held back, not sent", whyIn: "digest, which is switched off"},
		"the owner's alert is told all the same": {d: dec{at: ago(time.Hour), disp: "digest", reason: attention.ReasonDeferred,
			candidate: `{"Title":"BTC","OwnerRequested":true}`}, f: NoticeFilter{NoDigest: true}, outcome: "waiting for the next digest", whyIn: "could not be sent when it happened"},
		"muted":     {d: dec{at: ago(time.Hour), disp: "drop", reason: attention.ReasonMuted}, outcome: "muted, not sent", whyIn: "had muted"},
		"a repeat":  {d: dec{at: ago(time.Hour), disp: "drop", reason: attention.ReasonDedupSame}, outcome: "dropped, not sent", whyIn: "already been told"},
		"inhibited": {d: dec{at: ago(time.Hour), disp: "drop", reason: attention.ReasonInhibitedPrefix + "dn:12:SECRET"}, outcome: "dropped, not sent", whyIn: "larger problem"},
		"over":      {d: dec{at: ago(time.Hour), disp: "drop", reason: attention.ReasonEndedBeforeDigest}, outcome: "dropped, not sent", whyIn: "over before the digest"},
		"rehearsal": {d: dec{at: ago(time.Hour), disp: "log", reason: attention.ReasonShadow}, sql: `UPDATE attention_decisions SET shadow = 1`, outcome: "only recorded", whyIn: "may have been sent by that"},
		"a reason from a later version": {d: dec{at: ago(time.Hour), disp: "drop", reason: "SECRET_reason"}, outcome: "dropped, not sent", whyIn: reasonUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, false, false)
			g.decision(tc.d)
			if tc.sql != "" {
				g.exec(tc.sql)
			}
			got, more := g.notices(tc.f)
			if len(got) != 1 || more {
				t.Fatalf("notices = %+v, more %v", got, more)
			}
			n := got[0]
			if n.Outcome != tc.outcome || !strings.Contains(n.Why, tc.whyIn) || (tc.whyIn == "" && n.Why != "") || n.SentAt.IsZero() == tc.sent {
				t.Errorf("notice = %+v", n)
			}
			if n.Kind != "price alert" || !n.At.Equal(tc.d.at) || n.At.Location() != bkk {
				t.Errorf("kind or time: %+v", n)
			}
			if strings.Contains(n.Why+n.Outcome+n.Kind+n.Title, "SECRET") {
				t.Errorf("a stored key or reason leaks: %+v", n)
			}
		})
	}
}

// Every reason attention records and every kind of trigger has words of its own.
func TestRecentNotices_WordsForEveryReasonAndKind(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "attention", "rules.go"))
	if err != nil {
		t.Fatal(err)
	}
	reasons := regexp.MustCompile(`(?m)^\s+Reason\w+\s+= "([a-z_]+)"$`).FindAllStringSubmatch(string(src), -1)
	if len(reasons) < 15 {
		t.Fatalf("found %d reasons in rules.go", len(reasons))
	}
	for _, m := range reasons {
		if _, ok := noticeReasons[m[1]]; !ok {
			t.Errorf("no words for reason %q", m[1])
		}
	}
	files, err := filepath.Glob(filepath.Join("..", "triggers", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	kinds := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`\bKind[A-Z]\w+\s*= "([a-z_]+)"`).FindAllStringSubmatch(string(b), -1) {
			kinds++
			if got := noticeKind(m[1] + ":x"); got == otherNotice && m[1] != "dca_due" { // left out of the list
				t.Errorf("no words for trigger kind %q", m[1])
			}
		}
	}
	if kinds < 12 {
		t.Fatalf("found %d trigger kinds", kinds)
	}
	if got := noticeKind("SECRET_kind:1"); got != otherNotice {
		t.Errorf("an unknown kind reads %q", got)
	}
}

// Newest first, no more than asked, nothing older than the window, and a buy that fell
// due is no notice.
func TestRecentNotices_OrderAndBounds(t *testing.T) {
	g := newRig(t, false, false)
	for i := range 5 {
		id := g.decision(dec{at: now.Add(-time.Duration(i+1) * time.Hour), disp: "notify", delivered: now})
		g.keyed(id, id, "")
	}
	g.decision(dec{at: now.AddDate(0, 0, -NoticeDays-1), disp: "notify", delivered: now})
	g.decision(dec{at: now.Add(-time.Minute), disp: "notify", trigger: "dca_due:plan-1"})
	long := g.decision(dec{at: now.Add(-30 * time.Minute), disp: "notify", delivered: now,
		candidate: `{"Title":"a\nb ` + strings.Repeat("ก", 300) + `","Quote":"QUOTE-MARKER","DedupKey":"KEY-MARKER"}`})
	g.keyed(long, "long", "")

	got, more := g.notices(NoticeFilter{Limit: 3})
	if len(got) != 3 || !more || got[1].Title != "tdec-001" || got[2].Title != "tdec-002" {
		t.Fatalf("notices = %+v, more %v", got, more)
	}
	if title := got[0].Title; !strings.HasPrefix(title, "a b ก") || len([]rune(title)) > maxNoticeTitle+3 {
		t.Errorf("title = %q", title)
	}
	if got, more = g.notices(NoticeFilter{}); len(got) != 6 || more {
		t.Errorf("%d notices, more %v, want 6 and no more", len(got), more)
	}
	for _, limit := range []int{0, -1, MaxLimit + 1} {
		if _, _, err := g.r.RecentNotices(context.Background(), NoticeFilter{Limit: limit}); err == nil {
			t.Errorf("limit %d was accepted", limit)
		}
	}
}

// Many drops of one notice are one line, so that they do not push the rest off the list.
func TestRecentNotices_RepeatsAreOneLine(t *testing.T) {
	g := newRig(t, false, false)
	old := g.decision(dec{at: now.Add(-20 * time.Hour), disp: "notify", delivered: now.Add(-20 * time.Hour), candidate: `{"Title":"the one that matters"}`})
	g.keyed(old, "x", "")
	for i := range 40 {
		id := g.decision(dec{at: now.Add(-time.Duration(i+1) * time.Minute), disp: "drop", reason: attention.ReasonDedupSame, candidate: `{"Title":"again"}`})
		g.keyed(id, "same", "")
	}
	for i := range 2 { // messages that were sent are never put together
		id := g.decision(dec{at: now.Add(-time.Duration(i+2) * time.Hour), disp: "notify", delivered: now, candidate: `{"Title":"sent"}`})
		g.keyed(id, "sent", "")
	}
	got, more := g.notices(NoticeFilter{Limit: 4})
	if len(got) != 4 || more || got[0].Title != "again" || got[0].Repeats != 39 || !got[0].Since.Equal(now.Add(-40*time.Minute)) ||
		got[1].Repeats != 0 || got[3].Title != "the one that matters" {
		t.Fatalf("notices = %+v, more %v", got, more)
	}
	// Past the limit they are still one.
	if got, more = g.notices(NoticeFilter{Limit: 1}); len(got) != 1 || got[0].Repeats != 39 || !more {
		t.Fatalf("notices = %+v, more %v", got, more)
	}
}

func TestRecentNotices_ByAsset(t *testing.T) {
	g := newRig(t, false, false)
	for i, d := range []struct{ title, base string }{
		{"BTC/USDT ข้ามเส้น", ""}, {"ราคาBTCขึ้นแรง", ""}, {"no symbol in it", "BTC"}, {"WBTC moved", ""}, {"ETH moved", "ETH"},
	} {
		id := g.decision(dec{at: now.Add(-time.Duration(i+1) * time.Hour), disp: "notify", delivered: now, candidate: `{"Title":"` + d.title + `"}`})
		g.keyed(id, id, d.base)
	}
	for _, asset := range []string{"BTC", "btc", "BTC/USDT", " btc-usdt"} {
		got, _ := g.notices(NoticeFilter{Asset: asset})
		if len(got) != 3 {
			t.Errorf("%q: %+v", asset, got)
		}
	}
	if got, _ := g.notices(NoticeFilter{Asset: "SOL"}); len(got) != 0 {
		t.Errorf("SOL: %+v", got)
	}
	for _, asset := range []string{"%", "บิตคอยน์"} { // not "all of them"
		if got, _, err := g.r.RecentNotices(context.Background(), NoticeFilter{Asset: asset, Limit: 5}); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%q: %+v, %v", asset, got, err)
		}
	}
}
