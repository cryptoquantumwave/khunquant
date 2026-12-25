package dca

import (
	"fmt"
	"time"
)

// Why a due run of a plan placed no order. Any other value is a code
// RefusalText words.
const (
	NotDue           = "not_due" // there was nothing to do; the owner is told nothing
	RunFailed        = "run_failed"
	OrderNotSent     = "order_not_sent" // the turn ended normally without the order tool
	Killed           = "killed"
	ToolOff          = "tool_off"
	NoPermission     = "no_permission"
	NoAccount        = "no_account"
	NoPrice          = "no_price"
	BadAmount        = "bad_amount"
	OverLimit        = "over_limit"
	NoUSDValue       = "no_usd_value"
	LossLimit        = "loss_limit"
	EquityUnknown    = "equity_unknown"
	TooManyOrders    = "too_many_orders"
	NotRecorded      = "not_recorded"
	OnFutures        = "on_futures"
	nothingFilled    = "nothing_filled"
	insufficient     = "InsufficientFunds"
	invalidOrder     = "InvalidOrder"
	needsReauth      = "reauth"
	noticeTimeLayout = "2006-01-02 15:04 UTC"
)

type words struct{ en, th string }

func (w words) in(th bool) string {
	if th {
		return w.th
	}
	return w.en
}

var notPlacedWhy = map[string]words{
	RunFailed:     {"the assistant's run failed before it could send the order", "การทำงานของผู้ช่วยล้มเหลวก่อนส่งคำสั่ง"},
	OrderNotSent:  {"the assistant ended its run without sending the order", "ผู้ช่วยจบรอบโดยไม่ได้ส่งคำสั่ง"},
	Killed:        {"the kill switch (/stop) is on", "สวิตช์หยุดฉุกเฉิน (/stop) เปิดอยู่"},
	ToolOff:       {"the tools that place scheduled orders are turned off", "เครื่องมือส่งคำสั่งตามเวลาถูกปิดอยู่"},
	NoPermission:  {"the account is not allowed to trade", "บัญชีนี้ไม่ได้รับอนุญาตให้ซื้อขาย"},
	NoAccount:     {"the exchange account could not be opened", "เปิดบัญชี exchange ไม่ได้"},
	NoPrice:       {"the exchange's prices could not be read", "อ่านราคาจาก exchange ไม่ได้"},
	BadAmount:     {"the plan's amount does not make a valid order", "จำนวนในแผนทำเป็นคำสั่งไม่ได้"},
	OverLimit:     {"the order is worth more than your USD limit for one order", "มูลค่าคำสั่งเกินเพดาน USD ต่อคำสั่งที่คุณตั้งไว้"},
	NoUSDValue:    {"the order's value in USD could not be worked out, so your USD limit could not be checked", "ตีมูลค่าคำสั่งเป็น USD ไม่ได้ จึงตรวจเพดานที่คุณตั้งไว้ไม่ได้"},
	LossLimit:     {"your daily loss limit is reached", "ถึงเพดานขาดทุนต่อวันที่คุณตั้งไว้แล้ว"},
	EquityUnknown: {"the account's value is not known, so your daily loss limit could not be checked", "ไม่รู้มูลค่าบัญชี จึงตรวจเพดานขาดทุนต่อวันไม่ได้"},
	TooManyOrders: {"too many orders were sent to the exchange in the last minute", "มีการส่งคำสั่งไปที่ exchange มากเกินไปในหนึ่งนาทีที่ผ่านมา"},
	NotRecorded:   {"the run could not be recorded, and nothing is sent without a record", "บันทึกรอบนี้ไม่ได้ และระบบจะไม่ส่งคำสั่งที่ไม่มีบันทึก"},
	OnFutures:     {"it is on a futures market, which a DCA plan cannot trade", "แผนนี้อยู่บนตลาด futures ซึ่งแผน DCA ซื้อขายไม่ได้"},
}

