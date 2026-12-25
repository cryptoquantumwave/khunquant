package dca

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// The messages about a plan, as whoever writes them gets them (pkg/wording). The Text is the
// one of messages.go and not_placed.go and goes out whole whoever writes. The Facts are what
// the agent is told: one line of ids, numbers and the closed phrases of this package. Left out
// are the name of the plan and an exchange's or an error's own words, which are not the
// program's, order ids, which look like codes, and what the owner is to do or to type.

// Forms of the words that have to be in a message, in both languages (wording.Message.Say).
var (
	sayPaper   = []string{"paper", "simulated", "simulation", "simulate", "จำลอง"}
	sayOpen    = []string{"not finished", "unfinished", "open", "pending", "waiting", "not complete", "incomplete", "not done", "isn't finished", "isn't done", "not fully", "partly", "partially", "ยังไม่", "รอ", "ค้าง", "บางส่วน"}
	sayUnknown = []string{"unknown", "unclear", "not known", "not know", "don't know", "can't tell", "cannot tell", "not sure", "couldn't tell", "may have", "might have", "ไม่รู้", "ไม่ทราบ", "ไม่แน่", "ไม่ชัด", "อาจ"}
	sayOff     = []string{"off", "stopped", "disabled", "ปิด", "หยุด"}
	sayNot     = []string{"not", "no", "nothing", "never", "isn't", "wasn't", "didn't", "couldn't", "can't", "cannot", "unable", "failed", "ไม่", "ล้มเหลว"}
	sayStopped = []string{"not running", "isn't running", "not run", "stopped", "ไม่ทำงาน", "ไม่ได้ทำงาน", "ไม่ได้รัน", "หยุด"}
)

