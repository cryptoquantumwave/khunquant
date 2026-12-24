package triggers

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Kinds of the crossing triggers.
const (
	KindPriceCross     = "price_cross"
	KindIndicatorCross = "indicator_cross"
)

// Directions of a crossing.
const (
	DirAbove = "above"
	DirBelow = "below"
)

const (
	// PriceCrossPollInterval is how often a price crossing asks the market source
	// for its symbol: the minute the legacy cron alerts polled at.
	PriceCrossPollInterval = time.Minute
	// priceMaxAge is how old the price a crossing is judged on may be: three polls.
	// A price older than this (a market source that is backing off, a pipeline that
	// was stalled) is not acted on.
	priceMaxAge = 3 * PriceCrossPollInterval
	// candleMaxAge is how old a candle_closed event may be, by its own stamp, when
	// the pipeline gets to it.
	candleMaxAge = 5 * time.Minute

	// MaxAlertMessageRunes bounds the text of an alert's own message, wherever it is
	// stored, carried or rendered.
	MaxAlertMessageRunes = 300

	defaultHysteresisPct  = 0.3
	maxHysteresisPct      = 50
	defaultRSIHysteresis  = 1.0
	defaultBandHysteresis = 0.3 // percent of the threshold, for sma and ema
	defaultCooldownMin    = 60
	maxCooldownMin        = 7 * 24 * 60
	maxAlertTokenLen      = 64
	maxAlertPeriod        = 499

	// unheardRetry is how long a one-shot alert that fired and was not heard (muted, say)
	// waits before it fires again on a value still over the line. Each try is a decision
	// on record, and a mute can last for days.
	unheardRetry = 10 * time.Minute
)

// CrossConfig is what the crossing kinds are given by the gateway.
type CrossConfig struct {
	// Language returns the language of the owner's messages: "th" for Thai, anything
	// else for English. It is read when a candidate is built, so it must be cheap
	// and must not do I/O; the gateway reads the owner's profile once and returns
	// what it read. Nil means English.
	Language func() string
	// Location returns the owner's time zone, for a message that names a moment. Read
	// like Language. Nil, or a nil result, means the clock's own zone.
	Location func() *time.Location
	// Stats receives the counters of what the kinds skipped. Nil counts nothing.
	Stats *CrossStats
}

// CrossStats counts what the crossing kinds did not act on, so that a silence has
// a number behind it. Counts only: no symbol, no price.
type CrossStats struct {
	// PriceStale counts ticks of the alert's own symbol that were older than the
	// price may be; PriceUntrusted those whose trust was below the exchange's;
	// PriceInvalid those that were not a positive finite number.
	PriceStale, PriceUntrusted, PriceInvalid atomic.Uint64
	// BarsTooFew counts closed bars on which an indicator could not be computed for
	// want of history; CandleStale and CandleUntrusted those older or less trusted
	// than allowed; IndicatorInvalid those whose result was not finite.
	BarsTooFew, CandleStale, CandleUntrusted, IndicatorInvalid atomic.Uint64
	// Fired counts candidates built, by the kinds together.
	Fired atomic.Uint64
}

// withStats gives a config that has no counters one of its own, so that the kinds
// never test for nil on the pipeline.
func (c CrossConfig) withStats() CrossConfig {
	if c.Stats == nil {
		c.Stats = &CrossStats{}
	}
	return c
}

// crossState is the part of a crossing the registry keeps between events.
//
// The machine, written down (value is a price, or an indicator's value on a closed
// bar; the target side is value >= threshold for "above" and <= for "below"; the
// retreat line is the threshold moved hysteresis away from the target side):
//
//	unknown  --first observation on the far side-------------> far, armed
//	unknown  --first observation on the target side----------> target, FIRE if
//	                                                            fire_if_already, else disarmed
//	                                                            (the message says "already")
//	any      --value at or past the retreat line while disarmed--> retreated (remembered)
//	disarmed --retreated AND cooldown elapsed since the last fire--> armed
//	armed    --value on the target side-------------------------> FIRE, disarmed
//	FIRE     records last_fired_ms; a one-shot alert becomes done and asks to be
//	         switched off (State.TurnOff), a recurring one waits for the re-arm.
//
// Re-arming needs BOTH the retreat and the cooldown, and the retreat is
// remembered: a price that went back past the line during the cooldown and is on
// the target side again when the cooldown ends fires then, once. A threshold or
// direction edit changes the spec's parameters, so the registry clears the state
// and the next fresh observation is a first one.
//
// A one-shot alert whose notice the owner never got (State.Unheard) stays armed on the target
// side. It fires again when unheardRetry has passed, and says "already"; or, once the value
// has been back on the far side, at the next crossing.
type crossState struct {
	Side        string `json:"side,omitempty"` // "above" | "below"; empty is unknown
	Armed       bool   `json:"armed,omitempty"`
	LastFiredMS int64  `json:"last_fired_ms,omitempty"`
	Retreated   bool   `json:"retreated,omitempty"`
	Done        bool   `json:"done,omitempty"`
	WaitMS      int64  `json:"wait_ms,omitempty"` // unheard: no fire before this while on the target side
}

