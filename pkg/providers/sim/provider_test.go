package sim

import (
	"context"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
)

// lockForTest locks the process and undoes the lock, and any attached engine, after.
func lockForTest(t *testing.T) {
	t.Helper()
	sandbox.ResetLockForTest()
	t.Cleanup(sandbox.ResetLockForTest)
	if err := sandbox.Lock(sandbox.LockOptions{Token: "t-0123456789abcdef0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
}

func TestProviderWithoutEngineFails(t *testing.T) {
	lockForTest(t)
	attached.Store(nil)
	p, err := NewProvider(ModeScripted, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := p.Chat(context.Background(), nil, nil, "scripted", nil); err == nil || resp != nil {
		t.Fatalf("Chat before Attach = (%v, %v), want an error and no response", resp, err)
	}
	if p.Name() != "sim" || p.GetDefaultModel() != "sim/scripted" {
		t.Errorf("Name %q, default model %q", p.Name(), p.GetDefaultModel())
	}
}

func TestNewProviderRefusals(t *testing.T) {
	sandbox.ResetLockForTest()
	t.Cleanup(sandbox.ResetLockForTest)
	if _, err := NewProvider(ModeScripted, nil); err == nil {
		t.Error("NewProvider must fail on an unlocked process")
	}
	lockForTest(t)
	for _, mode := range []string{"", "record", "live", "SCRIPTED"} {
		if _, err := NewProvider(mode, nil); err == nil {
			t.Errorf("mode %q must not build", mode)
		}
	}
}

func TestAttachRules(t *testing.T) {
	sandbox.ResetLockForTest()
	t.Cleanup(sandbox.ResetLockForTest)
	attached.Store(nil)
	e := &Engine{}
	if err := Attach(e); err == nil {
		t.Fatal("Attach must refuse on an unlocked process")
	}
	lockForTest(t)
	if err := Attach(nil); err == nil {
		t.Error("Attach(nil) must fail")
	}
	if err := Attach(e); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Detach(e) })
	if err := Attach(&Engine{}); err == nil {
		t.Error("a second engine must be refused while one is attached")
	}
	Detach(&Engine{}) // not the attached one: no effect
	if attached.Load() != e {
		t.Fatal("Detach of another engine removed the attached one")
	}
	Detach(e)
	if err := Attach(&Engine{}); err != nil {
		t.Errorf("after Detach a new engine attaches: %v", err)
	}
}

// The scripted model passes for one that searches the web only while a rule answers the news
// search, and such a rule's citations come back as the API's citation data would.
func TestScriptedNewsSearch(t *testing.T) {
	sandbox.ResetLockForTest()
	t.Cleanup(sandbox.ResetLockForTest)
	lockForTest(t)
	attached.Store(nil)
	p, err := NewProvider(ModeScripted, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.HasNativeSearch() {
		t.Error("it can search with no engine attached")
	}
	e, _ := newTestEngine(t, Rule{ID: "parse", Match: Match{Complete: "news"}, Respond: Respond{Text: "{}"}})
	if err := Attach(e); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Detach(e) })
	if p.HasNativeSearch() {
		t.Error("it can search although no rule answers one")
	}
	if err := e.Put([]Rule{{ID: "s", Match: Match{Complete: "news_search", PromptContains: []string{"BTC news"}},
		Respond: Respond{Text: "found", Citations: []string{"https://a.example.com/1"}}}}, false, ""); err != nil {
		t.Fatal(err)
	}
	if !p.HasNativeSearch() {
		t.Error("it cannot search although a rule answers one")
	}
	r, err := p.Chat(t.Context(), user("BTC news"), nil, "m", map[string]any{OptionNativeSearch: true})
	if err != nil || len(r.Citations) != 1 || r.Citations[0] != "https://a.example.com/1" || len(r.NativeSearches) != 1 {
		t.Errorf("answer = %+v %v", r, err)
	}
	if p.SearchesApart() {
		t.Error("a script for the news source alone plays a model that searches in a call of its own")
	}
	if err := e.Put([]Rule{{ID: "w", Match: Match{Complete: "web_search"}, Respond: Respond{Text: "found"}}}, false, ""); err != nil {
		t.Fatal(err)
	}
	if !p.HasNativeSearch() || !p.SearchesApart() {
		t.Error("a rule for web_search does not play a model that searches in a call of its own")
	}
}
