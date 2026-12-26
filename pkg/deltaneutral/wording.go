package deltaneutral

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// The messages about how an open, a close or a resize ended, as whoever writes them gets them
// (pkg/wording). The Text goes out whole whoever writes. The Facts are what the agent is told:
// the plan's number, its symbol and a closed phrase of this file. What the workflow says of
// the details (Notice.Body) is left out: it can hold an exchange's own words.

// Notice is one message to the owner. Message has everything but its Text, which is the Title
// and the Body.
type Notice struct {
	Title, Body string
	Message     wording.Message
}

// ending is how an operation ended, for the message about it.
type ending struct {
	op, result string
	msg        string // the workflow's own words, for the Body
	// unsaved: the orders did what they should and the plan could not be updated.
	unsaved bool
	// gone: the futures position was not there any more when the close began.
	gone bool
	// closing: a recovery close that the owner approved is still running.
	closing            bool
	decrease           bool    // of a resize
	delta, newNotional float64 // of a resize: USD a leg
}

// Forms of the words that have to be in a message, in both languages (wording.Message.Say).
// None is a bare "no" or "not": "no worries" would be enough then.
var (
	sayOpened     = []string{"open", "opened", "เปิดแล้ว", "เปิดเรียบร้อย", "เปิดสำเร็จ", "เปิดครบ", "เปิดอยู่"}
	sayClosed     = []string{"closed", "unwound", "ปิดแล้ว", "ปิดเรียบร้อย", "ปิดสำเร็จ", "ปิดครบ"}
	sayGone       = []string{"gone", "already closed", "no longer", "was not there", "wasn't there", "liquidated", "ไม่อยู่แล้ว", "ไม่มีอยู่แล้ว", "หายไป", "ถูกปิดไปก่อน"}
	sayClosing    = []string{"still running", "still closing", "still executing", "still in progress", "still going", "not finished", "ยังทำงานอยู่", "ยังไม่เสร็จ", "กำลังปิด", "กำลังทำงาน", "ยังดำเนินการ"}
	sayResized    = []string{"increased", "reduced", "decreased", "resized", "bigger", "smaller", "larger", "เพิ่มขนาด", "ลดขนาด", "ปรับขนาด", "ขนาดเพิ่ม", "ขนาดลด"}
	sayNotOpened  = []string{"not opened", "wasn't opened", "not open", "isn't open", "didn't open", "did not open", "couldn't open", "could not open", "failed to open", "ไม่ได้เปิด", "ยังไม่เปิด", "เปิดไม่สำเร็จ", "เปิดไม่ได้"}
	sayNotClosed  = []string{"not closed", "wasn't closed", "isn't closed", "didn't close", "did not close", "couldn't close", "could not close", "failed to close", "still open", "ไม่ได้ปิด", "ยังไม่ปิด", "ยังไม่ได้ปิด", "ปิดไม่สำเร็จ", "ปิดไม่ได้", "ยังเปิดอยู่"}
	sayNotResized = []string{"not changed", "unchanged", "wasn't changed", "didn't change", "did not change", "not resized", "wasn't resized", "same size", "ขนาดไม่เปลี่ยน", "ขนาดเท่าเดิม", "ไม่ได้ปรับ", "ปรับขนาดไม่สำเร็จ", "ปรับไม่ได้", "เท่าเดิม"}
	sayUnfinished = []string{"didn't finish", "did not finish", "not finished", "unfinished", "couldn't finish", "could not finish", "incomplete", "not complete", "may be open", "might be open", "may still be open", "might still be open", "may not match", "not known", "unknown", "ไม่จบ", "ไม่เสร็จ", "ไม่สมบูรณ์", "ไม่ครบ", "อาจ", "ไม่รู้", "ไม่ทราบ"}
	sayUnsaved    = []string{"not recorded", "wasn't recorded", "couldn't be recorded", "could not be recorded", "couldn't record", "could not record", "not saved", "wasn't saved", "couldn't be saved", "could not be saved", "couldn't save", "could not save", "not updated", "wasn't updated", "couldn't be updated", "could not be updated", "ไม่ถูกบันทึก", "ไม่ได้", "ไม่สำเร็จ"}
)

