package tools

// dca_oneshot.go: what the plan tools say and check for a plan with a total cap
// on its executions.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/adhocore/gronx"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/constants"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// dcaOneShotDays is how long a capped plan with a condition lasts when no end
// date is given.
const dcaOneShotDays = 30

const dcaCapMandateRefusal = "a plan with a total cap cannot have a mandate."

// dcaTotalCapArg reads guardrails.max_total_executions: a whole number from 1 to
// dca.MaxTotalExecLimit. set is false when the key is absent.
func dcaTotalCapArg(args map[string]any) (n int, set bool, msg string) {
	gr, _ := args["guardrails"].(map[string]any)
	raw, ok := gr["max_total_executions"]
	if !ok || raw == nil {
		return 0, false, ""
	}
	v, isNum := raw.(float64)
	if !isNum || math.IsNaN(v) || v != math.Trunc(v) || v < 1 || v > dca.MaxTotalExecLimit {
		return 0, true, fmt.Sprintf("guardrails.max_total_executions must be a whole number from 1 to %d", dca.MaxTotalExecLimit)
	}
	return int(v), true, ""
}

// dcaDerivedSchedule reports whether expr is a schedule derived from either
// timeframe rather than one somebody chose.
func dcaDerivedSchedule(expr string, timeframes ...string) bool {
	for _, tf := range timeframes {
		if c, err := dca.TimeframeToCron(tf); err == nil && c == expr {
			return true
		}
		if c, err := dca.TimeframeToCloseCron(tf); err == nil && c == expr {
			return true
		}
	}
	return false
}

// dcaSay picks the wording for the reader's language.
func dcaSay(th bool, en, thai string) string {
	if th {
		return thai
	}
	return en
}

// dcaCoarseWarning warns when the schedule looks less often than the candles
// close, so that a crossing between two checks goes unseen.
func dcaCoarseWarning(plan *dca.Plan, now time.Time, th bool) string {
	loc, err := time.LoadLocation(plan.Timezone)
	if err != nil {
		loc = time.UTC
	}
	bar := dca.TimeframeDuration(plan.Trigger.Timeframe)
	ref := now.In(loc)
	for range 200 {
		next, err := gronx.NextTickAfter(plan.FrequencyExpr, ref, false)
		if err != nil {
			return ""
		}
		// The first gap is from now to a tick, which is never more than one period.
		if next.Sub(ref) > bar {
			return fmt.Sprintf(dcaSay(th,
				"WARNING: the schedule '%s' (%s) checks less often than the %s candles close: a crossing between two checks is missed.",
				"คำเตือน: ตารางเวลา '%s' (%s) ตรวจห่างกว่าการปิดแท่ง %s การข้ามเส้นระหว่างการตรวจสองครั้งจะถูกพลาด"),
				plan.FrequencyExpr, plan.Timezone, plan.Trigger.Timeframe)
		}
		ref = next
	}
	return ""
}

func dcaExpiryText(end time.Time, defaulted, th bool) string {
	s := end.UTC().Format("2006-01-02 15:04 UTC")
	if defaulted {
		s += fmt.Sprintf(dcaSay(th, " (%d days from now, set because no end date was given)",
			" (%d วันนับจากนี้ ตั้งให้เพราะไม่ได้ระบุวันสิ้นสุด)"), dcaOneShotDays)
	}
	return s
}

// dcaConditionText is the trigger in words: the expression and what each name in
// it stands for.
func dcaConditionText(t *dca.Trigger, th bool) string {
	var names []string
	for _, ind := range t.Indicators {
		keys := make([]string, 0, len(ind.Params))
		for k := range ind.Params {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			if k == "period" && len(keys) == 1 {
				parts = append(parts, fmt.Sprint(ind.Params[k]))
				continue
			}
			parts = append(parts, fmt.Sprintf("%s=%v", k, ind.Params[k]))
		}
		name := ind.Alias + " = " + strings.ToUpper(ind.Kind)
		if len(parts) > 0 {
			name += "(" + strings.Join(parts, ", ") + ")"
		}
		names = append(names, name)
	}
	out := fmt.Sprintf(dcaSay(th, "%s on %s candles", "%s บนแท่ง %s"), t.Expression, t.Timeframe)
	if len(names) > 0 {
		out += dcaSay(th, ", where ", " โดย ") + strings.Join(names, ", ")
	}
	return out
}

