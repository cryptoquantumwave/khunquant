package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

var (
	errNoCapacity = errors.New("antigravity API error (UNAVAILABLE): No capacity available for model gemini-x on the server")
	errUsageLimit = errors.New("codex API call: 429 Too Many Requests (usage_limit_reached: The usage limit has been reached)")
	errSlowModel  = errors.New("failed to send request: context deadline exceeded (Client.Timeout exceeded while awaiting headers)")
)

// waits records what a loop would have waited, without waiting.
type waits struct{ list []time.Duration }

func noWait(al *AgentLoop) *waits {
	w := &waits{}
	al.waitToRetry = func(ctx context.Context, d time.Duration) error {
		w.list = append(w.list, d)
		return ctx.Err()
	}
	return w
}

// failing answers call i with errs[i] when that is an error, else with then(i).
func failing(then func(call int) *providers.LLMResponse, errs ...error) *scriptProvider {
	return &scriptProvider{fn: func(_ context.Context, n int, _ []providers.Message, _ string) (*providers.LLMResponse, error) {
		if n < len(errs) && errs[n] != nil {
			return nil, errs[n]
		}
		return then(n), nil
	}}
}

func answers(text string) func(int) *providers.LLMResponse {
	return func(int) *providers.LLMResponse { return &providers.LLMResponse{Content: text} }
}

func ask(al *AgentLoop, ctx context.Context) (string, error) {
	return al.ProcessDirectWithChannel(ctx, "how is my portfolio?", "busy-session", "test", "chat", false)
}

func TestModelBusy_OnceAfterATool_IsAskedAgain(t *testing.T) {
	prov := failing(func(n int) *providers.LLMResponse {
		if n == 0 {
			r := callsResponse(providers.ToolCall{ID: "t1", Type: "function", Name: "get_ticker", Arguments: map[string]any{}})
			return &r
		}
		return &providers.LLMResponse{Content: "BTC is at 98,000."}
	}, nil, errNoCapacity)
	al := proactiveLoop(t, prov)
	w := noWait(al)
	runs := 0
	readTool(al, "get_ticker", func(context.Context) *tools.ToolResult { runs++; return tools.SilentResult("98000") })

	got, err := ask(al, context.Background())
	if err != nil || got != "BTC is at 98,000." {
		t.Fatalf("answer = %q, %v", got, err)
	}
	if runs != 1 {
		t.Errorf("the tool ran %d times, want 1", runs)
	}
	if n := prov.callCount(); n != 3 {
		t.Errorf("%d model calls, want 3", n)
	}
	if len(w.list) != 1 || w.list[0] < 2*time.Second || w.list[0] > 3*time.Second {
		t.Errorf("waits = %v, want one of 2s to 3s", w.list)
	}
	if !slices.EqualFunc(prov.msgs[1], prov.msgs[2], func(a, b providers.Message) bool { return a.Role == b.Role && a.Content == b.Content }) {
		t.Error("the second try did not carry the same messages")
	}
}

func TestModelBusy_ThreeTimes_IsSaidPlainly(t *testing.T) {
	prov := failing(answers("late"), errNoCapacity, errNoCapacity, errNoCapacity)
	al := proactiveLoop(t, prov)
	w := noWait(al)
	logs := filepath.Join(t.TempDir(), "log")
	if err := logger.EnableFileLogging(logs); err != nil {
		t.Fatal(err)
	}
	defer logger.DisableFileLogging()

	_, err := ask(al, context.Background())
	if err == nil {
		t.Fatal("no error")
	}
	logged := 0
	text, _ := os.ReadFile(logs)
	for line := range strings.Lines(string(text)) {
		if strings.Contains(line, `"warn"`) && strings.Contains(line, "trying again") && strings.Contains(line, `"overloaded"`) {
			logged++
		}
	}
	if logged != 2 {
		t.Errorf("%d warnings of a new try with its reason, want 2", logged)
	}
	if n := prov.callCount(); n != 3 {
		t.Errorf("%d model calls, want 3", n)
	}
	if len(w.list) != 2 || w.list[1] <= w.list[0] {
		t.Errorf("waits = %v, want two that grow", w.list)
	}
	if text := providers.FriendlyError(err); text != "⚠️ The model is busy right now. Please try again in a moment." {
		t.Errorf("the owner reads %q", text)
	}
	if !strings.Contains(err.Error(), "after retries") {
		t.Errorf("err = %v, want it to say there were retries", err)
	}
}

