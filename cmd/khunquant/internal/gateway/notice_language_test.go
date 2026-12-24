package gateway

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/agent"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox/simclock"
)

// With no language in the profile, the alerts, the approval cards and the digest all
// take the one of USER.md; a language set in the profile wins.
func TestNoticeLanguage_FallsBackToUserMD(t *testing.T) {
	for name, tc := range map[string]struct {
		profile, userMD, want string
	}{
		"USER.md Thai":       {"", "- Language: Thai\n", intent.LanguageThai},
		"profile wins":       {intent.LanguageEnglish, "- Language: Thai\n", intent.LanguageEnglish},
		"profile Thai":       {intent.LanguageThai, "- Language: English\n", intent.LanguageThai},
		"the template line":  {"", "- Language: (Thai / English / both)\n", ""},
		"two that disagree":  {"", "- Language: Thai\n- Language: English\n", ""},
		"not one language":   {"", "- Language: Thai and English\n", ""},
		"no USER.md at all":  {"", "", ""},
		"nothing about that": {"", "- Name: x\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			clk := simclock.NewSim(time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC))
			d, st, _ := ownerLangDeps(t, clk)
			if tc.profile != "" {
				putLang(t, st, tc.profile)
			}
			if tc.userMD != "" {
				dir := agent.DefaultAgentWorkspace(d.Cfg)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "USER.md"), []byte(tc.userMD), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			thai := tc.want == intent.LanguageThai
			if got := newOwnerLanguage(d, time.Second)() == intent.LanguageThai; got != thai {
				t.Errorf("alerts Thai = %v", got)
			}
			db, err := proactiveDB(d)
			if err != nil {
				t.Fatal(err)
			}
			if got := profileLocale(d, db)(context.Background()).Lang == intent.LanguageThai; got != thai {
				t.Errorf("approval cards Thai = %v", got)
			}
			p, err := noticeProfiles{d: d, store: st}.Profile(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Language == intent.LanguageThai; got != thai {
				t.Errorf("digest Thai = %v", got)
			}
			// Nothing is written to the profile.
			stored, err := st.Profile(context.Background())
			if err != nil || stored.Language != tc.profile {
				t.Errorf("stored language %q (%v), want %q", stored.Language, err, tc.profile)
			}
		})
	}
}
