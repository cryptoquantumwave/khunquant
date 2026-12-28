package gateway

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/channels"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

// chatLog is what the chat was sent, across the channel managers of every generation.
// It stands in for MaixCam, the one adapter no other test of this package turns on.
var chatLog struct {
	sync.Mutex
	sent []bus.OutboundMessage
}

type loggedChannel struct{ *channels.BaseChannel }

func (c *loggedChannel) Start(context.Context) error { c.SetRunning(true); return nil }
func (c *loggedChannel) Stop(context.Context) error  { c.SetRunning(false); return nil }
func (c *loggedChannel) Send(_ context.Context, m bus.OutboundMessage) error {
	chatLog.Lock()
	defer chatLog.Unlock()
	chatLog.sent = append(chatLog.sent, m)
	return nil
}

func withLoggedChat(cognition bool) func(*config.Config) {
	return func(c *config.Config) {
		if cognition {
			withCognition(c)
			c.Proactive.Cognition.MaxConcurrentLLM = 2
		}
		c.Channels.MaixCam.Enabled = true
		c.Session.DMScope = "per-channel-peer"
	}
}

// heldModel answers only when answer is closed, or fails when the turn's context ends.
type heldModel struct{ called, answer chan struct{} }

func (m heldModel) Chat(
	ctx context.Context, _ []providers.Message, _ []providers.ToolDefinition, _ string, _ map[string]any,
) (*providers.LLMResponse, error) {
	m.called <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.answer:
		return &providers.LLMResponse{Content: "here is your answer"}, nil
	}
}

func (heldModel) GetDefaultModel() string { return "held" }

// chatFixture is a gateway with a running agent loop whose model calls hang.
func blockedChatFixture(t *testing.T, cognition bool) (*assemblyFixture, heldModel) {
	t.Helper()
	channels.RegisterFactory("maixcam", func(_ *config.Config, b *bus.MessageBus) (channels.Channel, error) {
		return &loggedChannel{channels.NewBaseChannel("maixcam", nil, b, nil)}, nil
	})
	chatLog.Lock()
	chatLog.sent = nil
	chatLog.Unlock()

	prevShare := cognitionDrainShare
	cognitionDrainShare = 300 // a 100ms drain window out of the 30s reload timeout
	t.Cleanup(func() { cognitionDrainShare = prevShare })

	model := heldModel{called: make(chan struct{}, 4), answer: make(chan struct{})}
	f := newAssemblyFixtureNoBuild(t, withLoggedChat(cognition))
	if err := f.al.ReloadProviderAndConfig(context.Background(), model, f.initial); err != nil {
		t.Fatal(err)
	}
	f.build(f.initial)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = f.al.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return f, model
}

func ask(t *testing.T, f *assemblyFixture, m heldModel, chat, text string) {
	t.Helper()
	if err := f.bus.PublishInbound(context.Background(), bus.InboundMessage{
		Channel: "maixcam", ChatID: chat, SenderID: chat, Content: text,
		Peer: bus.Peer{Kind: "direct", ID: chat},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-m.called:
	case <-time.After(10 * time.Second):
		t.Fatal("the model was never called")
	}
}

// sentTo waits for n messages and then a little longer, so that one too many is seen.
func sentTo(n int) []bus.OutboundMessage {
	read := func() []bus.OutboundMessage {
		chatLog.Lock()
		defer chatLog.Unlock()
		return append([]bus.OutboundMessage(nil), chatLog.sent...)
	}
	for deadline := time.Now().Add(10 * time.Second); len(read()) < n && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	return read()
}

func assertOneNoticeEach(t *testing.T, want map[string]string) {
	t.Helper()
	sent := sentTo(len(want))
	if len(sent) != len(want) {
		t.Fatalf("sent %d messages, want %d: %+v", len(sent), len(want), sent)
	}
	got := map[string]string{}
	for _, m := range sent {
		got[m.ChatID] = m.Content
	}
	for chat, part := range want {
		if !strings.Contains(got[chat], part) {
			t.Errorf("chat %s was told %q, want it to contain %q", chat, got[chat], part)
		}
	}
}

// Each person whose turn a reload cut is told once, in their own language, after the
// channels are back.
func TestReload_CutTurnsAreToldOnce(t *testing.T) {
	f, model := blockedChatFixture(t, true)
	ask(t, f, model, "41", "ช่วยดูพอร์ตให้หน่อย")
	ask(t, f, model, "42", "how is my portfolio today")

	f.duringReload = func() {
		if got := sentTo(0); len(got) != 0 {
			t.Errorf("sent while the channels were down: %+v", got)
		}
	}
	if err := f.reload(withLoggedChat(true)); err != nil {
		t.Fatal(err)
	}
	assertOneNoticeEach(t, map[string]string{"41": "มีการเปลี่ยนการตั้งค่า", "42": "settings were changed"})
}

func TestReload_CutTurnIsToldWhenTheReloadFails(t *testing.T) {
	f, model := blockedChatFixture(t, true)
	ask(t, f, model, "41", "how is my portfolio today")

	f.providerErr = errors.New("bad provider config")
	if err := f.reload(withLoggedChat(true)); err == nil {
		t.Fatal("reload with a failing provider must report an error")
	}
	assertOneNoticeEach(t, map[string]string{"41": "settings were changed"})
}

// /stop answers for the turns it ends, and a reload right after adds nothing.
func TestReload_StoppedTurnGetsNoNotice(t *testing.T) {
	f, model := blockedChatFixture(t, true)
	ask(t, f, model, "41", "how is my portfolio today")

	if n := f.al.CancelAllTurns("stop"); n != 1 {
		t.Fatalf("stopped %d turns, want 1", n)
	}
	if err := f.reload(withLoggedChat(true)); err != nil {
		t.Fatal(err)
	}
	if got := sentTo(0); len(got) != 0 {
		t.Errorf("a stopped turn was told about the reload: %+v", got)
	}
}

// Without cognition the turn runs on the gateway's own context, which a reload leaves
// alone: it finishes and its answer arrives, so there is nothing to tell.
func TestReload_WithoutCognitionTheTurnIsNotCut(t *testing.T) {
	f, model := blockedChatFixture(t, false)
	ask(t, f, model, "41", "how is my portfolio today")

	if err := f.reload(withLoggedChat(false)); err != nil {
		t.Fatal(err)
	}
	close(model.answer)
	assertOneNoticeEach(t, map[string]string{"41": "here is your answer"})
}

func TestShutdown_CutTurnGetsNoNotice(t *testing.T) {
	f, model := blockedChatFixture(t, true)
	ask(t, f, model, "41", "how is my portfolio today")

	stopServices(f.services, 30*time.Second)
	if got := sentTo(0); len(got) != 0 {
		t.Errorf("a shutdown sent: %+v", got)
	}
	// Nothing held for a reload that will not come either.
	if n := len(f.bus.OutboundChan()); n != 0 {
		t.Errorf("a shutdown queued %d messages", n)
	}
	f.services = nil
}