func dcaNumber(v float64) string { return strconv.FormatFloat(math.Round(v*1e8)/1e8, 'f', -1, 64) }

// dcaOrderText names the order and what it is worth at the current price.
func dcaOrderText(ctx context.Context, cfg *config.Config, plan *dca.Plan, md broker.MarketDataProvider, th bool) string {
	base, quote, _ := strings.Cut(plan.Symbol, "/")
	amount := dcaNumber(plan.AmountPerOrder)
	unit := quote
	if plan.AmountUnit == "base" {
		unit = base
	}
	side := strings.ToUpper(plan.Side)
	if th {
		side = "ซื้อ"
		if plan.Side == "sell" {
			side = "ขาย"
		}
	}
	out := fmt.Sprintf(dcaSay(th, "%s %s %s of %s", "%s %s %s ของ %s"), side, amount, unit, plan.Symbol)
	price, qty, ok := dcaPriced(ctx, plan, md)
	if !ok {
		return out + dcaSay(th, " (no price available to value it)", " (ตอนนี้ตีมูลค่าไม่ได้ เพราะไม่มีราคา)")
	}
	about := dcaSay(th, "about", "ประมาณ")
	var worth string
	if plan.AmountUnit == "base" {
		worth = fmt.Sprintf("%s %.2f %s", about, qty*price, quote)
	} else {
		worth = fmt.Sprintf("%s %s %s", about, dcaNumber(qty), base)
	}
	worth += fmt.Sprintf(dcaSay(th, " at %s %s", " ที่ราคา %s %s"), dcaNumber(price), quote)
	if est, err := broker.EstimateNotionalUSDWithFallback(ctx, cfg, md, plan.Symbol, plan.Side, qty, nil); err == nil && est.USDKnown {
		worth += fmt.Sprintf(", %s %.2f USD", about, est.USD)
	}
	return out + fmt.Sprintf(dcaSay(th, " (worth now: %s)", " (มูลค่าตอนนี้: %s)"), worth)
}

// dcaPriced is the current price and the base quantity one order would be.
func dcaPriced(ctx context.Context, plan *dca.Plan, md broker.MarketDataProvider) (price, qty float64, ok bool) {
	if md == nil {
		return 0, 0, false
	}
	ticker, err := md.FetchTicker(ctx, plan.Symbol)
	if err != nil || ticker.Last == nil || !dcaPositiveFinite(*ticker.Last) {
		return 0, 0, false
	}
	price, qty = *ticker.Last, plan.AmountPerOrder
	if plan.AmountUnit != "base" {
		qty /= price
	}
	return price, qty, true
}