func TestModelBusy_NotAskedAgain(t *testing.T) {
	for name, fail := range map[string]error{
		"usage limit":       errUsageLimit,
		"429, reset in 94h": errors.New("antigravity rate limit exceeded (status: 429): quota reached (reset in 94h48m42s)"),
		"429, reset unsaid": errors.New("API request failed:\n  Status: 429\n  Body: too many requests"),
		"busy for long":     errors.New("API request failed:\n  Status: 503 (retry after 120s)\n  Body: later"),
		"auth":              errors.New("authentication failed (401): check your API key"),
		"billing":           errors.New("API request failed:\n  Status: 402\n  Body: insufficient credits"),
		"format":            errors.New("bad request (400): invalid request format"),
		"unknown":           errors.New("provider unavailable"),
	} {
		t.Run(name, func(t *testing.T) {
			prov := failing(answers("late"), fail)
			al := proactiveLoop(t, prov)
			w := noWait(al)
			_, err := ask(al, context.Background())
			if err == nil || prov.callCount() != 1 || len(w.list) != 0 {
				t.Fatalf("err = %v, %d calls, waits %v; want one failed call and no wait", err, prov.callCount(), w.list)
			}
			if strings.Contains(err.Error(), "after retries") {
				t.Errorf("err = %v, but there were none", err)
			}
		})
	}
}

func TestModelBusy_CancelledDuringTheWait_EndsAtOnce(t *testing.T) {
	for name, fail := range map[string]error{"busy": errNoCapacity, "timeout": errSlowModel} {
		t.Run(name, func(t *testing.T) {
			prov := failing(answers("late"), fail)
			al := proactiveLoop(t, prov)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			wait := al.waitToRetry
			al.waitToRetry = func(ctx context.Context, d time.Duration) error {
				time.AfterFunc(10*time.Millisecond, cancel)
				return wait(ctx, d)
			}
			start := time.Now()
			_, err := ask(al, ctx)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want the cancellation", err)
			}
			if d := time.Since(start); d > time.Second {
				t.Errorf("the turn ended after %s", d)
			}
			if n := prov.callCount(); n != 1 {
				t.Errorf("%d model calls, want 1", n)
			}
		})
	}
}

func TestModelBusy_NoTryThatCannotFitTheDeadline(t *testing.T) {
	for name, fail := range map[string]error{"busy": errNoCapacity, "timeout": errSlowModel} {
		t.Run(name, func(t *testing.T) {
			prov := failing(answers("late"), fail)
			al := proactiveLoop(t, prov)
			w := noWait(al)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			if _, err := ask(al, ctx); err == nil || prov.callCount() != 1 || len(w.list) != 0 {
				t.Fatalf("err = %v, %d calls, waits %v; want one failed call and no wait", err, prov.callCount(), w.list)
			}
		})
	}
}

func TestModelBusy_TimeoutsAreRepeatedAsBefore(t *testing.T) {
	prov := failing(answers("fine"), errSlowModel, errSlowModel)
	al := proactiveLoop(t, prov)
	w := noWait(al)
	if got, err := ask(al, context.Background()); err != nil || got != "fine" {
		t.Fatalf("answer = %q, %v", got, err)
	}
	if len(w.list) != 2 || w.list[0] < 5*time.Second || w.list[1] < 10*time.Second {
		t.Errorf("waits = %v, want 5s and 10s or a little more", w.list)
	}
}

func TestModelBusy_SeveralCandidates(t *testing.T) {
	const a, b = "model-a", "model-b"
	for name, tc := range map[string]struct {
		fail  map[string][]error // by model, one per call; after them the model answers
		calls []string
		waits int
	}{
		"the other one answers":      {map[string][]error{a: {errNoCapacity}}, []string{a, b}, 0},
		"both busy once":             {map[string][]error{a: {errNoCapacity}, b: {errNoCapacity}}, []string{a, b, a}, 1},
		"both busy twice":            {map[string][]error{a: {errNoCapacity, errNoCapacity}, b: {errNoCapacity, errNoCapacity}}, []string{a, b, a, b, a}, 2},
		"one busy, one out of quota": {map[string][]error{a: {errNoCapacity, errNoCapacity}, b: {errUsageLimit, errUsageLimit}}, []string{a, b, a, a}, 2},
	} {
		// In the second row both models are of one provider, which has one cooldown.
		for _, other := range []string{"openrouter/", "openai/"} {
			if other == "openai/" && name == "one busy, one out of quota" {
				continue // the spent quota is the provider's, so its other model waits too
			}
			t.Run(name+" "+other, func(t *testing.T) {
				seen := map[string]int{}
				prov := &scriptProvider{fn: func(_ context.Context, _ int, _ []providers.Message, model string) (*providers.LLMResponse, error) {
					n := seen[model]
					seen[model]++
					if errs := tc.fail[model]; n < len(errs) {
						return nil, errs[n]
					}
					return &providers.LLMResponse{Content: "fine"}, nil
				}}
				al := proactiveLoop(t, prov, func(c *config.Config) {
					c.Agents.Defaults.Model = "openai/" + a
					c.Agents.Defaults.ModelFallbacks = []string{other + b}
				})
				w := noWait(al)
				if got, err := ask(al, context.Background()); err != nil || got != "fine" {
					t.Fatalf("answer = %q, %v (calls %v)", got, err, prov.models)
				}
				if !slices.Equal(prov.models, tc.calls) {
					t.Errorf("calls = %v, want %v", prov.models, tc.calls)
				}
				if len(w.list) != tc.waits {
					t.Errorf("waits = %v, want %d", w.list, tc.waits)
				}
			})
		}
	}
}

