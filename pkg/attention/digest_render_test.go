package attention

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
)

// The prefixes the digest tells kinds apart by are the triggers' own (attention may not
// import them outside a test).
func TestDigestKindPrefixesMatchTriggers(t *testing.T) {
	if kindPrefixStale != triggers.KindDataStale+":" || kindPrefixExternal != triggers.KindExternal+":" ||
		kindPrefixNews != triggers.KindNewsRelevant+":" {
		t.Fatalf("prefixes %q %q %q", kindPrefixStale, kindPrefixExternal, kindPrefixNews)
	}
	if !strings.HasPrefix(triggers.StaleAccountsKey(3), kindPrefixAccountsOut) ||
		!strings.HasPrefix(triggers.StaleAccountsBackKey(3), kindPrefixAccountsBack) {
		t.Fatalf("account prefixes %q %q", kindPrefixAccountsOut, kindPrefixAccountsBack)
	}
	for key, want := range map[string]string{
		triggers.StaleKey("portfolio", 3):      "portfolio",
		triggers.StaleClearKey("portfolio", 3): "portfolio",
	} {
		d := Decision{Candidate: proactive.Candidate{DedupKey: key}}
		if name, _, ok := staleItem(d); !ok || name != want {
			t.Errorf("staleItem(%q) = %q, %v", key, name, ok)
		}
	}
	d := Decision{Candidate: proactive.Candidate{DedupKey: triggers.ExternalKey("btc-news", []byte{1, 2, 3, 4})}}
	if !strings.HasPrefix(d.Candidate.DedupKey, kindPrefixExternal) {
		t.Fatalf("external key %q", d.Candidate.DedupKey)
	}
	if !strings.HasPrefix(triggers.NewsKey("BTC", "etf", "up"), kindPrefixNews) {
		t.Fatal("news key")
	}
}

// at is a time on the owner's Bangkok day of bkkAt(0, ...).
func item(id, key, title, subject string, sev proactive.Severity, sal float64, at time.Time, reason string) Decision {
	return Decision{
		ID: id, At: at, Disposition: proactive.DispDigest, Reason: reason,
		Candidate: proactive.Candidate{
			DedupKey: key, Title: title, Subject: subject, Severity: sev, Salience: sal, At: at,
		},
	}
}

// staleItems are the kinds of item the owner's digest was made of. The quiet items are
// warnings, the back items info, as the trigger makes them.
func quiet(source string, n int, at time.Time, reason string) Decision {
	d := item("q-"+source+strconv.Itoa(n), triggers.StaleKey(source, n), "Data source quiet: "+source, "source:"+source, warning, 0.6, at, ReasonInfoToDigest)
	d.Candidate.Evidence = map[string]any{"source": source, "reason": reason, "outage": n}
	return d
}

func back(id, source string, n int, at time.Time) Decision {
	return item(id, triggers.StaleClearKey(source, n), "Data source back: "+source, "source:"+source, info, 0.2, at, ReasonInfoToDigest)
}

// The five items of the owner's real digest, as it was sent: keys as headings, a quiet
// and two backs of one source on three lines.
func ownerDigest() []Decision {
	ext := item("e", "external:btc-news:ab12cd34", "btc-news", "btc-news", notice, 0.5, bkkAt(0, 18, 0), ReasonInfoToDigest)
	ext.Candidate.Quote = "BTC rose 0.1%"
	return []Decision{
		ext,
		quiet("market", 1, bkkAt(0, 19, 0), "quiet"),
		quiet("portfolio", 1, bkkAt(0, 19, 10), "quiet"),
		back("b1", "portfolio", 1, bkkAt(0, 21, 13)),
		back("b2", "portfolio", 1, bkkAt(0, 21, 13).Add(time.Minute)),
	}
}

// marketQuiet is the live state behind ownerDigest.
var marketQuiet = dataView(src("market", proactive.DataQuiet, bkkAt(0, 19, 0), bkkAt(0, 19, 0)))

func TestRenderDigest_OwnersFiveItems_English(t *testing.T) {
	items := ownerDigest()
	title, body, _ := (&Digest{Items: items}).render(marketQuiet)
	if title != "Daily digest — 3 items" {
		t.Fatalf("title = %q", title)
	}
	want := strings.Join([]string{
		"Data sources",
		"• Market data: paused since 19:00",
		"• Portfolio data: paused 19:10–21:13, back to normal",
		"External alert: btc-news",
		"• 18:00 · Alert received",
	}, "\n")
	if body != want {
		t.Fatalf("body =\n%s\nwant\n%s", body, want)
	}
	for _, bad := range []string{"source:", "Data source quiet", "Data source back", "BTC rose", ">"} {
		if strings.Contains(body, bad) {
			t.Errorf("body has %q:\n%s", bad, body)
		}
	}
	if len(items) != 5 {
		t.Fatal("input changed")
	}
}