// dcaOrderBlockers is why execute_dca_order would refuse the plan's order as
// things are now, by the checks it makes itself. Other code words some of those
// refusals in English; th words them here. published leaves out the text of the
// exchange's own errors.
func dcaOrderBlockers(ctx context.Context, cfg *config.Config, plan *dca.Plan, md broker.MarketDataProvider,
	th, published bool,
) []string {
	var out []string
	if !cfg.Tools.IsToolEnabled(NameExecuteDCAOrder) {
		out = append(out, dcaSay(th, "the "+NameExecuteDCAOrder+" tool is turned off, so nothing can place this order",
			"เครื่องมือส่งคำสั่ง DCA ถูกปิดอยู่"))
	}
	if killEngaged() {
		out = append(out, dcaSay(th, "the kill switch is engaged (/stop): scheduled orders are refused until you send /resume",
			"สวิตช์หยุดฉุกเฉิน (/stop) เปิดอยู่ คำสั่งตามเวลาจะไม่ถูกส่งจนกว่าคุณจะส่ง /resume"))
	}
	if err := broker.CheckPermission(cfg, plan.Provider, plan.Account, config.ScopeTrade); err != nil {
		out = append(out, dcaSay(th, err.Error(), fmt.Sprintf("บัญชี %q บน %s ไม่มีสิทธิ์ซื้อขาย หรือไม่พบบัญชีนี้ในการตั้งค่า",
			orElse(plan.Account, "default"), plan.Provider)))
	}
	maxDCA, maxOrder := cfg.TradingRisk.MaxDCAAmountPerOrderUSD, cfg.TradingRisk.MaxOrderValueUSD
	if maxDCA <= 0 && maxOrder <= 0 {
		return out
	}
	unknown := func(err error) string {
		var caps []string
		if maxDCA > 0 {
			caps = append(caps, fmt.Sprintf("max_dca_amount_per_order_usd %.2f", maxDCA))
		}
		if maxOrder > 0 {
			caps = append(caps, fmt.Sprintf("max_order_value_usd %.2f", maxOrder))
		}
		if published {
			if errors.Is(err, broker.ErrNoUSDRate) {
				err = broker.ErrNoUSDRate
			} else {
				err = errors.New("no price")
			}
		}
		return dcaSay(th, unmeasurableDCAMessage(plan.Symbol, plan.Provider, err, maxDCA, maxOrder),
			"ตีมูลค่าเป็น USD ไม่ได้ จึงตรวจเพดานไม่ได้ ("+strings.Join(caps, ", ")+")")
	}
	_, qty, ok := dcaPriced(ctx, plan, md)
	if !ok {
		return append(out, unknown(errors.New("no price")))
	}
	est, err := broker.EstimateNotionalUSDWithFallback(ctx, cfg, md, plan.Symbol, plan.Side, qty, nil)
	if err != nil {
		return append(out, unknown(err))
	}
	const over = "มูลค่า %.2f USD เกินเพดาน %s %.2f USD"
	if maxDCA > 0 && est.USD > maxDCA {
		out = append(out, dcaSay(th,
			fmt.Sprintf("DCA order notional %.2f USD exceeds configured max_dca_amount_per_order_usd %.2f", est.USD, maxDCA),
			fmt.Sprintf(over, est.USD, "max_dca_amount_per_order_usd", maxDCA)))
	}
	if err := broker.CheckRiskNotional(cfg, est.USD); err != nil {
		out = append(out, dcaSay(th, err.Error(), fmt.Sprintf(over, est.USD, "max_order_value_usd", maxOrder)))
	}
	return out
}

// dcaPreviewOf is what a preview describes: the plan as it would be.
type dcaPreviewOf struct {
	plan *dca.Plan
	// done is how many executions of the cap are taken already.
	done int
	// derived: the schedule follows the candle closes; gridKnown: and the venue's
	// own candle times were read to derive it.
	derived, gridKnown bool
	defaultedEnd       bool
	// change is true for an update of an existing plan.
	change bool
	// limitRemoved: the update takes the per-period limit away.
	limitRemoved bool
}

