package gateway

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/agent"
	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/notify"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox/simclock"
	"github.com/cryptoquantumwave/khunquant/pkg/session"
)

const (
	chatThai    = "พอร์ตวันนี้เป็นยังไงบ้าง"
	chatEnglish = "how is my portfolio doing today"
)

// chatFixture is an owner with no language set, an agent loop with a real session store, and
// a clock the test moves.
type chatFixture struct {
	t     *testing.T
	d     assemblyDeps
	clk   *simclock.Sim
	st    *intent.Store
	store session.SessionStore
	key   string
}

func newChatFixture(t *testing.T, mut func(*config.Config)) *chatFixture {
	t.Helper()
	clk := simclock.NewSim(time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC))
	d, st, _ := ownerLangDeps(t, clk)
	withOwner("1001")(d.Cfg)
	if mut != nil {
		mut(d.Cfg)
	}
	d.AgentLoop = agent.NewAgentLoop(d.Cfg, bus.NewMessageBus(), &recordingProvider{})
	t.Cleanup(d.AgentLoop.Close)
	eff := d.Cfg.Proactive.Effective()
	return &chatFixture{
		t: t, d: d, clk: clk, st: st, store: d.AgentLoop.GetRegistry().GetDefaultAgent().Sessions,
		key: notify.OwnerSessionKey(d.Cfg, eff.Owner, "main"),
	}
}

func (f *chatFixture) say(role string, texts ...string) {
	for _, s := range texts {
		f.store.AddMessage(f.key, role, s)
	}
}

func (f *chatFixture) pass(d time.Duration) {
	f.t.Helper()
	if _, err := f.clk.Advance(context.Background(), f.clk.Now().Add(d), nil); err != nil {
		f.t.Fatal(err)
	}
}

func (f *chatFixture) userMD(text string) {
	f.t.Helper()
	dir := agent.DefaultAgentWorkspace(f.d.Cfg)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "USER.md"), []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// answers is what each user of the notice language gets: the alerts and the composer, the
// approval cards, and the digest.
func (f *chatFixture) answers() []bool {
	f.t.Helper()
	db, err := proactiveDB(f.d)
	if err != nil {
		f.t.Fatal(err)
	}
	p, err := noticeProfiles{d: f.d, store: f.st}.Profile(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return []bool{
		newOwnerLanguage(f.d, time.Second)() == intent.LanguageThai,
		profileLocale(f.d, db)(context.Background()).Lang == "th",
		p.Language == intent.LanguageThai,
	}
}

func (f *chatFixture) wantThai(want bool) {
	f.t.Helper()
	if got := f.answers(); slices.Contains(got, !want) {
		f.t.Errorf("Thai for alerts, cards, digest = %v, want %v", got, want)
	}
}

// With no language set, the language the owner writes in decides, for every notice alike; a
// language set in the profile or in USER.md comes before it, and "both" or the untouched
// placeholder set none.
func TestOwnerChatLanguage_ComesAfterTheProfileAndUserMD(t *testing.T) {
	template, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "workspace", "USER.md"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		profile, userMD string
		thai            bool
	}{
		"nothing set":                 {"", "", true},
		"the USER.md template":        {"", string(template), true},
		"USER.md says both":           {"", "- Language: both\n", true},
		"USER.md says Thai / English": {"", "- Language: Thai / English\n", true},
		"USER.md says English":        {"", "- Language: English\n", false},
		"the profile says English":    {intent.LanguageEnglish, "- Language: Thai\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newChatFixture(t, nil)
			if tc.profile != "" {
				putLang(t, f.st, tc.profile)
			}
			if tc.userMD != "" {
				f.userMD(tc.userMD)
			}
			f.say("user", chatThai, chatThai)
			f.wantThai(tc.thai)
			if stored, err := f.st.Profile(context.Background()); err != nil || stored.Language != tc.profile {
				t.Errorf("the profile now says %q (%v)", stored.Language, err)
			}
		})
	}
}

// Only what the owner wrote counts.
func TestOwnerChatLanguage_CountsOnlyTheOwnersOwnMessages(t *testing.T) {
	f := newChatFixture(t, nil)
	f.say("user", chatEnglish)
	f.say("assistant", chatThai, "[proactive · warning · 01ARZ3NDEKTSV4RRFFQ69G5FAV]\n"+chatThai, chatThai)
	f.store.AddFullMessage(f.key, providers.Message{Role: "tool", ToolCallID: "t1", Content: chatThai})
	f.store.AddMessage("agent:main:telegram:group:-100", "user", chatThai)
	f.store.AddMessage("agent:main:telegram:direct:2002", "user", chatThai)
	f.store.AddMessage("agent:main:main", "user", chatThai) // scheduled jobs run here
	f.wantThai(false)
}

// A session that others write in says nothing about the owner.
func TestOwnerChatLanguage_ASharedSessionIsNotRead(t *testing.T) {
	f := newChatFixture(t, func(c *config.Config) { c.Session.DMScope = "main" })
	if f.key != "agent:main:main" {
		t.Fatalf("precondition: key = %q", f.key)
	}
	f.say("user", chatThai, chatThai, chatThai)
	f.wantThai(false)
}

// The conversation is read once per window whoever asks, and what was read last stays when
// the conversation is cleared or cannot be read.
func TestOwnerChatLanguage_IsCachedAndKeepsTheLastAnswer(t *testing.T) {
	logs := captureLogs(t)
	f := newChatFixture(t, nil)
	f.say("user", chatThai)
	f.wantThai(true)
	f.say("user", chatEnglish, chatEnglish, chatEnglish)
	f.pass(ownerLanguageTTL - time.Second)
	f.wantThai(true)
	f.pass(time.Second)
	f.wantThai(false)

	f.say("user", chatThai, chatThai, chatThai, chatThai)
	f.pass(ownerLanguageTTL)
	f.wantThai(true)
	f.store.SetHistory(f.key, nil)
	f.pass(ownerLanguageTTL)
	f.wantThai(true)

	// Make every read fail.
	metas, err := filepath.Glob(filepath.Join(agent.DefaultAgentWorkspace(f.d.Cfg), "sessions", "*direct_1001.meta.json"))
	if err != nil || len(metas) != 1 {
		t.Fatalf("metadata files = %v, %v", metas, err)
	}
	if err := os.WriteFile(metas[0], []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.AgentLoop.UserTexts(f.key); err == nil {
		t.Fatal("precondition: the read does not fail")
	}
	f.pass(ownerLanguageTTL)
	f.wantThai(true)
	if strings.Contains(logs.String(), chatThai) || strings.Contains(logs.String(), chatEnglish) {
		t.Error("a message of the owner was logged")
	}
}