// line is the geometry of one crossing.
type line struct {
	above         bool
	threshold     float64
	retreat       float64
	cooldown      time.Duration
	fireIfAlready bool
	oneShot       bool
}

func newLine(direction string, threshold, retreatDistance float64, cooldownMin int, fireIfAlready, recurring bool) line {
	l := line{
		above: direction == DirAbove, threshold: threshold,
		cooldown: time.Duration(cooldownMin) * time.Minute, fireIfAlready: fireIfAlready, oneShot: !recurring,
	}
	if l.above {
		l.retreat = threshold - retreatDistance
	} else {
		l.retreat = threshold + retreatDistance
	}
	return l
}

func (l line) onTarget(v float64) bool {
	if l.above {
		return v >= l.threshold
	}
	return v <= l.threshold
}

func (l line) inRetreat(v float64) bool {
	if l.above {
		return v <= l.retreat
	}
	return v >= l.retreat
}

// step advances st by one fresh observation and reports whether the alert fires.
// v must be finite. It is a pure function of its arguments.
func (l line) step(st *crossState, v float64, now time.Time) (fire bool) {
	if st.Done {
		return false
	}
	target := l.onTarget(v)
	side := DirBelow
	if (target && l.above) || (!target && !l.above) {
		side = DirAbove
	}
	first := st.Side == ""
	st.Side = side
	if target && now.UnixMilli() < st.WaitMS {
		return false
	}
	st.WaitMS = 0
	switch {
	case first && target:
		fire = l.fireIfAlready
		st.Armed = false
	case first:
		st.Armed = true
	default:
		if !st.Armed {
			if l.inRetreat(v) {
				st.Retreated = true
			}
			if st.Retreated && l.cooledDown(st, now) {
				st.Armed, st.Retreated = true, false
			}
		}
		fire = st.Armed && target
	}
	if fire {
		st.Armed, st.Retreated = false, false
		st.LastFiredMS = now.UnixMilli()
		st.Done = l.oneShot
	}
	return fire
}

func (l line) cooledDown(st *crossState, now time.Time) bool {
	return st.LastFiredMS == 0 || now.Sub(time.UnixMilli(st.LastFiredMS)) >= l.cooldown
}

// load reads a trigger's state; a state that does not decode is a fresh one.
func loadCross(st *State) crossState {
	var cs crossState
	if len(st.Raw) > 0 {
		if err := json.Unmarshal(st.Raw, &cs); err != nil {
			return crossState{}
		}
	}
	return cs
}

// save stores cs into st when it differs from what st holds. A one-shot alert that has
// fired asks to be switched off, or, if nobody hears of it, to go on as if armed.
func saveCross(st *State, cs crossState, fired, recurring bool, now time.Time) {
	raw, err := json.Marshal(cs)
	if err != nil {
		return
	}
	if string(raw) != string(st.Raw) {
		st.Raw, st.Dirty = raw, true
	}
	if fired && !recurring {
		st.TurnOff = true
		st.Unheard, _ = json.Marshal(crossState{Side: cs.Side, Armed: true, WaitMS: now.Add(unheardRetry).UnixMilli()})
	}
}

// ---- parameters ------------------------------------------------------------

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

var errAlertAccount = fmt.Errorf(
	"account must be at most %d bytes of letters, digits, single spaces, '_', '-', '.', '@', '+', '#', '(' or ')'", maxAlertTokenLen)

// validAlertAccount is the shape of an account name in an alert; empty means the
// default account.
func validAlertAccount(s string) bool {
	return s == "" || perception.ValidAccountName(s, maxAlertTokenLen)
}

// validAlertToken is the shape of a provider name or mandate ID in an alert:
// printable ASCII without separators that could forge a dedup key.
func validAlertToken(s string, allowEmpty bool) bool {
	if s == "" {
		return allowEmpty
	}
	if len(s) > maxAlertTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-', c == '.', c == '@':
		default:
			return false
		}
	}
	return true
}

// validAlertSymbol is a trading pair as exchanges write it ("BTC/USDT",
// "BTC/USDT:USDT", "BTC-USD"): letters, digits and '/', ':', '_', '-', '.'.
func validAlertSymbol(s string) bool {
	if s == "" || len(s) > maxAlertTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '/', c == ':', c == '_', c == '-', c == '.':
		default:
			return false
		}
	}
	return true
}

// validTimeframe accepts the candle sizes exchanges offer: 1-3 digits and one of
// m, h, d, w ("1m", "15m", "4h", "1d", "1w").
func validTimeframe(tf string) bool {
	if len(tf) < 2 || len(tf) > 4 {
		return false
	}
	n, err := strconv.Atoi(tf[:len(tf)-1])
	if err != nil || n <= 0 || n > 999 {
		return false
	}
	switch tf[len(tf)-1] {
	case 'm', 'h', 'd', 'w':
		return true
	}
	return false
}

