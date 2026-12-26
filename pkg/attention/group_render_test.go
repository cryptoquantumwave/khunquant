package attention

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// A text of sentences with a figure in each, so that a cut one is easy to see.
func sentences(n int) string {
	var out []string
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf("This is sentence number %d of the text.", i))
	}
	return strings.Join(out, " ")
}

func TestRenderGroup_AGroupShowsEveryLineOfEachItem(t *testing.T) {
	quoted := detailItem("your line was crossed", "Now 61,000.\nYour note:", "")
	quoted.Candidate.Quote = "first quoted\nsecond quoted"
	m := renderGroup([]Item{
		detailItem("accounts out", "• one: refused.\n• two: expired.\nThe rest is watched.", ""),
		quoted,
		detailItem("the model's line", "", "It goes on here.\nWant a plan?"),
	}, false)
	want := "• accounts out\n  • one: refused.\n  • two: expired.\n  The rest is watched.\n" +
		"• your line was crossed\n  Now 61,000.\n  Your note:\n  > first quoted\n  > second quoted\n" +
		"• the model's line\n  It goes on here.\n  Want a plan?"
	if m.Body != want {
		t.Fatalf("body = %q\nwant   %q", m.Body, want)
	}
	if strings.Contains(m.SessionBody, "> ") || !strings.HasSuffix(m.SessionBody, "\n"+SessionWithheld) ||
		!strings.Contains(m.SessionBody, "Now 61,000.\n  Your note:\n• the model's line") {
		t.Fatalf("session = %q", m.SessionBody)
	}
}

// Text that has no usable space is still delivered whole, alone or in a group.
func TestRenderGroup_TextWithoutSpacesComesOutWhole(t *testing.T) {
	long := strings.Repeat("ไม่มีเว้นวรรคเลย", 40)
	title, rest := SplitTitle(long)
	it := Item{Candidate: proactive.Candidate{DedupKey: "k", Title: title}, TitleRest: rest}
	if m := renderGroup([]Item{it}, true); m.Title+m.Body != long {
		t.Fatalf("alone: %q + %q", m.Title, m.Body)
	}
	if m := renderGroup([]Item{it, detailItem("b", "", "")}, true); m.Body != "• "+long+"\n• b" {
		t.Fatalf("in a group: %q", m.Body)
	}
}

// A title longer than a title line (a trigger may send one) goes on in the body.
func TestRenderGroup_LongTitleOfATriggerIsNotCut(t *testing.T) {
	long := sentences(8)
	m := renderGroup([]Item{detailItem(long, "detail", "")}, false)
	if got := m.Title + " " + strings.Replace(m.Body, "\n\ndetail", "", 1); got != long {
		t.Fatalf("got %q\nwant %q", got, long)
	}
}

// When everything does not fit, the lowest-ranked items give way first, to a headline that is
// never cut inside a sentence, and in the end a line says how many are not listed.
func TestRenderGroup_TooLongFallsBackFromTheEnd(t *testing.T) {
	model := func(i int) Item {
		title, rest := SplitTitle(fmt.Sprintf("Item %d says that %s", i, sentences(12)))
		return Item{Candidate: proactive.Candidate{DedupKey: fmt.Sprint(i), Title: title}, TitleRest: rest, Prose: "Prose of " + fmt.Sprint(i) + "."}
	}
	var items []Item
	for i := range 8 {
		items = append(items, model(i))
	}
	m := renderGroup(items, false)
	if n := utf8.RuneCountInString(m.Body); n > maxGroupRunes {
		t.Fatalf("%d characters, the limit is %d", n, maxGroupRunes)
	}
	if !strings.Contains(m.Body, "Prose of 0.") || strings.Contains(m.Body, "Prose of 7.") || !strings.Contains(m.Body, "• Item 7 says") {
		t.Fatalf("the first item is whole and the last a headline: %q", m.Body)
	}
	for _, line := range strings.Split(m.Body, "\n") {
		if !endsSentence([]rune(line)) {
			t.Errorf("a line stops inside a sentence: %q", line)
		}
	}
	if strings.Contains(m.Body, "…") || strings.Contains(m.Body, "not listed") {
		t.Fatalf("body = %q", m.Body)
	}

	for thai, want := range map[bool]string{false: "and %d more not listed here", true: "และอีก %d เรื่องที่ไม่ได้แสดงไว้ตรงนี้ครับ"} {
		items = nil
		for i := range maxBuffered {
			items = append(items, detailItem(fmt.Sprintf("alert %02d %s", i, strings.Repeat("w", 100)), "", ""))
		}
		m = renderGroup(items, thai)
		listed := strings.Count(m.Body, "• alert ")
		if listed == 0 || listed == maxBuffered || !strings.HasSuffix(m.Body, "\n"+fmt.Sprintf(want, maxBuffered-listed)) ||
			utf8.RuneCountInString(m.Body) > maxGroupRunes {
			t.Fatalf("%d listed, body = %q", listed, m.Body)
		}
	}
}