// told is what is said of e in one closed phrase, what became of it for the check of the
// words, and what they may not leave out.
func (e ending) told(th bool) (phrase, outcome string, say [][]string) {
	pick := func(en, thai string) string {
		if th {
			return thai
		}
		return en
	}
	const none, open, done = "", proactive.OutcomeOpen, proactive.OutcomeDone
	unsaved := e.unsaved || e.result == ResultUnrecorded
	switch e.op {
	case OpUnwind:
		switch {
		case e.result == ResultClosed:
			phrase, outcome, say = pick("it is closed", "ปิดแล้ว"), done, [][]string{sayClosed}
			if e.gone {
				phrase += pick(", and its futures position was already gone from the exchange (closed by hand or liquidated)",
					" โดยสถานะ futures ไม่อยู่บนกระดานแล้วตั้งแต่ก่อนปิด (ปิดเองหรือถูกล้างพอร์ต)")
				say = append(say, sayGone)
			}
			if e.closing {
				phrase += pick(", but a recovery close you approved is still running", " แต่คำสั่งปิดเพื่อกู้คืนที่คุณอนุมัติไว้ยังทำงานอยู่")
				say = append(say, sayClosing)
			}
			return phrase, outcome, say
		case e.unsaved:
			return pick("both legs are closed, but the plan could not be updated to closed", "ปิดครบทั้งสองฝั่งแล้ว แต่อัปเดตแผนเป็นปิดไม่ได้"), none, [][]string{sayUnsaved}
		case unsaved:
			return pick("its close orders filled, but one of them could not be recorded", "คำสั่งปิดจับคู่แล้ว แต่บันทึกรายการหนึ่งไม่ได้"), none, [][]string{sayUnsaved}
		case e.result == ResultRefused:
			return pick("it was not closed, and nothing was placed", "ยังไม่ได้ปิด และไม่มีการส่งคำสั่ง"), open, [][]string{sayNotClosed}
		case e.result == ResultNothingClosed:
			return pick("it was not closed, and the position is as it was", "ยังไม่ได้ปิด และสถานะยังเป็นเหมือนเดิม"), open, [][]string{sayNotClosed}
		}
		return pick("its close did not finish, and a leg may still be open", "ปิดไม่จบ และอาจยังมีฝั่งหนึ่งเปิดค้างอยู่"), open, [][]string{sayUnfinished}
	case OpResize:
		switch {
		case e.result == ResultResized:
			verb := pick("increased", "เพิ่มขนาด")
			if e.decrease {
				verb = pick("reduced", "ลดขนาด")
			}
			return fmt.Sprintf(pick("its size was %s by $%s, to $%s a leg", "%sแล้ว $%s เป็นฝั่งละ $%s"), verb, usd(e.delta), usd(e.newNotional)), done, [][]string{sayResized}
		case e.unsaved:
			return pick("both legs were resized, but the plan's new size could not be saved", "ปรับขนาดครบทั้งสองฝั่งแล้ว แต่บันทึกขนาดใหม่ของแผนไม่ได้"), none, [][]string{sayUnsaved}
		case unsaved:
			return pick("both legs were resized, but one fill could not be recorded", "ปรับขนาดครบทั้งสองฝั่งแล้ว แต่บันทึกรายการหนึ่งไม่ได้"), none, [][]string{sayUnsaved}
		case e.result == ResultRefused, e.result == ResultNotResized:
			return pick("its size was not changed, and the position is as it was", "ขนาดไม่เปลี่ยน และสถานะยังเป็นเหมือนเดิม"), open, [][]string{sayNotResized}
		}
		return pick("the change of its size did not finish, and the two legs may not match", "ปรับขนาดไม่จบ และสองฝั่งอาจไม่ตรงกัน"), open, [][]string{sayUnfinished}
	}
	switch {
	case e.result == ResultOpened:
		return pick("it is open, and both legs filled", "เปิดแล้ว และจับคู่ครบทั้งสองฝั่ง"), done, [][]string{sayOpened}
	case e.unsaved:
		return pick("both legs filled, but the plan could not be updated to active", "จับคู่ครบทั้งสองฝั่งแล้ว แต่อัปเดตแผนเป็นใช้งานไม่ได้"), none, [][]string{sayUnsaved}
	case unsaved:
		return pick("both legs filled, but one fill could not be recorded", "จับคู่ครบทั้งสองฝั่งแล้ว แต่บันทึกรายการหนึ่งไม่ได้"), none, [][]string{sayUnsaved}
	case e.result == ResultRefused, e.result == ResultNotOpened:
		return pick("it was not opened, and no new position was taken", "ยังไม่ได้เปิด และไม่มีสถานะใหม่เกิดขึ้น"), open, [][]string{sayNotOpened}
	}
	return pick("its open did not finish, and one leg may be open without the other", "เปิดไม่จบ และอาจมีฝั่งหนึ่งเปิดอยู่โดยไม่มีอีกฝั่ง"), open, [][]string{sayUnfinished}
}

// usd is an amount without cents it does not have.
func usd(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

func (e ending) notice(th bool, planID int64, symbol string) Notice {
	phrase, outcome, say := e.told(th)
	plan, facts := fmt.Sprintf("Delta-neutral plan %d", planID), fmt.Sprintf("delta-neutral plan %d", planID)
	if th {
		plan = fmt.Sprintf("แผน delta-neutral %d", planID)
		facts = plan
	}
	if wording.PlainName(symbol) {
		plan, facts = plan+" ("+symbol+")", facts+" · "+symbol
	}
	n := Notice{Title: plan + ": " + phrase, Body: strings.TrimSpace(e.msg), Message: wording.Message{
		Kind: wording.DeltaNeutral, Facts: facts + " · " + phrase, Whole: true, Outcome: outcome, Say: say, Per: fmt.Sprintf("plan %d", planID),
	}}
	if n.Body != "" {
		if th {
			n.Body = "รายละเอียด: " + n.Body
		}
		n.Message.Outside = []wording.Field{{Text: e.msg}}
	}
	return n
}

// tell sends the owner how an operation of a plan ended. The chat's tool waits OpenWait for
// it and says it itself when it ends in time. The exception is a recovery close still running:
// that is told either way, and at once, because the tool still waits for this step.
//
// attempt is above 1 when an earlier try of the step failed or was cut off: no model is asked
// for the message again.
func (d *Deps) tell(ctx context.Context, started time.Time, planID int64, attempt int, e ending) {
	long := d.clock().Now().Sub(started) >= OpenWait
	if d.Tell == nil || !long && !e.closing {
		return
	}
	symbol := ""
	if p, err := d.Store.GetPlan(ctx, planID); err == nil {
		symbol = p.SpotSymbol
	}
	n := e.notice(d.Thai != nil && d.Thai(), planID, symbol)
	n.Message.AtOnce = attempt > 1 || !long
	d.Tell(ctx, n)
}