func TestRenderDigest_OwnersFiveItems_Thai(t *testing.T) {
	title, body, _ := (&Digest{Items: ownerDigest(), Thai: true}).render(marketQuiet)
	if title != "สรุปประจำวัน — 3 รายการ" {
		t.Fatalf("title = %q", title)
	}
	want := strings.Join([]string{
		"แหล่งข้อมูล",
		"• ข้อมูลตลาด: ไม่มีข้อมูลเข้าตั้งแต่ 19:00",
		"• ข้อมูลพอร์ต: ไม่มีข้อมูลเข้า 19:10–21:13 แล้วกลับมาปกติ",
		"การแจ้งเตือนจากภายนอก: btc-news",
		"• 18:00 · ได้รับการแจ้งเตือน",
	}, "\n")
	if body != want {
		t.Fatalf("body =\n%s\nwant\n%s", body, want)
	}
}

func TestRenderDigest_StaleShapes(t *testing.T) {
	t0 := bkkAt(0, 9, 0)
	cases := []struct {
		name  string
		items []Decision
		want  string
	}{
		{"back only", []Decision{back("b", "market", 2, t0.Add(5*time.Minute))}, "• Market data: back to normal at 09:05"},
		{"unreadable and recovered", []Decision{
			quiet("market", 1, t0, "unreadable"), back("b", "market", 1, t0.Add(30*time.Minute)),
		}, "• Market data: unreadable 09:00–09:30, back to normal"},
		{"still down, unreadable", []Decision{quiet("futures", 1, t0, "unreadable")}, "• Futures data: unreadable when last known, at 09:00"},
		{"two outages", []Decision{
			quiet("portfolio", 1, t0, "quiet"), back("b1", "portfolio", 1, t0.Add(10*time.Minute)),
			quiet("portfolio", 2, t0.Add(time.Hour), "quiet"), back("b2", "portfolio", 2, t0.Add(80*time.Minute)),
		}, "• Portfolio data: paused 09:00–09:10; paused 10:00–10:20, back to normal"},
		{"recovered, then down again", []Decision{
			quiet("portfolio", 1, t0, "quiet"), back("b1", "portfolio", 1, t0.Add(10*time.Minute)),
			quiet("portfolio", 2, t0.Add(time.Hour), "quiet"),
		}, "• Portfolio data: paused 09:00–09:10; paused when last known, at 10:00"},
		{"unknown source name", []Decision{quiet("my-feed", 1, t0, "quiet")}, "• Data source my-feed: paused when last known, at 09:00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, body, _ := renderDigest(c.items, false)
			if !strings.Contains(body, c.want) || strings.Count(body, "• ") != 1 {
				t.Fatalf("body =\n%s\nwant %q on one line", body, c.want)
			}
		})
	}
}

// A source whose recovery ranks below the cut must not be called paused: lines are merged
// before the cut, and "and N more" counts the decisions not shown.
func TestRenderDigest_MergeBeforeCap(t *testing.T) {
	t0 := bkkAt(0, 9, 0)
	items := []Decision{quiet("portfolio", 1, t0, "quiet"), back("b", "portfolio", 1, t0.Add(time.Hour))}
	for i := 0; i < 12; i++ {
		items = append(items, item("n"+strconv.Itoa(i), "k"+strconv.Itoa(i), "t"+strconv.Itoa(i), "S", notice, 0.5, t0.Add(time.Duration(i)*time.Second), ReasonInfoToDigest))
	}
	title, body, _ := renderDigest(items, false)
	if title != "Daily digest — 13 items" {
		t.Fatalf("title = %q", title)
	}
	if !strings.Contains(body, "• Portfolio data: paused 09:00–10:00, back to normal") || strings.Contains(body, "paused since") {
		t.Fatalf("the source was left paused:\n%s", body)
	}
	// 12 lines are shown: the source's line (2 decisions) and 11 of the 12 others.
	if strings.Count(body, "• ") != 12 || !strings.HasSuffix(body, "and 1 more") {
		t.Fatalf("body =\n%s", body)
	}
}