// dcaPreviewText describes a plan that will trade by itself. published words it
// for the owner, who is sent it; otherwise it is the tool's own result. refused is
// why a confirm was not accepted, "" when none was sent.
func dcaPreviewText(ctx context.Context, cfg *config.Config, md broker.MarketDataProvider, in dcaPreviewOf,
	th, published bool, refused string,
) string {
	plan := in.plan
	account := orElse(plan.Account, "default")

	var b strings.Builder
	// line writes one line. Names and expressions are the model's text: nothing in
	// them may start a line of its own.
	line := func(format string, args ...any) {
		b.WriteString(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
				return ' '
			}
			if r == '`' && published {
				return '\''
			}
			return r
		}, fmt.Sprintf(format, args...)) + "\n")
	}
	gap := func() { b.WriteString("\n") }
	// field writes one "label: value" line, the English values aligned.
	field := func(en, thai, value string) {
		if th {
			line("  %s: %s", thai, value)
			return
		}
		line("  %-12s%s", en+":", value)
	}

	if in.change {
		line("%s", dcaSay(th, "PREVIEW - nothing has been changed yet.", "ตัวอย่างก่อนยืนยัน - ยังไม่ได้เปลี่ยนอะไร"))
	} else {
		line("%s", dcaSay(th, "PREVIEW - nothing has been created yet.", "ตัวอย่างก่อนยืนยัน - ยังไม่ได้สร้างอะไร"))
	}
	switch {
	case refused != "" && published:
		line("%s", dcaSay(th, "The confirmation was not accepted: there was no preview of this exact order from the last hour. This is it.",
			"ยังไม่รับการยืนยัน: ไม่มีตัวอย่างของคำสั่งนี้จากช่วงหนึ่งชั่วโมงที่ผ่านมา นี่คือตัวอย่าง"))
	case refused != "":
		line("confirm=true was not accepted: %s", refused)
	}
	gap()
	due := dcaSay(th, "when its condition is met", "เมื่อเงื่อนไขเป็นจริง")
	if plan.Trigger == nil {
		due = dcaSay(th, "at its scheduled times", "ตามตารางเวลา")
	}
	if cfg.TradingRisk.PaperTradingMode {
		line(dcaSay(th, "[paper] This plan places a market order without asking you again %s. Paper trading is on, so the order would only be simulated.",
			"[paper] แผนนี้จะส่งคำสั่งตลาด%s โดยไม่ถามคุณอีก ตอนนี้เปิดโหมดจำลองอยู่ คำสั่งจึงเป็นเพียงการจำลอง"), due)
	} else {
		line(dcaSay(th, "This plan places a REAL market order WITHOUT asking you again %s.",
			"แผนนี้จะส่งคำสั่งตลาดด้วยเงินจริง%s โดยไม่ถามคุณอีก"), due)
	}
	gap()
	if in.change {
		field("Plan", "แผน", fmt.Sprintf(dcaSay(th, "%d, as it would be after the change", "%d ตามที่จะเป็นหลังการเปลี่ยน"), plan.ID))
	}
	field("Name", "ชื่อ", plan.Name)
	field("Order", "คำสั่ง", dcaOrderText(ctx, cfg, plan, md, th))
	field("Venue", "ที่", fmt.Sprintf(dcaSay(th, "%s, account %q", "%s บัญชี %q"), plan.Provider, account))
	if plan.Trigger == nil {
		field("Condition", "เงื่อนไข", fmt.Sprintf(dcaSay(th, "none: it trades at every time of the schedule '%s' (%s)",
			"ไม่มี ซื้อขายทุกครั้งตามตารางเวลา '%s' (%s)"), plan.FrequencyExpr, plan.Timezone))
	} else {
		tf := plan.Trigger.Timeframe
		field("Condition", "เงื่อนไข", dcaConditionText(plan.Trigger, th))
		when := "ประมาณ 1 นาทีหลังแต่ละแท่งปิด"
		if !th {
			when = fmt.Sprintf("about 1 minute after each %s candle closes", tf)
		}
		switch {
		case in.derived && !in.gridKnown:
			when = fmt.Sprintf(dcaSay(th, "on the schedule '%s' (UTC): the exchange's candle times could not be read, so it may check later than a candle closes",
				"ตามตารางเวลา '%s' (UTC) อ่านเวลาแท่งของ exchange ไม่ได้ จึงอาจตรวจช้ากว่าเวลาที่แท่งปิด"), plan.FrequencyExpr)
		case !in.derived:
			when = fmt.Sprintf(dcaSay(th, "at the times of your schedule '%s' (%s)", "ตามตารางเวลาของคุณ '%s' (%s)"),
				plan.FrequencyExpr, plan.Timezone)
		}
		field("Judged", "ตรวจเมื่อ", fmt.Sprintf(dcaSay(th, "only on closed %s candles, %s. A move inside an open candle does not count.",
			"เฉพาะแท่ง %s ที่ปิดแล้ว %s การแกว่งภายในแท่งที่ยังไม่ปิดไม่นับ"), tf, when))
		field("Right now", "ตอนนี้", dcaConditionNow(ctx, plan, md, th, published))
	}
	times := fmt.Sprintf(dcaSay(th, "at most %d, then the plan turns itself off", "ไม่เกิน %d ครั้ง แล้วแผนจะปิดตัวเอง"), plan.MaxTotalExec)
	if in.done > 0 {
		times = fmt.Sprintf(dcaSay(th, "at most %d in all, %d done, then the plan turns itself off",
			"รวมไม่เกิน %d ครั้ง ทำไปแล้ว %d ครั้ง แล้วแผนจะปิดตัวเอง"), plan.MaxTotalExec, in.done)
	}
	field("Times", "จำนวนครั้ง", times)
	if plan.MaxExecPerPeriod > 0 && plan.ExecPeriod != "" {
		per := plan.ExecPeriod
		if th {
			per = orElse(map[string]string{"hour": "ชั่วโมง", "day": "วัน", "week": "สัปดาห์"}[per], per)
		}
		field("Limit", "เพดานต่อช่วง", fmt.Sprintf(dcaSay(th, "at most %d per %s", "ไม่เกิน %d ครั้งต่อ%s"), plan.MaxExecPerPeriod, per))
	} else if in.limitRemoved {
		field("Limit", "เพดานต่อช่วง", dcaSay(th, "none per period any more", "ไม่มีเพดานต่อช่วงแล้ว"))
	}
	expires := dcaSay(th, "never", "ไม่มีวันหมดอายุ")
	if plan.EndDate != nil {
		expires = dcaExpiryText(*plan.EndDate, in.defaultedEnd, th)
	}
	field("Expires", "หมดอายุ", expires)
	// The job sends nothing without both, so only a full target can be elsewhere.
	if to, id := plan.NotifyChannel, plan.NotifyChatID; to != "" && id != "" && (to != ToolChannel(ctx) || id != ToolChatID(ctx)) {
		gap()
		line(dcaSay(th, "WARNING: Results to: %s chat %s - results go to another chat, not this one.",
			"คำเตือน: ส่งผลไปที่: %s แชท %s - ผลการซื้อขายจะถูกส่งไปแชทอื่น ไม่ใช่แชทนี้"), to, id)
	}
	for _, why := range dcaOrderBlockers(ctx, cfg, plan, md, th, published) {
		gap()
		line(dcaSay(th, "WARNING: as things are now this order would be refused: %s", "คำเตือน: ตามสภาพตอนนี้คำสั่งนี้จะถูกปฏิเสธ: %s"), why)
	}
	if plan.Trigger != nil {
		if w := dcaCoarseWarning(plan, dcaNow(), th); w != "" {
			gap()
			line("%s", w)
		}
	}
	if !published {
		gap()
	}
	// A published preview is a code block: a chat that reads markdown would take
	// "_" or "*" in a condition or a schedule as markup and show something else.
	body := strings.TrimSuffix(b.String(), "\n")
	switch {
	case !published:
		tool := NameCreateDCAPlan
		if in.change {
			tool = NameUpdateDCAPlan
		}
		line("The owner must agree first; then call %s again with the same arguments and confirm=true.", tool)
	case in.change:
		line("%s", dcaSay(th, "Reply yes to apply it, or tell me what to change.",
			"ตอบว่า ตกลง เพื่อใช้การเปลี่ยนแปลงนี้ หรือบอกสิ่งที่อยากแก้"))
	default:
		line("%s", dcaSay(th, "Reply yes to create it, or tell me what to change.",
			"ตอบว่า ตกลง เพื่อสร้างแผนนี้ หรือบอกสิ่งที่อยากแก้"))
	}
	if published {
		footer := strings.TrimPrefix(b.String(), body+"\n")
		return "```\n" + body + "\n```\n" + strings.TrimSuffix(footer, "\n")
	}
	return b.String()
}

