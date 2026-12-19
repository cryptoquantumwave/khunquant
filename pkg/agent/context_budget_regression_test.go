package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// The defect these tests guard: with the shipped defaults (max_tokens 32768,
// window 4x that), the full tool set and the default workspace, the context
// estimate counted a conversation of ~15 messages as over the window on every
// turn, and the loop dropped half the history each time ("[Emergency
// compression dropped N oldest messages]"), leaving a reply like "ตกลง"
// without the proposal it answers.
//
// Measured on the owner's request (Gemma 4 26B tokenizer, 77 tools, default
// workspace): system prompt 45.8k tokens, tool definitions 16.8k through the
// chat template. The old estimate said 66.3k + 24.0k; the calibrated one says
// about 52k + 20k.

// fullToolLoop is a loop over the default workspace with every tool enabled
// and the shipped agent defaults (no max_tokens, no context_window set), the
// owner's setup.
func fullToolLoop(t *testing.T, prov providers.LLMProvider, fixtures ...budgetFixture) *AgentLoop {
	t.Helper()
	all := append([]budgetFixture{{config: enableEveryTool}}, fixtures...)
	al, _ := defaultWorkspaceLoopWith(t, prov, all...)
	return al
}

// longMessages builds n alternating user/assistant messages of about size
// characters each, ending on an assistant message when n is even.
func longMessages(n, size int, label string) []providers.Message {
	out := make([]providers.Message, 0, n)
	for i := range n {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		body := fmt.Sprintf("%s %d: ", label, i)
		for len(body) < size {
			body += "ราคา BTC วันนี้ผันผวน price moved on the order book; "
		}
		out = append(out, providers.Message{Role: role, Content: body})
	}
	return out
}

func toolDefsFor(agent *AgentInstance) []providers.ToolDefinition {
	return agent.Tools.ToProviderDefsFor(tools.WithToolContext(context.Background(), "web", "chat"))
}

func TestEffectiveDefaults_NothingSet(t *testing.T) {
	// The owner's config sets neither max_tokens nor context_window. Loaded
	// from a file, it must resolve to the shipped default of 32768 output
	// tokens, and so a 131072 window: the brief's 8192 is only the fallback for
	// a config that never went through DefaultConfig.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"agents":{"defaults":{"model":"char-model"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KHUNQUANT_HOME", t.TempDir())
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	maxTokens, window := resolveContextSizing(&cfg.Agents.Defaults, nil)
	if maxTokens != 32768 || window != 131072 {
		t.Fatalf("effective max_tokens/context_window = %d/%d, want 32768/131072", maxTokens, window)
	}
}

// The measured breakdown, as a regression guard. It asserts properties, not
// exact counts (a workspace file edit moves them).
func TestContextBudget_MeasuredBreakdown(t *testing.T) {
	al := fullToolLoop(t, script(providers.LLMResponse{Content: "ok"}))
	agent := al.GetRegistry().GetDefaultAgent()
	if agent.MaxTokens != 32768 || agent.ContextWindow != 131072 {
		t.Fatalf("agent defaults = %d/%d, want 32768/131072", agent.MaxTokens, agent.ContextWindow)
	}
	defs := toolDefsFor(agent)
	if len(defs) < 60 {
		t.Fatalf("only %d tool definitions with everything enabled", len(defs))
	}

	history := longMessages(15, 600, "turn")
	messages := agent.ContextBuilder.BuildMessagesWithOptions(
		history, "", "ตกลง", nil, "web", "chat", BuildOptions{Mode: PromptFull})
	b := measureContextBudget(agent.ContextWindow, messages, defs, agent.MaxTokens)
	t.Logf("tools=%d system=%d tools_tokens=%d history=%d reserve=%d used=%d window=%d room=%d",
		len(defs), b.System, b.Tools, b.History, b.Reserve, b.Used(), b.Window, b.HistoryRoom())

	if b.Reserve != agent.MaxTokens {
		t.Errorf("reserve = %d, want the requested max_tokens %d (counted once)", b.Reserve, agent.MaxTokens)
	}
	if b.Over() {
		t.Errorf("a 15-message session with the full tool set is over a %d window: %+v", b.Window, b)
	}
	// What the history may use must stay a meaningful share of the window.
	if b.HistoryRoom() < 15000 {
		t.Errorf("only %d tokens left for history beside the prompt and tools; the estimate is inflated again: %+v",
			b.HistoryRoom(), b)
	}
	// Guard the calibration: the real counts for this request (Gemma tokenizer)
	// were 45.8k system and 16.8k tools; an estimate far above them is the bug.
	if got := b.System + b.Tools; got > 80000 {
		t.Errorf("system+tools estimated at %d tokens; real is ~62k, calibration drifted", got)
	}
}