func TestRenderDigest_IdenticalLinesCollapse(t *testing.T) {
	t0 := bkkAt(0, 9, 0)
	items := []Decision{
		item("a", "k1", "BTC moved", "BTC/USDT", notice, 0.5, t0, ReasonInfoToDigest),
		item("b", "k2", "BTC moved", "BTC/USDT", notice, 0.5, t0.Add(time.Second), ReasonInfoToDigest),
		item("c", "k3", "BTC moved", "BTC/USDT", notice, 0.5, t0.Add(2*time.Second), ReasonInfoToDigest),
		item("d", "external:x:1", "x", "x", notice, 0.4, t0, ReasonInfoToDigest),
		item("e", "external:x:2", "x", "x", notice, 0.4, t0.Add(time.Second), ReasonInfoToDigest),
	}
	title, body, _ := renderDigest(items, false)
	want := "BTC/USDT\n• 09:00 · BTC moved (×3)\nExternal alert: x\n• 09:00 · Alert received (×2)"
	if title != "Daily digest — 2 items" || body != want {
		t.Fatalf("%q\n%s\nwant\n%s", title, body, want)
	}
}

func TestRenderDigest_NewsAndFallbacks(t *testing.T) {
	t0 := bkkAt(0, 9, 0)
	items := []Decision{
		item("n", "news_relevant:BTC:etf:up", "News on BTC: a regulation update that looks positive (high impact).", "BTC", info, 0.3, t0, ReasonInfoToDigest),
		item("t", "news_relevant:ETH:hack:down", "ข่าวเกี่ยวกับ ETH: เหตุแฮ็ก ซึ่งดูเป็นลบ (ผลกระทบสูง) ครับ", "ETH", info, 0.3, t0, ReasonInfoToDigest),
		item("o2", "news_relevant:SOL:old:down", "News: SOL, hack (high impact, likely down)", "SOL", info, 0.3, t0, ReasonInfoToDigest), // an older build's title
		item("o", "other:1", "something", "", info, 0.1, t0, ReasonInfoToDigest),
		item("x", "external:\u202eevil\nname:1", "evil\nname sent you an alert.", "evil\nname", info, 0.2, t0, ReasonInfoToDigest),
		item("l", "external:old:1", "old-name", "", info, 0.2, t0, ReasonInfoToDigest), // queued by an older build: the name is the title
	}
	items[4].Candidate.Quote = "[bank](https://evil.example)"
	_, body, _ := renderDigest(items, false)
	want := "News\n• 09:00 · BTC: a regulation update that looks positive (high impact).\n• 09:00 · SOL, hack (high impact, likely down)\n• 09:00 · ETH: เหตุแฮ็ก ซึ่งดูเป็นลบ (ผลกระทบสูง) ครับ\nExternal alert: old-name\n• 09:00 · Alert received\nExternal alert: evil name\n• 09:00 · Alert received\nGeneral\n• 09:00 · something"
	if body != want {
		t.Fatalf("body =\n%s\nwant\n%s", body, want)
	}
	if _, body, _ = renderDigest(items[3:4], true); body != "ทั่วไป\n• 09:00 · something" {
		t.Fatalf("thai fallback = %q", body)
	}
}

// What the notify path shows for an alert that carries its note: the label from the
// trigger, a blank line, then the quoted note.
func TestRenderGroup_AlertNoteIsLabelled(t *testing.T) {
	c := proactive.Candidate{
		DedupKey: "price_cross:binance:BTC/USDT:above:98098",
		Title:    "BTC/USDT just crossed above your 98,098 line on Binance — it's at 98,500 now.",
		Subject:  "BTC/USDT", Trust: proactive.TrustExchange,
		Detail: "Your note (set with the alert):", Quote: "BTC rose 0.1% (Target: 98098)",
	}
	m := renderGroup([]Item{{Candidate: c}}, false)
	want := "Your note (set with the alert):\n\n> BTC rose 0.1% (Target: 98098)"
	if m.Body != want {
		t.Fatalf("body =\n%s\nwant\n%s", m.Body, want)
	}
	if strings.Contains(m.SessionBody, "BTC rose") || !strings.Contains(m.SessionBody, "Your note") {
		t.Fatalf("session = %q", m.SessionBody)
	}
}

// The title counts the lines a reader sees and those only counted in "and N more": two notes
// merged into one line are one.
func TestDigestTitle_CountsWhatIsListed(t *testing.T) {
	item := func(id, subject, title string) Decision {
		return Decision{ID: id, Candidate: proactive.Candidate{DedupKey: id, Subject: subject, Title: title}}
	}
	title, body := RenderDigest([]Decision{item("a", "BTC", "same"), item("b", "BTC", "same")})
	if title != "Daily digest — 1 item" || strings.Count(body, "• ") != 1 {
		t.Errorf("%q\n%s", title, body)
	}
	var many []Decision
	for i := range maxDigestItems + 3 {
		many = append(many, item(fmt.Sprint(i), "BTC", fmt.Sprint("line ", i)))
	}
	title, body = RenderDigest(many)
	if want := fmt.Sprintf("Daily digest — %d items", maxDigestItems+3); title != want || !strings.Contains(body, "and 3 more") {
		t.Errorf("%q\n%s", title, body)
	}
}