// dcaConditionNow says what the condition says on the newest closed candle.
func dcaConditionNow(ctx context.Context, plan *dca.Plan, md broker.MarketDataProvider, th, published bool) string {
	if md == nil {
		return dcaSay(th, "could not be checked: no market data", "ตรวจไม่ได้ ไม่มีข้อมูลตลาด")
	}
	j, err := dca.EvaluatePlanTrigger(ctx, plan, md, dcaNow())
	if err != nil {
		// What the owner is sent carries none of the exchange's own text.
		why := err.Error()
		if published {
			why = "the exchange's candles could not be read"
		}
		return dcaSay(th, "could not be checked: "+why, "ตรวจไม่ได้ อ่านแท่งเทียนจาก exchange ไม่สำเร็จ")
	}
	if !j.Judged {
		return dcaSay(th, "not judged: there is no closed candle recent enough", "ยังไม่ตัดสิน ไม่มีแท่งที่ปิดแล้วที่ใหม่พอ")
	}
	var values []string
	for _, ind := range plan.Trigger.Indicators {
		if v, ok := j.Snapshot.Env[ind.Alias].(float64); ok {
			values = append(values, fmt.Sprintf("%s=%.2f", ind.Alias, v))
		}
	}
	if c, ok := j.Snapshot.Env["close"].(float64); ok {
		values = append(values, "close="+dcaNumber(c))
	}
	at := fmt.Sprintf(dcaSay(th, "(candle closed %s: %s)", "(แท่งปิดเวลา %s: %s)"),
		j.BarEnd.UTC().Format("15:04 UTC"), strings.Join(values, ", "))
	if j.Met {
		return fmt.Sprintf(dcaSay(th, "ALREADY TRUE %s. The order is placed at the first check after you confirm.",
			"เป็นจริงแล้ว %s คำสั่งจะถูกส่งในการตรวจครั้งแรกหลังคุณยืนยัน"), at)
	}
	return dcaSay(th, "NOT true ", "ยังไม่จริง ") + at
}