// Real token counts of fixed strings from the Gemma 4 tokenizer (the owner's
// model) against which the estimate was calibrated. The estimate must not be
// below the real count (it errs conservative) nor above twice it.
func TestEstimateTextTokens_CalibratedToRealTokenizer(t *testing.T) {
	cases := []struct {
		name string
		text string
		real int
	}{
		{"english", "Please check my Bitkub and Binance portfolio and tell me which assets are above their target allocation. If needed, propose a rebalance that moves no more than 5 percent of total value.", 38},
		{"thai chat", "สวัสดีครับ วันนี้ช่วยตรวจสอบพอร์ตของฉันที่ Bitkub และ Binance หน่อย แล้วบอกด้วยว่าสินทรัพย์ไหนมีสัดส่วนเกินเป้าหมายที่ตั้งไว้ ถ้าจำเป็นให้เสนอแผนปรับสมดุลพอร์ตแบบไม่เกิน 5 เปอร์เซ็นต์ของมูลค่ารวม", 59},
		{"thai proposal", "ฉันเสนอให้ซื้อ BTC มูลค่า 1,000 บาท ที่ราคาตลาด ผ่าน Bitkub ค่าธรรมเนียมประมาณ 2.5 บาท ยืนยันไหมครับ? ตอบ ตกลง เพื่อดำเนินการ หรือ ยกเลิก เพื่อหยุด คำสั่งนี้จะหมดอายุใน 10 นาทีเพื่อความปลอดภัยของคุณ", 64},
		{"thai long", "ตลาดคริปโตวันนี้ผันผวนสูงหลังจากข้อมูลเงินเฟ้อของสหรัฐออกมาสูงกว่าที่คาด ทำให้นักลงทุนบางส่วนเทขายสินทรัพย์เสี่ยงและย้ายไปถือเงินสดหรือพันธบัตรระยะสั้น อัตราการระดมทุนของสัญญาถาวรบน OKX และ Binance ปรับตัวลดลงเป็นลบในบางคู่เหรียญ ซึ่งบ่งชี้ว่าฝั่งขายมีน้ำหนักมากขึ้น อย่างไรก็ตามปริมาณการซื้อขายในตลาดสปอตยังอยู่ในระดับปานกลาง และเงินทุนไหลเข้าสู่ ETF ของ Bitcoin ยังเป็นบวกในช่วงสามวันที่ผ่านมา", 132},
		{"json args", `{"exchange":"bitkub","symbol":"BTC/THB","side":"buy","type":"market","amount":0.00025,"account":"main"}`, 35},
		{"chinese", "请帮我检查一下我在币安和欧易上的投资组合，并告诉我哪些资产超过了目标配置比例。", 25},
	}
	for _, c := range cases {
		got := estimateMessageTokens(providers.Message{Role: "user", Content: c.text}) - 5 // less the fixed per-message overhead
		if got < c.real*9/10 || got > c.real*2 {
			t.Errorf("%s: estimated %d tokens, real %d (want within 0.9x..2x)", c.name, got, c.real)
		}
	}
}