// notPlacedFix is what the owner has to do, for a reason that does not pass by
// itself.
var notPlacedFix = map[string]words{
	Killed:       {"send /resume to allow scheduled orders again", "ส่ง /resume เพื่อให้ส่งคำสั่งตามเวลาได้อีก"},
	ToolOff:      {"turn on the cron and execute_dca_order tools in the settings", "เปิดเครื่องมือ cron และ execute_dca_order ในการตั้งค่า"},
	NoPermission: {"allow trading for the account in the settings", "อนุญาตให้บัญชีซื้อขายในการตั้งค่า"},
	BadAmount:    {"ask me to change the plan's amount", "บอกฉันให้แก้จำนวนของแผน"},
	OnFutures:    {"turn this plan off and make one on the spot market", "ปิดแผนนี้ แล้วสร้างแผนบนตลาด spot"},
	OverLimit:    {"make the order smaller, or raise the limit in the settings", "ลดขนาดคำสั่ง หรือเพิ่มเพดานในการตั้งค่า"},
	needsReauth:  {"sign the account in again", "เข้าสู่ระบบบัญชีใหม่"},
	insufficient: {"add funds, or make the order smaller", "เติมเงิน หรือลดขนาดคำสั่ง"},
	invalidOrder: {"check the order's size against the exchange's minimum", "ตรวจขนาดคำสั่งกับขั้นต่ำของ exchange"},
}

func pickText(th bool, en, thai string) string { return words{en, thai}.in(th) }

func planLabel(th, paper bool, p *Plan) string {
	if th {
		return fmt.Sprintf("%sแผน DCA %d (%s %s)", paperTag(paper), p.ID, sideThai(p.Side), p.Symbol)
	}
	return fmt.Sprintf("%sDCA plan %d (%s %s)", paperTag(paper), p.ID, p.Side, p.Symbol)
}

// staysOn says when the plan is looked at again.
func staysOn(th bool, p *Plan) string {
	when := pickText(th, "at its next scheduled time", "ในรอบเวลาถัดไป")
	if p.Trigger != nil {
		if c, err := TimeframeToCloseCron(p.Trigger.Timeframe); err == nil && c == p.FrequencyExpr {
			when = fmt.Sprintf(pickText(th, "when the next %s candle closes", "เมื่อแท่ง %s ถัดไปปิด"), p.Trigger.Timeframe)
		}
	}
	return fmt.Sprintf(pickText(th, "The plan stays on and is checked again %s.", "แผนยังเปิดอยู่ และจะตรวจอีกครั้ง%s"), when)
}

func notByItself(th bool, fix words) string {
	return fmt.Sprintf(pickText(th, "The plan stays on, but this will not pass by itself: %s.", "แผนยังเปิดอยู่ แต่เรื่องนี้จะไม่หายเอง กรุณา%s"), fix.in(th))
}

// NotPlacedText tells the owner that a run of the plan was due and placed no order.
// Like every text here it carries fixed phrases only, none of an error's own text.
func NotPlacedText(th, paper bool, p *Plan, code string) string {
	why, ok := notPlacedWhy[code]
	reason := why.in(th)
	if !ok {
		reason = RefusalText(code, th)
	}
	due := pickText(th, "it was due", "ถึงเวลาแล้ว")
	if p.Trigger != nil {
		due = pickText(th, "its condition was met", "เงื่อนไขเป็นจริงแล้ว")
	}
	none := pickText(th, "no order was placed", "ไม่มีคำสั่งซื้อขายเกิดขึ้น")
	if code == nothingFilled { // there was an order
		none = pickText(th, "nothing was traded", "ไม่มีการซื้อขายเกิดขึ้น")
	}
	if th && reason[0] < 0x80 {
		reason = " " + reason // Thai text and a Latin word are kept apart
	}
	out := fmt.Sprintf(pickText(th, "%s: %s, but %s: %s. ", "%s: %s แต่%s เพราะ%s "), planLabel(th, paper, p), due, none, reason)
	if fix, ok := notPlacedFix[code]; ok {
		out += notByItself(th, fix)
	} else {
		out += staysOn(th, p)
	}
	if !ok && p.MaxTotalExec > 0 {
		out += fmt.Sprintf(pickText(th, " %d refused orders in a row turn it off.", " ถ้าถูกปฏิเสธติดกัน %d ครั้ง แผนจะปิดตัวเอง"), FailedAttemptsLimit)
	}
	switch code {
	case RunFailed:
		out += pickText(th, " If this keeps happening, check the AI model and its credit in the settings.",
			" ถ้าเกิดซ้ำบ่อย ให้ตรวจโมเดล AI และเครดิตในการตั้งค่า")
	case OrderNotSent:
		out += pickText(th, " If this keeps happening, choose another AI model in the settings.",
			" ถ้าเกิดซ้ำบ่อย ให้เลือกโมเดล AI อื่นในการตั้งค่า")
	}
	return out
}