// A voice turn has a finished message standing by, so it gives up at once; the turn that
// explains an alert and the background check have the time to ask again.
func TestModelBusy_ProactiveTurns(t *testing.T) {
	for name, tc := range map[string]struct {
		req   ProactiveTurnRequest
		calls int
	}{
		"voice":   {ProactiveTurnRequest{Kind: proactive.TurnProactive, Voice: true, Deadline: 20 * time.Second}, 1},
		"compose": {ProactiveTurnRequest{Kind: proactive.TurnProactive, Deadline: time.Minute}, 2},
		"sweep":   {ProactiveTurnRequest{Kind: proactive.TurnHeartbeatLegacy, Sweep: true, Deadline: time.Minute}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			answer := respondResponse(map[string]any{"decision": "silent"})
			prov := failing(func(int) *providers.LLMResponse { return &answer }, errNoCapacity)
			al := proactiveLoop(t, prov)
			onScheduler(t, al, cogCfg(1))
			noWait(al)
			tc.req.Prompt = "look"
			if tc.req.Kind == proactive.TurnProactive {
				tc.req.Candidates = []proactive.Candidate{cand("c1", proactive.SeverityNotice, false)}
			}
			_, err := al.RunProactiveTurn(context.Background(), tc.req)
			if n := prov.callCount(); n != tc.calls {
				t.Errorf("%d model calls, want %d (err %v)", n, tc.calls, err)
			}
			if (err != nil) != (tc.calls == 1) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// A background check that waits to ask again holds the model, so it stands down when a
// message is waiting to be written, as it does between two calls.
func TestModelBusy_SweepYieldsInsteadOfWaiting(t *testing.T) {
	r := newSweepRig(t, 1)
	r.prov.on(sweepToken, func(ctx context.Context, _ int, _ []providers.Message) (*providers.LLMResponse, error) {
		r.firstSweepCall.fire()
		<-r.releaseFirst.fired()
		return nil, errNoCapacity
	})
	w := noWait(r.al)
	sweep := r.runSweep()
	r.firstSweepCall.wait(t, "the sweep's first model call")
	compose := r.runCompose(30 * time.Second)
	waitUntil(t, "the compose job to queue", func() bool { return queuedAt(r.sched, "proactive") == 1 })
	r.releaseFirst.fire()

	if c := receive(t, "the compose turn", compose); c.err != nil {
		t.Errorf("compose turn: %v", c.err)
	}
	if s := receive(t, "the sweep", sweep); !errors.Is(s.err, proactive.ErrTurnYielded) {
		t.Errorf("sweep err = %v, want ErrTurnYielded", s.err)
	}
	if n := r.prov.callCount(sweepToken); n != 1 || len(w.list) != 0 {
		t.Errorf("%d sweep calls, waits %v; want one call and no wait", n, w.list)
	}
}

// The owner who sends /stop has the answer of /stop; the turn it ended says nothing.
func TestModelBusy_StoppedDuringTheWait_SaysNothing(t *testing.T) {
	prov := failing(answers("late"), errNoCapacity)
	al := proactiveLoop(t, prov)
	wait := al.waitToRetry
	al.waitToRetry = func(ctx context.Context, d time.Duration) error {
		if n := al.CancelAllTurns("/stop"); n != 1 {
			t.Errorf("/stop ended %d turns, want 1", n)
		}
		return wait(ctx, d)
	}
	start := time.Now()
	if err := al.handleInbound(context.Background(), dmFrom("424242", "how is my portfolio?")); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the cancellation", err)
	}
	if d := time.Since(start); d > time.Second || prov.callCount() != 1 {
		t.Errorf("ended after %s and %d calls", d, prov.callCount())
	}
	select {
	case msg := <-al.bus.OutboundChan():
		t.Errorf("the owner reads %q", msg.Content)
	default:
	}
}