func TestShortSessionFullToolSet_NotCompressed(t *testing.T) {
	prov := script(providers.LLMResponse{Content: "ok"})
	logs := captureLogs(t)
	al := fullToolLoop(t, prov)
	agent := al.GetRegistry().GetDefaultAgent()

	// 15 messages of ~4000 bytes: heavy enough that the old estimate
	// (flat 2.5 chars/token) put the request over 131072 and halved it.
	const key = "agent:main:web-chat-short"
	history := longMessages(15, 4000, "msg")
	agent.Sessions.SetHistory(key, history)

	if _, err := al.ProcessDirectWithChannel(context.Background(), "ตกลง", key, "web", "chat", false); err != nil {
		t.Fatal(err)
	}

	if s := agent.Sessions.GetSummary(key); strings.Contains(s, "Emergency compression") {
		t.Errorf("a 15-message session was compressed: summary %q", s)
	}
	first := prov.msgs[0]
	var sent []string
	for _, m := range first {
		sent = append(sent, m.Content)
	}
	for i, h := range history {
		found := false
		for _, c := range sent {
			if c == h.Content {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("history message %d never reached the model", i)
		}
	}
	if strings.Contains(logs.String(), "Proactive compression") || strings.Contains(logs.String(), "Forced compression") {
		t.Errorf("compression ran on a short session:\n%s", logs.String())
	}
}

func TestContextBudgetLogLine_OncePerTurn(t *testing.T) {
	prov := script(providers.LLMResponse{Content: "ok"})
	logs := captureLogs(t)
	al := fullToolLoop(t, prov)
	agent := al.GetRegistry().GetDefaultAgent()
	agent.Sessions.SetHistory("agent:main:log-line", longMessages(6, 300, "m"))

	if _, err := al.ProcessDirectWithChannel(context.Background(), "hello", "agent:main:log-line", "web", "chat", false); err != nil {
		t.Fatal(err)
	}

	var lines []string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "Context budget") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("got %d context budget lines for one turn, want 1:\n%s", len(lines), logs.String())
	}
	line := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(lines[0], "")
	for _, field := range []string{"system=", "tools=", "history=", "reserve=", "window=", "used=", "over="} {
		if !strings.Contains(line, field) {
			t.Errorf("log line lacks %q: %s", field, line)
		}
	}
	if !strings.Contains(line, "reserve=32768") || !strings.Contains(line, "window=131072") {
		t.Errorf("log line has the wrong reserve or window: %s", line)
	}
}

// A session that really exceeds the window loses its oldest Turns, as few as
// needed, and keeps the proposal the next message confirms.
func TestProactiveTrim_KeepsProposalWhenWindowReallyExceeded(t *testing.T) {
	prov := script(providers.LLMResponse{Content: "ok"})
	logs := captureLogs(t)
	al := fullToolLoop(t, prov)
	agent := al.GetRegistry().GetDefaultAgent()

	const key = "agent:main:web-chat-long"
	history := longMessages(30, 6000, "old") // ~30 messages of ~2k tokens: over the room beside prompt and tools
	// The last exchange is a proposal, with a tool call pair before the question.
	history = append(history,
		providers.Message{Role: "user", Content: "ช่วยซื้อ BTC 1000 บาท"},
		providers.Message{Role: "assistant", ToolCalls: []providers.ToolCall{{
			ID: "call_1", Type: "function", Name: "get_ticker",
			Function: &providers.FunctionCall{Name: "get_ticker", Arguments: `{"symbol":"BTC/THB"}`},
		}}},
		providers.Message{Role: "tool", ToolCallID: "call_1", Content: `{"last":3500000}`},
		providers.Message{Role: "assistant", Content: "PROPOSAL: ซื้อ BTC 1000 บาท ที่ 3,500,000 ยืนยันไหม?"},
	)
	agent.Sessions.SetHistory(key, history)

	if _, err := al.ProcessDirectWithChannel(context.Background(), "ตกลง", key, "web", "chat", false); err != nil {
		t.Fatal(err)
	}

	got := prov.msgs[0]
	var haveProposal, haveToolPair, haveUser, haveReply bool
	for _, m := range got {
		switch {
		case strings.HasPrefix(m.Content, "PROPOSAL:"):
			haveProposal = true
		case m.Role == "tool" && m.ToolCallID == "call_1":
			haveToolPair = true
		case m.Content == "ช่วยซื้อ BTC 1000 บาท":
			haveUser = true
		case m.Role == "user" && m.Content == "ตกลง":
			haveReply = true
		}
	}
	if !haveProposal || !haveToolPair || !haveUser || !haveReply {
		t.Fatalf("proposal turn lost: proposal=%v toolpair=%v user=%v reply=%v (messages sent: %d)\n%s",
			haveProposal, haveToolPair, haveUser, haveReply, len(got), logs.String())
	}
	if len(got) >= len(history)+2 {
		t.Errorf("nothing was trimmed from a history over the window: sent %d of %d", len(got), len(history))
	}
	// One cumulative note, not a pile of them.
	if n := strings.Count(agent.Sessions.GetSummary(key), "Emergency compression"); n != 1 {
		t.Errorf("summary has %d trim notes, want 1: %q", n, agent.Sessions.GetSummary(key))
	}
	// The trim kept what fits and no more: far more than the protected two turns.
	if len(got) < 12 {
		t.Errorf("trim dropped far more than it needed: only %d messages sent", len(got))
	}
	// The log says what happened, in numbers.
	if !strings.Contains(logs.String(), "dropped_msgs=") {
		t.Errorf("the budget line does not say messages were dropped:\n%s", logs.String())
	}
}

