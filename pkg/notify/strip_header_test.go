package notify

import (
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

func TestStripSessionHeader(t *testing.T) {
	const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	for s := proactive.SeverityInfo; s <= proactive.SeverityCritical; s++ {
		for _, tc := range []struct{ title, body, want string }{
			{"Title", "Body\n\nmore", "Title\nBody\n\nmore"}, {"", "Body", "Body"}, {"Title", "", "Title"}, {"", "", ""},
		} {
			if got := StripSessionHeader(sessionCopy(s, id, tc.title, tc.body)); got != tc.want {
				t.Errorf("%s: %q, want %q", s, got, tc.want)
			}
		}
	}
	for _, content := range []string{
		"", "an answer", "an answer\n[proactive · notice · " + id + "]\nx",
		"[proactive · notice · " + id + "] and more\nx", " [proactive · notice · " + id + "]\nx",
		"[proactive · urgent · " + id + "]\nx", "[proactive · Notice · " + id + "]\nx", "[proactive · notice · not-an-id]\nx",
		"[proactive · notice · ]\nx", "[proactive · notice]\nx", "[proactive · notice · " + id + "\nx",
		"[proactive · notice · " + id + "]]\nx", "[Proactive · notice · " + id + "]\nx",
	} {
		if got := StripSessionHeader(content); got != content {
			t.Errorf("%q became %q", content, got)
		}
	}
}