// CleanAlertMessage makes an alert's own message safe to carry: it is outside text
// (the model wrote it from what a user said), so it is reduced to one line of
// printable characters, with no double quote to break a quotation, and cut at
// MaxAlertMessageRunes. It is Evidence and the candidate's Quote, never part of a
// title, a subject or a dedup key.
func CleanAlertMessage(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(min(len(s), 4*MaxAlertMessageRunes))
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			b.WriteRune(' ')
		case r == '"':
			b.WriteRune('\'')
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), !unicode.IsPrint(r):
			// dropped
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	if utf8.RuneCountInString(out) > MaxAlertMessageRunes {
		out = strings.TrimRight(string([]rune(out)[:MaxAlertMessageRunes-1]), " ") + "…"
	}
	return out
}

func cooldownOrDefault(m int) int {
	if m <= 0 {
		return defaultCooldownMin
	}
	return m
}

// ---- rendering --------------------------------------------------------------

// isThai says whether the configured language asks for Thai.
func (c CrossConfig) isThai() bool {
	if c.Language == nil {
		return false
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.Language())), "th")
}

// fmtNumber renders a price or an indicator value without an exponent and without
// trailing zeros: two decimals from 1,000 up, four from 1, eight below.
func fmtNumber(v float64) string {
	a := math.Abs(v)
	prec := 8
	switch {
	case a >= 1000:
		prec = 2
	case a >= 1:
		prec = 4
	}
	s := strconv.FormatFloat(v, 'f', prec, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "" || s == "-" || s == "-0" {
		return "0"
	}
	return s
}

// fmtThreshold renders the user's own threshold exactly as given.
func fmtThreshold(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// crossed says what is known of when a value went over its alert's line.
type crossed struct {
	// already: it was over before the alert, or this firing of it, had a chance to see it
	// go over. The message then claims no crossing.
	already bool
	// when is set for a bar that is not the newest: when the value went over, or, with
	// already, a time at which it was over.
	when string
}

// before reports whether the alert last saw the value on the target side, or has seen
// nothing yet: a firing on the next value over the line is then not a crossing.
func (l line) before(st crossState) bool {
	return st.Side == "" || (st.Side == DirAbove) == l.above
}

// crossTitle is what an alert says when it fires, as a sentence, English and Thai. The only
// parts that come from outside are the subject and the exchange's name, both of which
// passed validation (letters, digits and a few separators); the numbers are formatted here.
// The user's message is never in it. subject is the pair, or the indicator and its pair.
func crossTitle(thai bool, subject string, above bool, provider, threshold, now string, how crossed) string {
	where := providerName(provider)
	if thai {
		verb := "ลงต่ำกว่า"
		switch {
		case above && how.already:
			verb = "อยู่เหนือ"
		case above:
			verb = "ขึ้นทะลุ"
		case how.already:
			verb = "อยู่ต่ำกว่า"
		}
		line := subject + " " + verb + "ระดับ " + threshold + " ที่คุณตั้งไว้บน " + where
		switch {
		case how.when != "":
			return clipTitle(line + " เมื่อ " + how.when + " ตอนนี้อยู่ที่ " + now + " ครับ")
		case how.already:
			return clipTitle(line + " อยู่แล้วครับ ตอนนี้อยู่ที่ " + now)
		}
		return clipTitle(line + " แล้วครับ ตอนนี้อยู่ที่ " + now)
	}
	verb, side := "fell below", "below"
	if above {
		verb, side = "crossed above", "above"
	}
	switch {
	case how.already && how.when != "":
		verb = "was " + side
	case how.already:
		verb = "is already " + side
	case how.when == "":
		verb = "just " + verb
	}
	if how.when != "" {
		where += " at " + how.when
	}
	return clipTitle(subject + " " + verb + " your " + threshold + " line on " + where + " — it's at " + now + " now.")
}

func dedupWindow(cooldownMin int) time.Duration {
	// Below the cooldown, so that a re-fire the trigger allows is never swallowed by
	// attention as a repeat of the last one.
	w := time.Duration(cooldownOrDefault(cooldownMin)) * time.Minute / 2
	return max(w, time.Minute)
}

// crossNoteLabel says what the quoted text under an alert is: the note the alert was
// created with, not something measured when it fired. It is built here, in the Detail,
// and never inside the Quote, so that quoted text cannot imitate it.
func crossNoteLabel(thai bool) string {
	if thai {
		return "บันทึกของคุณ (ตั้งไว้ตอนสร้างการแจ้งเตือน):"
	}
	return "Your note (set with the alert):"
}

func crossCandidate(key, subject, title, detail, quote string, thai bool, evidence map[string]any, trust proactive.Trust,
	cooldownMin int, at time.Time) proactive.Candidate {
	if quote != "" {
		detail = strings.TrimSpace(detail + "\n" + crossNoteLabel(thai))
	}
	return proactive.Candidate{
		DedupKey:    key,
		Severity:    proactive.SeverityNotice,
		Salience:    0.5,
		Subject:     subject,
		Title:       title,
		Detail:      detail,
		Quote:       quote,
		Evidence:    evidence,
		Trust:       trust,
		Compose:     proactive.ComposeTemplate,
		DedupWindow: dedupWindow(cooldownMin),
		At:          at,
	}
}