// A model_list entry's own context_window is honoured: the same session is
// trimmed under the default 131072 window and left alone under 262144.
func TestPerModelContextWindow_Honoured(t *testing.T) {
	run := func(t *testing.T, window int) (sent, historyLen int) {
		t.Helper()
		prov := script(providers.LLMResponse{Content: "ok"})
		al := fullToolLoop(t, prov, budgetFixture{config: func(c *config.Config) {
			c.ModelList = append(c.ModelList, config.ModelConfig{
				ModelName: "char-model", Model: "openai/gpt-4o", APIKey: *config.NewSecureString("k"),
				ContextWindow: window,
			})
		}})
		agent := al.GetRegistry().GetDefaultAgent()
		if window > 0 && agent.ContextWindow != window {
			t.Fatalf("agent window = %d, want the model's %d", agent.ContextWindow, window)
		}
		history := longMessages(24, 6000, "m")
		agent.Sessions.SetHistory("agent:main:pm", history)
		if _, err := al.ProcessDirectWithChannel(context.Background(), "hi", "agent:main:pm", "web", "chat", false); err != nil {
			t.Fatal(err)
		}
		return len(prov.msgs[0]), len(history)
	}
	sentDefault, n := run(t, 0)
	sentBig, _ := run(t, 262144)
	if sentBig < n+2 {
		t.Errorf("with context_window 262144 the session was trimmed: sent %d of %d+system+user", sentBig, n)
	}
	if sentDefault >= sentBig {
		t.Errorf("the default window did not trim (sent %d) while the large one sent %d", sentDefault, sentBig)
	}
}

func TestResolveContextSizing(t *testing.T) {
	cases := []struct {
		name         string
		defaults     config.AgentDefaults
		mc           *config.ModelConfig
		wantMax, win int
	}{
		{"fallback", config.AgentDefaults{}, nil, 8192, 4 * 8192},
		{"defaults", config.AgentDefaults{MaxTokens: 1000, ContextWindow: 9000}, nil, 1000, 9000},
		{"window derived from max_tokens", config.AgentDefaults{MaxTokens: 1000}, nil, 1000, 4000},
		{"model wins", config.AgentDefaults{MaxTokens: 1000, ContextWindow: 9000},
			&config.ModelConfig{MaxTokens: 2000, ContextWindow: 262144}, 2000, 262144},
		{"model window only", config.AgentDefaults{MaxTokens: 1000, ContextWindow: 9000},
			&config.ModelConfig{ContextWindow: 50000}, 1000, 50000},
		{"model max_tokens only re-derives nothing", config.AgentDefaults{MaxTokens: 1000, ContextWindow: 9000},
			&config.ModelConfig{MaxTokens: 3000}, 3000, 9000},
	}
	for _, c := range cases {
		gotMax, gotWin := resolveContextSizing(&c.defaults, c.mc)
		if gotMax != c.wantMax || gotWin != c.win {
			t.Errorf("%s: got %d/%d, want %d/%d", c.name, gotMax, gotWin, c.wantMax, c.win)
		}
	}
}