// plainNumber is v as fg writes it, without an exponent: the figures of the words are compared
// with it.
func plainNumber(v float64) string {
	v, _ = strconv.ParseFloat(fg(v), 64)
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// about is a message about plan id with its text and facts. names are the symbols and
// providers in the facts: with one that is no plain name there are no facts, and code writes.
func about(planID int64, text string, names []string, facts ...string) wording.Message {
	m := wording.Message{Kind: wording.DCA, Text: text, Whole: true, Per: fmt.Sprintf("plan %d", planID)}
	for _, n := range names {
		if !wording.PlainName(n) {
			return m
		}
	}
	m.Facts = strings.Join(facts, " · ")
	return m
}

func planFact(th, paper bool, planID int64) string {
	return pickText(th, "DCA plan ", "แผน DCA ") + strconv.FormatInt(planID, 10) + map[bool]string{true: pickText(th, " (paper, simulated)", " (จำลอง)")}[paper]
}

func orderFact(th bool, side, symbol string) string {
	if th {
		return sideThai(side) + " " + symbol
	}
	return side + " " + symbol
}

// amountFact is "0.00012 BTC (BTC/THB) at 1673500 THB".
func amountFact(th bool, qty, price float64, symbol string) string {
	base, quote, _ := strings.Cut(symbol, "/")
	quote, _, _ = strings.Cut(quote, ":")
	return strings.TrimSpace(fmt.Sprintf(pickText(th, "%s %s (%s) at %s %s", "%s %s (%s) ที่ %s %s"), plainNumber(qty), base, symbol, plainNumber(price), quote))
}

// ReceiptMessage tells the owner what a scheduled run of a plan did.
func ReceiptMessage(th bool, p *Plan, r PendingReceipt) wording.Message {
	facts := []string{planFact(th, r.Paper, p.ID)}
	outcome, say := proactive.OutcomeOpen, sayUnknown
	switch {
	case r.Paper:
		outcome, say = "", sayPaper
		facts = append(facts, pickText(th, "simulated ", "จำลองการ")+orderFact(th, r.Side, "")+amountFact(th, r.Qty, r.Price, r.Symbol),
			pickText(th, "no order was sent", "ไม่มีคำสั่งถูกส่งจริง"))
	case r.Kind == "filled":
		outcome, say = proactive.OutcomeDone, nil
		done := pickText(th, "bought ", "ซื้อแล้ว ")
		if r.Side == "sell" {
			done = pickText(th, "sold ", "ขายแล้ว ")
		}
		facts = append(facts, done+amountFact(th, r.Qty, r.Price, r.Symbol))
	case r.Kind == "pending":
		say = sayOpen
		base, _, _ := strings.Cut(r.Symbol, "/")
		facts = append(facts, orderFact(th, r.Side, r.Symbol), pickText(th, "the order is placed but not finished", "ส่งคำสั่งแล้วแต่ยังไม่เสร็จ"),
			fmt.Sprintf(pickText(th, "%s %s filled so far", "จับคู่แล้ว %s %s"), plainNumber(r.Qty), base),
			pickText(th, "it is not cancelled automatically", "ระบบจะไม่ยกเลิกคำสั่งเอง"))
	default:
		facts = append(facts, orderFact(th, r.Side, r.Symbol),
			pickText(th, "the outcome of the order is not known and it may have filled", "ไม่รู้ผลของคำสั่ง อาจจับคู่ไปแล้วก็ได้"),
			pickText(th, "it is not sent again", "ระบบจะไม่ส่งซ้ำ"))
	}
	if r.Execution > 0 {
		facts = append(facts, fmt.Sprintf(pickText(th, "run %d of %d", "ครั้งที่ %d จาก %d"), r.Execution, p.MaxTotalExec))
		if left := max(p.MaxTotalExec-r.Execution, 0); left > 0 {
			facts = append(facts, fmt.Sprintf(pickText(th, "%d left", "เหลืออีก %d ครั้ง"), left))
		} else {
			facts = append(facts, pickText(th, "the plan is finished and is off now", "แผนครบแล้วและปิดแล้ว"))
		}
	}
	if !r.Late.IsZero() {
		facts = append(facts, pickText(th, "from an earlier run", "เป็นผลของรอบก่อนหน้า"))
	}
	m := about(p.ID, ReceiptText(th, p, r), []string{r.Symbol}, facts...)
	m.Side, m.Outcome = r.Side, outcome
	if say != nil {
		m.Say = [][]string{say}
	}
	// Nothing else holds an order that could not be recorded.
	m.AtOnce = r.Unrecorded
	return m
}

// OffMessage tells the owner that refused orders turned a plan off.
func OffMessage(th, paper bool, p *Plan) wording.Message {
	m := about(p.ID, OffAfterFailuresText(th, paper, p), []string{p.Symbol}, planFact(th, paper, p.ID), orderFact(th, p.Side, p.Symbol),
		fmt.Sprintf(pickText(th, "the plan turned itself off after %d failed attempts in a row", "แผนปิดตัวเองแล้ว หลังส่งคำสั่งไม่สำเร็จติดกัน %d ครั้ง"), FailedAttemptsLimit),
		pickText(th, "last reason: ", "สาเหตุล่าสุด: ")+refusalFact(p.OffNotice, th),
		pickText(th, "nothing more is placed", "จะไม่มีการส่งคำสั่งอีก"))
	m.Side, m.Outcome, m.Say = p.Side, proactive.OutcomeOpen, [][]string{sayOff}
	return m
}

// RunNotFinishedMessage tells the owner that a run took an execution and never recorded what
// happened.
func RunNotFinishedMessage(th, paper bool, p *Plan) wording.Message {
	m := about(p.ID, RunNotFinishedText(th, paper, p), []string{p.Symbol}, planFact(th, paper, p.ID), orderFact(th, p.Side, p.Symbol),
		pickText(th, "a run did not finish", "รอบหนึ่งทำงานไม่จบ"),
		pickText(th, "it is not known whether its order was sent", "ไม่รู้ว่าคำสั่งถูกส่งไปแล้วหรือไม่"),
		fmt.Sprintf(pickText(th, "it counts as used, %d of %d", "นับว่าใช้ไปแล้ว %d จาก %d"), p.Done, p.MaxTotalExec))
	m.Side, m.Outcome, m.Say = p.Side, proactive.OutcomeOpen, [][]string{sayUnknown}
	return m
}

// refusalFact is RefusalText without the code at its end.
func refusalFact(code string, th bool) string {
	why, _, _ := strings.Cut(RefusalText(code, th), " (")
	return why
}

// NotPlacedMessage tells the owner that a run of the plan was due and placed no order.
func NotPlacedMessage(th, paper bool, p *Plan, code string) wording.Message {
	why := refusalFact(code, th)
	if w, ok := notPlacedWhy[code]; ok {
		why = w.in(th)
	}
	due := pickText(th, "it was due", "ถึงรอบแล้ว")
	if p.Trigger != nil {
		due = pickText(th, "its condition was met", "เงื่อนไขเป็นจริงแล้ว")
	}
	m := noOrder(th, paper, p, NotPlacedText(th, paper, p, code), nil, due, why)
	if code == nothingFilled { // there was an order
		m.Facts = strings.Replace(m.Facts, noOrderFact(th), pickText(th, "nothing was traded", "ไม่มีการซื้อขายเกิดขึ้น"), 1)
		m.Outcome, m.Say = proactive.OutcomeOpen, [][]string{sayNot}
	}
	return m
}

func noOrderFact(th bool) string {
	return pickText(th, "no order was placed", "ไม่มีคำสั่งซื้อขายเกิดขึ้น")
}

// noOrder is a message about a plan that is on and placed no order: what came before that, and
// why.
func noOrder(th, paper bool, p *Plan, text string, names []string, before string, why ...string) wording.Message {
	facts := append([]string{planFact(th, paper, p.ID), orderFact(th, p.Side, p.Symbol), before, noOrderFact(th)}, why...)
	m := about(p.ID, text, append(names, p.Symbol), append(facts, pickText(th, "the plan stays on", "แผนยังเปิดอยู่"))...)
	m.Side, m.Outcome = p.Side, proactive.OutcomeNone
	return m
}

// ConditionUnreadableMessage tells the owner that the plan's stored condition cannot be read.
func ConditionUnreadableMessage(th, paper bool, p *Plan) wording.Message {
	return noOrder(th, paper, p, ConditionUnreadableText(th, paper, p), nil,
		pickText(th, "its stored condition cannot be read", "อ่านเงื่อนไขที่บันทึกไว้ไม่ได้"),
		pickText(th, "this does not pass by itself", "เรื่องนี้จะไม่หายเอง"))
}

// NotCheckedMessage tells the owner that the plan's condition could not be checked since a time.
func NotCheckedMessage(th, paper, account bool, p *Plan, since time.Time) wording.Message {
	names, why := []string{p.ConditionSymbol(), p.Provider}, fmt.Sprintf(pickText(th, "the candles of %s on %s could not be read", "อ่านแท่งเทียนของ %s บน %s ไม่ได้"), p.ConditionSymbol(), p.Provider)
	if account {
		names, why = nil, notPlacedWhy[NoAccount].in(th)
	}
	return noOrder(th, paper, p, NotCheckedText(th, paper, account, p, since), names,
		pickText(th, "its condition could not be checked for a while", "ตรวจเงื่อนไขไม่ได้มาระยะหนึ่ง"), why)
}

// NoNewCandlesMessage tells the owner that the condition's market has had no new candle since a time.
func NoNewCandlesMessage(th, paper bool, p *Plan, last time.Time) wording.Message {
	return noOrder(th, paper, p, NoNewCandlesText(th, paper, p, last), []string{p.ConditionSymbol(), p.Provider},
		fmt.Sprintf(pickText(th, "there is no new candle of %s on %s", "ไม่มีแท่งเทียนใหม่ของ %s บน %s"), p.ConditionSymbol(), p.Provider),
		pickText(th, "its condition is not checked", "จึงไม่ได้ตรวจเงื่อนไข"))
}

// NotLinkedMessage tells the owner that a plan does not run because its schedule is another
// job's. Its text has the name a person gave the plan.
func NotLinkedMessage(planID int64, planName string) wording.Message {
	m := about(planID, fmt.Sprintf("DCA plan %d (%s) is not running: its schedule is not linked to the plan. "+
		"Ask me to update the plan's schedule (the same schedule is fine) to re-link it.", planID, planName), nil,
		planFact(false, false, planID), "it is not running", "its schedule is not linked to it", "the owner can ask the assistant to update the schedule")
	m.Outside = []wording.Field{{Text: planName}}
	m.Outcome, m.Say = proactive.OutcomeOpen, [][]string{sayStopped}
	return m
}

// noticeMessage is the notice of a mandated run's end for the agent, without its Text. The
// reason of the run is left out: it can hold the text of an error.
func noticeMessage(th bool, planID int64, symbol string, chk checkOut, res recordOut) wording.Message {
	below := pickText(th, "the reason stands under your words", "เหตุผลอยู่ใต้ข้อความของคุณ")
	facts := []string{planFact(th, res.Fill.Paper, planID)}
	outcome, say := proactive.OutcomeOpen, sayNot
	switch res.Result {
	case resultDone:
		outcome, say = proactive.OutcomeDone, nil
		done := pickText(th, "bought ", "ซื้อแล้ว ")
		if res.Fill.Paper {
			outcome, say = "", sayPaper
			done = pickText(th, "simulated buy ", "จำลองการซื้อ ")
		}
		price := res.Fill.AvgPrice
		if price <= 0 {
			price = chk.Quote.Price
		}
		facts = append(facts, done+amountFact(th, res.Fill.Filled, price, symbol), fmt.Sprintf(pickText(th, "about $%s", "ประมาณ $%s"), f2(res.USD)),
			fmt.Sprintf(pickText(th, "$%s of the plan's limit used", "ใช้วงเงินของแผนไปแล้ว $%s"), f2(chk.Used+res.USD)))
	case resultUnproven:
		say = sayUnknown
		facts = append(facts, orderFact(th, "buy", symbol), pickText(th, "it is not known whether the order was placed", "ไม่รู้ว่าคำสั่งถูกส่งไปแล้วหรือไม่"),
			pickText(th, "nothing is bought again for this run", "จะไม่ซื้อซ้ำสำหรับรอบนี้"), pickText(th, "the next run asks first", "รอบถัดไปจะถามก่อน"))
	case resultPending:
		say = sayOpen
		facts = append(facts, orderFact(th, "buy", symbol), pickText(th, "the order is placed but not finished", "ส่งคำสั่งแล้วแต่ยังไม่เสร็จ"),
			pickText(th, "it is not cancelled automatically", "ระบบจะไม่ยกเลิกคำสั่งเอง"), pickText(th, "the next run asks first", "รอบถัดไปจะถามก่อน"))
	case resultFailed:
		facts = append(facts, orderFact(th, "buy", symbol), pickText(th, "nothing was bought", "ไม่มีการซื้อเกิดขึ้น"), below)
	default:
		outcome, say = proactive.OutcomeNone, nil
		facts = append(facts, orderFact(th, "buy", symbol), noOrderFact(th), below)
	}
	m := about(planID, "", []string{symbol}, facts...)
	m.Side, m.Outcome = "buy", outcome
	if say != nil {
		m.Say = [][]string{say}
	}
	return m
}