// dcaTotalText is "1 of 1 done" for a capped plan, with any run that did not
// finish; "" for a plan with no total cap.
func dcaTotalText(ctx context.Context, store *dca.Store, p *dca.Plan) string {
	if p.MaxTotalExec == 0 {
		return ""
	}
	out := fmt.Sprintf("%d of %d done", p.Done, p.MaxTotalExec)
	if left, err := store.UnfinishedClaims(ctx, p.ID, false); err == nil && len(left) > 0 {
		out += fmt.Sprintf(" (%d run(s) did not finish: check the exchange's orders)", len(left))
	}
	return out
}

// dcaPreviewLife is how long a preview can be confirmed.
const dcaPreviewLife = time.Hour

// dcaPreviews are the previews this process has shown and nobody has confirmed.
var dcaPreviews = struct {
	sync.Mutex
	m map[string]dcaShown
}{m: map[string]dcaShown{}}

type dcaShown struct {
	at   time.Time
	turn string
	text string
}

// dcaPreviewKey identifies one order as shown to one sender in one chat. planID
// is 0 for a plan still to be created; schedule, timezone and endDate are the
// arguments as given.
func dcaPreviewKey(ctx context.Context, plan *dca.Plan, schedule map[string]any, endDate string) string {
	cron, _ := schedule["cron"].(string)
	tz, _ := schedule["timezone"].(string)
	key, err := json.Marshal([]any{
		canonicalSender(ctx), ToolChannel(ctx), ToolChatID(ctx),
		plan.ID, plan.Provider, plan.Account, plan.Symbol, plan.Side, plan.AmountPerOrder, plan.AmountUnit,
		plan.Trigger, cron, tz, plan.MaxTotalExec, endDate,
		plan.NotifyChannel, plan.NotifyChatID, plan.MaxExecPerPeriod, plan.ExecPeriod,
	})
	if err != nil {
		return "" // never confirmable
	}
	return string(key)
}

// dcaConfirm takes the preview a confirm agrees to. It returns "" when there is
// one, and otherwise why the confirm is not accepted. The preview must be of this
// order, at most an hour old, and from an earlier turn: a model cannot agree with
// itself within the turn it asked in.
func dcaConfirm(ctx context.Context, key string) string {
	dcaPreviews.Lock()
	defer dcaPreviews.Unlock()
	shown, ok := dcaPreviews.m[key]
	switch {
	case key == "" || !ok || dcaNow().Sub(shown.at) > dcaPreviewLife:
		return "there is no preview of this exact order from the last hour. This is it."
	case shown.turn != "" && shown.turn == TurnID(ctx):
		return "the preview was made in this same turn, so the owner has not answered it. Wait for their answer."
	}
	delete(dcaPreviews.m, key)
	return ""
}

// PreviewPublisher puts a message on the bus to a chat.
type PreviewPublisher interface {
	PublishOutbound(ctx context.Context, msg bus.OutboundMessage) error
}

// dcaPreviewSender sends previews to the chat a request came from. The zero value
// sends nothing: the tool's result is then how the preview is shown.
type dcaPreviewSender struct {
	pub  PreviewPublisher
	thai func() bool
}

// WithPreview makes the tool send its preview to the requester's chat itself, in
// the owner's language (thai, nil for English).
func (t *CreateDCAPlanTool) WithPreview(pub PreviewPublisher, thai func() bool) *CreateDCAPlanTool {
	t.preview = dcaPreviewSender{pub, thai}
	return t
}