func TestModelConfig_ContextFieldsRoundTripJSON(t *testing.T) {
	var mc config.ModelConfig
	if err := json.Unmarshal([]byte(`{"model_name":"m","model":"mlx_lm/x","context_window":262144,"max_tokens":8192}`), &mc); err != nil {
		t.Fatal(err)
	}
	if mc.ContextWindow != 262144 || mc.MaxTokens != 8192 {
		t.Fatalf("got %+v", mc)
	}
}

func sessionAgent(t *testing.T) (*AgentInstance, func()) {
	t.Helper()
	al, _, _, _, cleanup := newTestAgentLoop(t)
	return al.registry.GetDefaultAgent(), cleanup
}

func turn(u, a string) []providers.Message {
	return []providers.Message{{Role: "user", Content: u}, {Role: "assistant", Content: a}}
}

func TestTrimSessionHistory_CarriesTheQuestionAcrossTheCut(t *testing.T) {
	agent, cleanup := sessionAgent(t)
	defer cleanup()
	var h []providers.Message
	h = append(h, turn("t0", "a0")...)
	h = append(h, turn("t1", "a1")...)
	h = append(h, turn("buy BTC?", "PROPOSAL: buy 1000 THB of BTC. Confirm?")...)
	h = append(h, turn("ตกลง", "done")...)
	h = append(h, turn("t4", "a4")...)
	agent.Sessions.SetHistory("carry", h)

	// A room that fits the last two Turns exactly: the cut falls between
	// the proposal (end of one Turn) and the reply (start of the next).
	room := 0
	for _, m := range h[6:] {
		room += estimateMessageTokens(m)
	}
	trimSessionHistory(agent, "carry", true, room)

	got := agent.Sessions.GetHistory("carry")
	if len(got) == 0 || got[0].Content != "PROPOSAL: buy 1000 THB of BTC. Confirm?" {
		t.Fatalf("the question was not carried across the cut: first kept = %q", got[0].Content)
	}
	if got[1].Content != "ตกลง" {
		t.Fatalf("the reply must follow its question: %+v", got)
	}
	// Context building opens such a conversation with the placeholder user turn.
	built := agent.ContextBuilder.BuildMessagesWithOptions(got, "", "next", nil, "web", "c", BuildOptions{Mode: PromptFull})
	if built[1].Role != "user" || built[1].Content != providers.ConversationStartPlaceholder {
		t.Errorf("a carried assistant message must not lead the request: %+v", built[1])
	}
}

func TestTrimSessionHistory_KeepsNewestTurnsAndToolPairs(t *testing.T) {
	agent, cleanup := sessionAgent(t)
	defer cleanup()
	pending := []providers.Message{
		{Role: "user", Content: "close it"},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "c9", Type: "function", Name: "x",
			Function: &providers.FunctionCall{Name: "x", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "c9", Content: "result"},
	}
	var h []providers.Message
	for i := range 8 {
		h = append(h, turn(fmt.Sprintf("u%d", i), strings.Repeat("x", 4000))...)
	}
	h = append(h, pending...)
	agent.Sessions.SetHistory("pairs", h)

	// A room of zero: only the protected Turns may stay.
	dropped := trimSessionHistory(agent, "pairs", true, 0)
	got := agent.Sessions.GetHistory("pairs")
	if dropped == 0 {
		t.Fatal("nothing dropped")
	}
	last := got[len(got)-3:]
	if last[0].Content != "close it" || last[1].ToolCalls == nil || last[2].ToolCallID != "c9" {
		t.Fatalf("the newest turn and its tool pair must survive together: %+v", got)
	}
	// The last two Turns are protected: the Turn before the pending one stays.
	if got[0].Role == "assistant" {
		got = got[1:] // the carried message
	}
	if got[0].Content != "u7" {
		t.Errorf("the second-newest Turn was dropped: first kept = %q", got[0].Content)
	}
}