// ConditionUnreadableText tells the owner that the plan's stored condition cannot be
// read, so the plan will never trade as it is.
func ConditionUnreadableText(th, paper bool, p *Plan) string {
	return planLabel(th, paper, p) + pickText(th,
		": this version cannot read its stored condition, so no order was placed. ",
		": เวอร์ชันนี้อ่านเงื่อนไขที่บันทึกไว้ไม่ได้ จึงไม่มีคำสั่งซื้อขายเกิดขึ้น ") +
		notByItself(th, words{"tell me the condition again", "บอกเงื่อนไขกับฉันอีกครั้ง"})
}

// NotCheckedText tells the owner that the plan's condition could not be checked
// since a time: account when the exchange account could not be opened, else because
// the candles of the condition's market could not be read.
func NotCheckedText(th, paper, account bool, p *Plan, since time.Time) string {
	why := fmt.Sprintf(pickText(th, "the candles of %s on %s could not be read", "อ่านแท่งเทียนของ %s บน %s ไม่ได้"), p.ConditionSymbol(), p.Provider)
	hint := fmt.Sprintf(pickText(th, "If %s is no longer traded there, ask me to change the condition or turn the plan off.",
		"ถ้า %s ไม่มีการซื้อขายที่นั่นแล้ว บอกฉันให้แก้เงื่อนไขหรือปิดแผน"), p.ConditionSymbol())
	if account {
		why = notPlacedWhy[NoAccount].in(th)
		hint = pickText(th, "If this goes on, check the account in the settings.", "ถ้ายังเป็นอยู่ ให้ตรวจบัญชีในการตั้งค่า")
	}
	return fmt.Sprintf(pickText(th, "%s: its condition could not be checked since %s: %s. No order was placed in that time. %s %s",
		"%s: ตรวจเงื่อนไขไม่ได้ตั้งแต่ %s เพราะ%s ระหว่างนั้นไม่มีคำสั่งซื้อขายเกิดขึ้น %s %s"),
		planLabel(th, paper, p), since.UTC().Format(noticeTimeLayout), why, staysOn(th, p), hint)
}

// NoNewCandlesText tells the owner that the condition's market has had no new candle
// since a time, so the condition is not judged.
func NoNewCandlesText(th, paper bool, p *Plan, last time.Time) string {
	return fmt.Sprintf(pickText(th, "%s: %s has given no new candle of %s since %s, so its condition is not checked and no order was placed in that time. %s "+
		"If %s is no longer traded there, ask me to change the condition or turn the plan off.",
		"%s: %s ไม่มีแท่งเทียนใหม่ของ %s ตั้งแต่ %s จึงไม่ได้ตรวจเงื่อนไข และระหว่างนั้นไม่มีคำสั่งซื้อขายเกิดขึ้น %s ถ้า %s ไม่มีการซื้อขายที่นั่นแล้ว บอกฉันให้แก้เงื่อนไขหรือปิดแผน"),
		planLabel(th, paper, p), p.Provider, p.ConditionSymbol(), last.UTC().Format(noticeTimeLayout), staysOn(th, p), p.ConditionSymbol())
}