// WithPreview is CreateDCAPlanTool.WithPreview for changes to a plan.
func (t *UpdateDCAPlanTool) WithPreview(pub PreviewPublisher, thai func() bool) *UpdateDCAPlanTool {
	t.preview = dcaPreviewSender{pub, thai}
	return t
}

const dcaPreviewPublishTimeout = 5 * time.Second

// dcaPublishing serializes look-publish-record, so that two calls at once send one
// preview. Wording a preview reads the exchange and stays outside it.
var dcaPublishing sync.Mutex

// ask returns what a call that needs the owner's agreement answers with, or nil
// when the call's confirm gives that agreement. render words the preview.
func (s dcaPreviewSender) ask(ctx context.Context, key string, confirm bool, tool string,
	render func(th, published bool, refused string) string,
) *ToolResult {
	channel, chatID := ToolChannel(ctx), ToolChatID(ctx)
	// The local console and internal turns have no chat to send to.
	send := s.pub != nil && channel != "" && chatID != "" && !constants.IsInternalChannel(channel)
	refused := ""
	if confirm {
		if refused = dcaConfirm(ctx, key); refused == "" {
			return nil
		}
	}
	if !send {
		text := render(false, false, refused)
		dcaShow(ctx, key, text)
		return UserResult(text)
	}

	done := "created"
	if tool == NameUpdateDCAPlan {
		done = "changed"
	}
	result := func(how, text string) *ToolResult {
		if refused != "" {
			how += " confirm=true was not accepted: " + refused
		}
		return SilentResult(fmt.Sprintf("%s Do not repeat or summarise its figures; only ask whether they agree. "+
			"Nothing has been %s yet. If they agree, call %s again with the same arguments and confirm=true.\n\n"+
			"--- the preview, as sent ---\n%s", how, done, tool, text))
	}
	if shown, waiting := dcaWaiting(key); waiting {
		return result("The owner already has this preview in this chat.", shown.text)
	}
	text := render(s.thai != nil && s.thai(), true, refused)
	dcaPublishing.Lock()
	defer dcaPublishing.Unlock()
	// Another call may have sent it while this one was being worded.
	if shown, waiting := dcaWaiting(key); waiting {
		return result("The owner already has this preview in this chat.", shown.text)
	}
	pctx, cancel := context.WithTimeout(ctx, dcaPreviewPublishTimeout)
	defer cancel()
	if err := s.pub.PublishOutbound(pctx, bus.OutboundMessage{Channel: channel, ChatID: chatID, Content: text}); err != nil {
		logger.WarnCF("dca", "Could not send a plan preview", map[string]any{"channel": channel, "error": err.Error()})
		return ErrorResult(fmt.Sprintf("The preview could not be shown to the owner, so there is nothing to confirm. "+
			"Nothing has been %s. Call %s again without confirm to retry.", done, tool))
	}
	dcaShow(ctx, key, text)
	return result("The system has sent the owner the preview below, in this chat.", text)
}

// dcaWaiting is the preview of this order shown and not yet confirmed, if one is.
func dcaWaiting(key string) (dcaShown, bool) {
	dcaPreviews.Lock()
	defer dcaPreviews.Unlock()
	shown, ok := dcaPreviews.m[key]
	return shown, ok && dcaNow().Sub(shown.at) <= dcaPreviewLife
}

// dcaShow records that a preview was shown: sent to the chat, or, where nothing is
// sent, returned as the tool's result for the model to relay. One already waiting from an earlier turn stays as
// it is, so that previewing again does not restart the wait for a later turn.
func dcaShow(ctx context.Context, key, text string) {
	dcaPreviews.Lock()
	defer dcaPreviews.Unlock()
	now := dcaNow()
	for k, v := range dcaPreviews.m {
		if now.Sub(v.at) > dcaPreviewLife {
			delete(dcaPreviews.m, k)
		}
	}
	if _, waiting := dcaPreviews.m[key]; !waiting && key != "" {
		dcaPreviews.m[key] = dcaShown{at: now, turn: TurnID(ctx), text: text}
	}
}