func TestTrimSessionHistory_HalvingKeepsProposalBeforeTheReply(t *testing.T) {
	agent, cleanup := sessionAgent(t)
	defer cleanup()
	var h []providers.Message
	for i := range 6 {
		h = append(h, turn(fmt.Sprintf("u%d", i), fmt.Sprintf("a%d", i))...)
	}
	h = append(h, turn("buy?", "PROPOSAL: buy. Confirm?")...)
	h = append(h, providers.Message{Role: "user", Content: "ตกลง"}) // the reply, already in the session
	agent.Sessions.SetHistory("halve", h)

	forceCompressSessionHistory(agent, "halve") // the provider-rejected path
	got := agent.Sessions.GetHistory("halve")
	var proposal, reply bool
	for _, m := range got {
		proposal = proposal || strings.HasPrefix(m.Content, "PROPOSAL:")
		reply = reply || m.Content == "ตกลง"
	}
	if !reply || !proposal {
		t.Fatalf("reply %v, proposal %v after halving: %+v", reply, proposal, got)
	}
}

func TestTrimSessionHistory_LastResortKeepsUserMessageAndItsQuestion(t *testing.T) {
	agent, cleanup := sessionAgent(t)
	defer cleanup()
	h := []providers.Message{
		{Role: "assistant", Content: "PROPOSAL: sell all? Confirm?"},
		{Role: "user", Content: "ตกลง"},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "z", Type: "function", Name: "x",
			Function: &providers.FunctionCall{Name: "x", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "z", Content: strings.Repeat("big ", 5000)},
	}
	agent.Sessions.SetHistory("lone", h)
	forceCompressSessionHistory(agent, "lone")
	got := agent.Sessions.GetHistory("lone")
	if len(got) != 2 || got[0].Content != "PROPOSAL: sell all? Confirm?" || got[1].Content != "ตกลง" {
		t.Fatalf("last resort must keep the reply with its question and nothing else: %+v", got)
	}
}

// optsProvider records the options of every Chat call.
type optsProvider struct {
	scriptProvider
	opts []map[string]any
}

func (p *optsProvider) Chat(
	ctx context.Context, messages []providers.Message, defs []providers.ToolDefinition,
	model string, opts map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	p.opts = append(p.opts, opts)
	p.mu.Unlock()
	return p.scriptProvider.Chat(ctx, messages, defs, model, opts)
}

// The reserve in the budget line is the max_tokens the provider is asked for,
// the per-model value included, counted once.
func TestContextBudget_ReserveIsWhatTheProviderIsAsked(t *testing.T) {
	prov := &optsProvider{scriptProvider: *script(providers.LLMResponse{Content: "ok"})}
	logs := captureLogs(t)
	al := fullToolLoop(t, prov, budgetFixture{config: func(c *config.Config) {
		c.ModelList = append(c.ModelList, config.ModelConfig{
			ModelName: "char-model", Model: "openai/gpt-4o", APIKey: *config.NewSecureString("k"),
			MaxTokens: 4096, ContextWindow: 65536,
		})
	}})
	if _, err := al.ProcessDirectWithChannel(context.Background(), "hi", "agent:main:reserve", "web", "chat", false); err != nil {
		t.Fatal(err)
	}
	if len(prov.opts) == 0 || prov.opts[0]["max_tokens"] != 4096 {
		t.Fatalf("provider was asked for %v, want 4096", prov.opts)
	}
	line := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(logs.String(), "")
	if !strings.Contains(line, "reserve=4096") || !strings.Contains(line, "window=65536") {
		t.Errorf("budget line does not carry the requested reserve and the model's window:\n%s", line)
	}
}

func TestSummaryWithTrimNote_Cumulative(t *testing.T) {
	s := summaryWithTrimNote("", 8)
	s = summaryWithTrimNote(s, 6)
	s = summaryWithTrimNote("real summary text\n\n"+s, 2)
	if strings.Count(s, "Emergency compression") != 1 || !strings.Contains(s, "dropped 16 oldest") ||
		!strings.HasPrefix(s, "real summary text") {
		t.Errorf("got %q", s)
	}
}
