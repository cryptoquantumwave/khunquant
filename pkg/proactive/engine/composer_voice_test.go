package engine

import (
	"context"
	"strings"
	"testing"
)

// The turn is told the owner's language and tone by code, so it has no reason to look
// the profile up.
func TestComposer_PromptCarriesTheOwnersLanguage(t *testing.T) {
	thai := false
	run := &fakeRunner{res: notifyText("ok")}
	c := NewComposer(run)
	c.Thai = func() bool { return thai }
	for i, want := range []string{"Write the note in English", "Write the note in Thai"} {
		thai = i == 1
		if _, err := c.Compose(context.Background(), template(), escalateItems()); err != nil {
			t.Fatal(err)
		}
		p := run.requests()[i].Prompt
		if !strings.HasPrefix(p, composePrompt) || !strings.Contains(p, want) || !strings.Contains(p, "you do not need get_profile") {
			t.Fatalf("prompt %d = %q, want it to carry %q", i, p, want)
		}
	}
}
