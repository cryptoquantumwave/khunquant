package dca

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

func f2(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
func fg(v float64) string { return strconv.FormatFloat(v, 'g', 8, 64) }

// notice words the owner-facing message of a run's end. It is a template over ids,
// numbers and fixed phrases: no model text and no text a person typed.
func (d *Deps) notice(planID, symbol string, chk checkOut, res recordOut) Notice {
	th := d.thai()
	key := "dca-exec:" + planID + ":" + res.Result
	switch res.Result {
	case resultDone:
		q := chk.Quote
		avg := res.Fill.AvgPrice
		if avg <= 0 {
			avg = q.Price
		}
		spent := res.Fill.Filled * avg
		tag := ""
		if res.Fill.Paper {
			tag = "[paper] "
		}
		if th {
			return Notice{Severity: "info", Silent: true, DedupKey: key,
				Title: fmt.Sprintf("%sแผน DCA %s: ซื้อ %s แล้ว", tag, planID, symbol),
				Body: fmt.Sprintf("ซื้อ %s %s ที่ราคา %s (รวม %s %s, ประมาณ $%s) ใช้ไปแล้ว $%s จากวงเงิน%s นี้",
					fg(res.Fill.Filled), symbol, fg(avg), fg(spent), q.QuoteCcy, f2(res.USD), f2(chk.Used+res.USD), chk.PeriodN)}
		}
		return Notice{Severity: "info", Silent: true, DedupKey: key,
			Title: fmt.Sprintf("%sDCA plan %s: bought %s", tag, planID, symbol),
			Body: fmt.Sprintf("Bought %s %s at %s (total %s %s, about $%s). Used $%s of this %s's limit so far.",
				fg(res.Fill.Filled), symbol, fg(avg), fg(spent), q.QuoteCcy, f2(res.USD), f2(chk.Used+res.USD), chk.PeriodN)}
	case resultUnproven:
		if th {
			return Notice{Severity: "warning", DedupKey: key,
				Title: fmt.Sprintf("แผน DCA %s: ยืนยันคำสั่งไม่ได้ - ตรวจที่ exchange", planID),
				Body: "คำสั่งซื้ออาจถูกส่งไปแล้วหรือไม่ก็ได้ (" + res.Reason + ") ระบบจะไม่ซื้อซ้ำ และรอบถัดไปจะถามคุณก่อนจนกว่าคุณจะตรวจและอนุมัติวงเงินใหม่"}
		}
		return Notice{Severity: "warning", DedupKey: key,
			Title: fmt.Sprintf("DCA plan %s: the order could not be proven - check the exchange", planID),
			Body: "The buy order MAY OR MAY NOT HAVE BEEN PLACED (" + res.Reason + "). Nothing will be bought again for this slot, " +
				"and the next due slot will ask you first until you have looked and approved a new mandate."}
	case resultPending:
		if th {
			return Notice{Severity: "warning", DedupKey: key,
				Title: fmt.Sprintf("แผน DCA %s: คำสั่งซื้อยังไม่เสร็จ - ตรวจที่ exchange", planID),
				Body: "คำสั่งซื้อถูกส่งแล้วแต่ยังไม่เสร็จสมบูรณ์: " + res.Reason + " (คิดเป็นประมาณ $" + f2(res.USD) +
					" ของวงเงิน) ระบบจะไม่ยกเลิกคำสั่งเอง และจะไม่ซื้อซ้ำ รอบถัดไปจะถามคุณก่อนจนกว่าคุณจะตรวจและอนุมัติวงเงินใหม่"}
		}
		return Notice{Severity: "warning", DedupKey: key,
			Title: fmt.Sprintf("DCA plan %s: the order is still open - check the exchange", planID),
			Body: "The buy order was placed but is not finished: " + res.Reason + " (about $" + f2(res.USD) + " of the limit). " +
				"It is not cancelled automatically, nothing will be bought again, and the next due slot will ask you first until you have looked and approved a new mandate."}
	case resultFailed:
		if th {
			return Notice{Severity: "notice", DedupKey: key,
				Title: fmt.Sprintf("แผน DCA %s: ไม่ได้ซื้อ", planID), Body: "ไม่มีการซื้อเกิดขึ้น: " + res.Reason}
		}
		return Notice{Severity: "notice", DedupKey: key,
			Title: fmt.Sprintf("DCA plan %s: nothing bought", planID), Body: "Nothing was bought: " + res.Reason}
	}
	// refused (and a question that could not be made)
	if th {
		return Notice{Severity: "notice", DedupKey: key,
			Title: fmt.Sprintf("แผน DCA %s: ไม่ได้ส่งคำสั่ง", planID), Body: "ไม่มีการซื้อเกิดขึ้น: " + res.Reason}
	}
	return Notice{Severity: "notice", DedupKey: key,
		Title: fmt.Sprintf("DCA plan %s: not executed", planID), Body: "Nothing was bought: " + res.Reason}
}

// ReminderNotice is the one reminder sent when a mandate is still pending after 24 h.
func ReminderNotice(thai bool, planID int64, code string) Notice {
	card := wording.Message{Kind: wording.Orders} // it has an approval code
	if thai {
		return Notice{Severity: "notice", Message: card, DedupKey: "dca-mandate-reminder:" + strconv.FormatInt(planID, 10),
			Title: fmt.Sprintf("แผน DCA %d ยังรอการอนุมัติวงเงิน", planID),
			Body:  "แผนนี้ยังทำงานแบบเดิม (ผ่านงานตามเวลา) จนกว่าคุณจะอนุมัติวงเงิน (mandate) รหัส " + code + " ตอบ /approve " + code + " เพื่ออนุมัติ"}
	}
	return Notice{Severity: "notice", Message: card, DedupKey: "dca-mandate-reminder:" + strconv.FormatInt(planID, 10),
		Title: fmt.Sprintf("DCA plan %d is still waiting for its mandate", planID),
		Body:  "The plan keeps running the old way (its scheduled job) until you approve the mandate with code " + code + ". Reply /approve " + code + " to approve it."}
}

// MandateExpiredNotice tells the owner, once per mandate, that a plan's mandate ran out
// and the plan is back on its scheduled job. It is a template over ids, a symbol and a
// time: no model text and no text a person typed. ended is in the mandate's zone.
func MandateExpiredNotice(thai bool, planID int64, symbol, mandateID string, ended time.Time, zone string) Notice {
	at := ended.Format("2006-01-02 15:04") + " (" + zone + ")"
	key := "dca-mandate-expired:" + mandateID
	if thai {
		return Notice{Severity: "notice", DedupKey: key,
			Title: fmt.Sprintf("แผน DCA %d: วงเงิน (mandate) หมดอายุ กลับไปใช้งานตามเวลา", planID),
			Body: fmt.Sprintf("วงเงิน (mandate) ของแผน DCA %d (%s) หมดอายุเมื่อ %s แผนนี้กลับไปทำงานผ่านงานตามเวลา รอบถัดไปจึงไม่อยู่ภายใต้ขีดจำกัดของวงเงินนั้นอีก "+
				"หากต้องการใช้วงเงินต่อ ให้ขอ mandate ใหม่สำหรับแผนนี้ หากต้องการหยุดซื้อ ให้ปิดแผน", planID, symbol, at)}
	}
	return Notice{Severity: "notice", DedupKey: key,
		Title: fmt.Sprintf("DCA plan %d: mandate expired, back on its scheduled job", planID),
		Body: fmt.Sprintf("The mandate of DCA plan %d (%s) ended on %s. The plan is back on its scheduled job, so its next runs are not held to the mandate's limits. "+
			"To keep those limits, ask me to propose a new mandate for the plan. To stop buying, ask me to disable the plan.", planID, symbol, at)}
}

// MutedSkipNotice tells the owner that a mute stopped a mandated buy. It is a template
// over ids, a symbol and times: no model text. slot is the skipped slot in the
// mandate's zone; earlier is how many other slots were skipped and not reported yet.
func MutedSkipNotice(thai bool, planID int64, symbol string, slot time.Time, zone string, earlier int, day string) Notice {
	at := slot.Format("2006-01-02 15:04") + " (" + zone + ")"
	key := "dca-muted-skip:" + strconv.FormatInt(planID, 10) + ":" + day
	if thai {
		body := fmt.Sprintf("รอบซื้อ %s ของแผน DCA %d (%s) ถูกข้าม เพราะคุณปิดเสียงการแจ้งเตือนนี้ไว้ ยังไม่มีการซื้อเกิดขึ้น "+
			"หากต้องการให้ซื้อตามปกติ ตอบ /unmute dca_due (หรือ /unmute dca_due:plan-%d ถ้าปิดเสียงเฉพาะแผนนี้) ส่วน /snooze จะหมดอายุเอง", at, planID, symbol, planID)
		if earlier > 0 {
			body += fmt.Sprintf(" ก่อนหน้านี้ยังมีอีก %d รอบที่ถูกข้ามโดยไม่ได้แจ้ง", earlier)
		}
		return Notice{Severity: "notice", DedupKey: key, Title: fmt.Sprintf("แผน DCA %d: ข้ามการซื้อเพราะปิดเสียงแจ้งเตือน", planID), Body: body}
	}
	body := fmt.Sprintf("The %s slot of DCA plan %d (%s) was skipped because you muted this alert. Nothing was bought. "+
		"To buy as usual, reply /unmute dca_due (or /unmute dca_due:plan-%d if you muted only this plan); a /snooze ends by itself.", at, planID, symbol, planID)
	if earlier > 0 {
		body += fmt.Sprintf(" %d earlier slot(s) were also skipped and not reported.", earlier)
	}
	return Notice{Severity: "notice", DedupKey: key, Title: fmt.Sprintf("DCA plan %d: buy skipped because of a mute", planID), Body: body}
}

// DialSkipNotice tells the owner that their autonomy setting for mandated buys (notify
// or off) stopped a plan's buy. It is a template over ids, a symbol, a fixed reason and
// a day: no model text. It is sent at most once a day per plan.
func DialSkipNotice(thai bool, planID int64, symbol, reason, day string) Notice {
	key := "dca-dial-skip:" + strconv.FormatInt(planID, 10) + ":" + day
	if thai {
		return Notice{Severity: "notice", DedupKey: key,
			Title: fmt.Sprintf("แผน DCA %d: ข้ามการซื้อตามที่คุณตั้งค่าความเป็นอิสระไว้", planID),
			Body: fmt.Sprintf("รอบซื้อของแผน DCA %d (%s) ถูกข้าม ยังไม่มีการซื้อเกิดขึ้น เพราะคุณตั้งค่าการซื้อตามวงเงิน (mandate) ให้ไม่ซื้อเอง (%s) "+
				"แจ้งเตือนนี้ส่งวันละครั้งต่อแผน", planID, symbol, reason)}
	}
	return Notice{Severity: "notice", DedupKey: key,
		Title: fmt.Sprintf("DCA plan %d: buy skipped by your autonomy setting", planID),
		Body: fmt.Sprintf("The buy of DCA plan %d (%s) was skipped and nothing was bought: %s. "+
			"You set mandated buys not to run on their own. This notice is sent once a day per plan.", planID, symbol, reason)}
}

// RefusalText words why an order of a plan was refused. code is the
// exchange's error class, "reauth", "nothing_filled" or "not_sent"; none of the
// exchange's own text is carried.
func RefusalText(code string, th bool) string {
	pick := func(en, thai string) string {
		if th {
			return thai
		}
		return en
	}
	switch code {
	case "reauth":
		return pick("the account needs signing in again", "ต้องเข้าสู่ระบบบัญชีใหม่")
	case "nothing_filled":
		return pick("the order ended with nothing filled", "คำสั่งจบโดยไม่มีการจับคู่เลย")
	case "not_sent":
		return pick("the order was refused before it reached the exchange", "คำสั่งถูกปฏิเสธก่อนส่งถึง exchange")
	case "InsufficientFunds":
		return pick("not enough balance", "ยอดคงเหลือไม่พอ") + " (" + code + ")"
	case "InvalidOrder":
		return pick("the exchange did not accept the order, often because it is below the minimum size",
			"exchange ไม่รับคำสั่ง มักเป็นเพราะต่ำกว่าขนาดขั้นต่ำ") + " (" + code + ")"
	}
	return pick("the exchange refused the order", "exchange ปฏิเสธคำสั่ง") + " (" + code + ")"
}

func sideThai(side string) string {
	if side == "sell" {
		return "ขาย"
	}
	return "ซื้อ"
}

func paperTag(paper bool) string {
	if paper {
		return "[paper] "
	}
	return ""
}

// OffAfterFailuresText tells the owner that refused orders turned a plan off.
func OffAfterFailuresText(th, paper bool, p *Plan) string {
	if th {
		return fmt.Sprintf("%sแผน DCA %d (%s %s) ปิดตัวเองแล้ว หลังส่งคำสั่งไม่สำเร็จติดกัน %d ครั้ง สาเหตุล่าสุด: %s จะไม่มีการส่งคำสั่งอีก กรุณาตรวจบัญชี แล้วบอกฉันให้เปิดแผนอีกครั้ง",
			paperTag(paper), p.ID, sideThai(p.Side), p.Symbol, FailedAttemptsLimit, RefusalText(p.OffNotice, true))
	}
	return fmt.Sprintf("%sDCA plan %d (%s %s) turned itself off after %d failed attempts in a row. Last reason: %s. Nothing more will be placed. Check the account, then ask me to turn the plan on again.",
		paperTag(paper), p.ID, p.Side, p.Symbol, FailedAttemptsLimit, RefusalText(p.OffNotice, false))
}

// RunNotFinishedText tells the owner that a run took an execution and never
// recorded what happened.
func RunNotFinishedText(th, paper bool, p *Plan) string {
	var out string
	if th {
		out = fmt.Sprintf("%sรอบหนึ่งของแผน DCA %d (%s %s) ทำงานไม่จบ จึงไม่รู้ว่าคำสั่งถูกส่งไปแล้วหรือไม่ กรุณาตรวจคำสั่งและยอดคงเหลือที่ exchange ระบบนับรอบนี้ว่าใช้ไปแล้ว (%d จาก %d) และจะไม่ลองส่งซ้ำ",
			paperTag(paper), p.ID, sideThai(p.Side), p.Symbol, p.Done, p.MaxTotalExec)
		if p.Finished() {
			out += " แผนนี้ปิดแล้ว"
		}
		return out
	}
	out = fmt.Sprintf("%sA run of DCA plan %d (%s %s) did not finish, so I do not know whether its order was sent. Check the exchange's orders and balances. It counts as used (%d of %d) and will not be retried.",
		paperTag(paper), p.ID, p.Side, p.Symbol, p.Done, p.MaxTotalExec)
	if p.Finished() {
		out += " The plan is off."
	}
	return out
}

// ReceiptText tells the owner what a scheduled run of a plan did.
func ReceiptText(th bool, p *Plan, r PendingReceipt) string {
	base, _, _ := strings.Cut(r.Symbol, "/")
	order := func(en, thai string) string {
		if r.OrderID == "" {
			return map[bool]string{false: en, true: thai}[th]
		}
		return map[bool]string{false: "order ", true: "หมายเลขคำสั่ง "}[th] + r.OrderID
	}
	id := order("no order id", "ไม่มีหมายเลขคำสั่ง")
	left := max(p.MaxTotalExec-r.Execution, 0)
	var what, progress string
	// Only a run that took a claim has a place in the plan's total.
	capped := r.Execution > 0
	if th {
		side := sideThai(r.Side)
		switch {
		case r.Paper:
			what = fmt.Sprintf("แผน DCA %d: จำลองการ%s %s %s (%s) ที่ราคา %s (ไม่มีคำสั่งถูกส่งจริง)", p.ID, side, fg(r.Qty), base, r.Symbol, fg(r.Price))
		case r.Kind == "filled":
			what = fmt.Sprintf("แผน DCA %d: %sแล้ว %s %s (%s) ที่ราคา %s %s", p.ID, side, fg(r.Qty), base, r.Symbol, fg(r.Price), id)
		case r.Kind == "pending":
			what = fmt.Sprintf("แผน DCA %d (%s %s): ส่งคำสั่งแล้วแต่ยังไม่เสร็จ จับคู่แล้ว %s %s (%s) ระบบจะไม่ยกเลิกคำสั่งเอง กรุณาตรวจที่ exchange",
				p.ID, side, r.Symbol, fg(r.Qty), base, id)
		default:
			what = fmt.Sprintf("แผน DCA %d (%s %s): ยืนยันผลของคำสั่งไม่ได้ อาจจับคู่ไปแล้วก็ได้ กรุณาตรวจคำสั่งและยอดคงเหลือที่ exchange (%s) ระบบจะไม่ส่งซ้ำสำหรับครั้งนี้",
				p.ID, side, r.Symbol, id)
		}
		if !capped {
			return paperTag(r.Paper) + what + receiptNotes(th, r)
		}
		progress = fmt.Sprintf("ครั้งที่ %d จาก %d", r.Execution, p.MaxTotalExec)
		if left == 0 {
			progress += " แผนนี้ครบแล้วและปิดตัวเองแล้ว"
		} else {
			progress += fmt.Sprintf(" เหลืออีก %d ครั้ง", left)
		}
		return paperTag(r.Paper) + what + " " + progress
	}
	switch {
	case r.Paper:
		what = fmt.Sprintf("DCA plan %d: simulated a %s of %s %s (%s) at %s; no order was sent.", p.ID, r.Side, fg(r.Qty), base, r.Symbol, fg(r.Price))
	case r.Kind == "filled":
		done := "bought"
		if r.Side == "sell" {
			done = "sold"
		}
		what = fmt.Sprintf("DCA plan %d: %s %s %s (%s) at %s, %s.", p.ID, done, fg(r.Qty), base, r.Symbol, fg(r.Price), id)
	case r.Kind == "pending":
		what = fmt.Sprintf("DCA plan %d (%s %s): the order is placed but not finished, %s %s filled so far (%s). It is not cancelled automatically; check it on the exchange.",
			p.ID, r.Side, r.Symbol, fg(r.Qty), base, id)
	default:
		what = fmt.Sprintf("DCA plan %d (%s %s): the outcome of the order is unknown and it may have filled. Check the exchange's orders and balances (%s). It will not be sent again for this execution.",
			p.ID, r.Side, r.Symbol, id)
	}
	if !capped {
		return paperTag(r.Paper) + what + receiptNotes(th, r)
	}
	progress = fmt.Sprintf("Execution %d of %d.", r.Execution, p.MaxTotalExec)
	if left == 0 {
		progress += " The plan is finished and has turned itself off."
	} else {
		progress += fmt.Sprintf(" %d left.", left)
	}
	return paperTag(r.Paper) + what + " " + progress
}

// receiptNotes is what a receipt without a claim adds: that a run whose order may be
// open does not stop the next one, when it was, and that nothing was written down.
func receiptNotes(th bool, r PendingReceipt) string {
	out := ""
	if r.Kind == "pending" || r.Kind == "unknown" {
		out += pickText(th, " The plan stays on its schedule.", " แผนยังทำงานตามเวลาเดิม")
	}
	if !r.Late.IsZero() {
		out += fmt.Sprintf(pickText(th, " This was the run of %s.", " เป็นผลของรอบเมื่อ %s"), r.Late.UTC().Format(noticeTimeLayout))
	}
	if r.Unrecorded {
		out += pickText(th, " It could not be recorded, so the plan's history, totals and limits do not count it.",
			" บันทึกรอบนี้ไม่ได้ ประวัติ ยอดรวม และขีดจำกัดของแผนจึงไม่นับรอบนี้")
	}
	return out
}
