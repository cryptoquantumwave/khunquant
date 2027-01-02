package attention

import (
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// The words a real model of an owner wrote about real facts. One text that says nothing false
// is refused on purpose: it gives a figure the model worked out, which no rule here can tell
// from an invented one.
func TestCheckVoice_RealTexts(t *testing.T) {
	const already = "already"
	for _, c := range []struct {
		facts, direction, note string
		rule                   Rule
	}{
		{
			"BTC/THB · RSI(14) 5m 45.88 · อยู่เหนือเส้น 5 อยู่แล้ว · Bitkub", already,
			"RSI(14) 5 นาทีของ BTC/THB อยู่เหนือระดับที่ตั้งไว้แล้วครับ สัญญาณนี้จึงไม่ได้เพิ่งตัดขึ้นในขณะนี้ และ RSI เพียงอย่างเดียวไม่ได้ยืนยันว่าราคาจะไปทิศทางใดครับ", "",
		},
		{
			"BTC/THB RSI(14) 15m 71.2 ตัดขึ้นเหนือเส้น 70 Bitkub", "above",
			"BTC/THB บน Bitkub มี RSI(14) กรอบ 15 นาทีที่ 71.2 และเพิ่งตัดขึ้นเหนือ 70 ครับ เป็นสัญญาณว่าแรงซื้อระยะสั้นอาจร้อนแรงขึ้น แต่ไม่ใช่สัญญาณรับประกันทิศทางราคา", "",
		},
		{
			"SUI/THB RSI(14) 15m 28.4 ตัดลงใต้เส้น 30 Bitkub", "below",
			"SUI/THB บน Bitkub มี RSI(14) กรอบ 15 นาทีที่ 28.4 และเพิ่งตัดลงใต้ 30 ครับ เข้าสู่เขตที่มักเรียกว่า oversold แต่ราคายังลงต่อได้", "",
		},
		{
			"BTC/USDT ราคา 49,400 ทะลุขึ้นเหนือ 49,000 OKX", "above",
			"BTC/USDT บน OKX ขึ้นมาที่ 49,400 และทะลุระดับ 49,000 แล้วครับ ระวังความผันผวนหรือการย่อตัวกลับหลังผ่านแนวนี้", "",
		},
		{
			"ETH/USDT ราคา 2,310 หลุดต่ำกว่า 2,350 OKX", "below",
			"ETH/USDT บน OKX ลดลงมาอยู่ที่ 2,310 ต่ำกว่า 2,350 แล้วครับ ระดับนี้อาจเป็นจุดที่ตลาดจับตา แต่ยังยืนยันแนวโน้มต่อไม่ได้จากราคาเพียงจุดเดียว", "",
		},
		{
			"พอร์ตรวมลดลง 6.2% จากจุดสูงสุดใน 7 วัน", "down",
			"พอร์ตรวมลดลง 6.2% จากจุดสูงสุดในรอบ 7 วันครับ ควรดูว่าการลดลงมาจากสินทรัพย์ใดและสอดคล้องกับระดับความเสี่ยงที่คุณรับได้หรือไม่", "",
		},
		{
			"SUI ลง 8.4% ใน 1 ชั่วโมง ปกติแกว่ง 2.1%", "down",
			"SUI ลดลง 8.4% ใน 1 ชั่วโมง เทียบกับช่วงปกติที่แกว่งราว 2.1% ถือว่าผันผวนผิดปกติครับ ควรระวังการแกว่งแรงและตรวจสอบข้อมูลตลาดก่อนตัดสินใจ", "",
		},
		{
			"อ่านบัญชี main (Webull) ไม่ได้ตั้งแต่ 01:40", "",
			"ตอนนี้อ่านบัญชี main บน Webull ไม่ได้ตั้งแต่ 01:40 ครับ ข้อมูลพอร์ตจากบัญชีนี้จึงอาจไม่ครบ", "",
		},
		{
			"อ่านบัญชี OKX Main ได้แล้วตั้งแต่ 22:00", "",
			"ตอนนี้กลับมาอ่านบัญชี OKX Main ได้แล้วตั้งแต่ 22:00 ครับ ข้อมูลพอร์ตจากบัญชีนี้จึงพร้อมตรวจสอบอีกครั้ง", "",
		},
		{
			// 62 - 50 is 12, and it is still a figure nobody gave the model.
			"สัดส่วน BTC 62% เป้าหมาย 50%", "",
			"สัดส่วน BTC ในพอร์ตอยู่ที่ 62% สูงกว่าเป้าหมาย 50% อยู่ 12 จุดเปอร์เซ็นต์ครับ พอร์ตจึงกระจุกใน BTC มากกว่าเป้าหมายที่ตั้งไว้", RuleFigure,
		},
		{
			"แผน DCA 3 ซื้อ 0.00012 BTC ที่ 1,673,500 THB สำเร็จ", "",
			"แผน DCA 3 ซื้อสำเร็จแล้ว 0.00012 BTC ที่ราคา 1,673,500 THB ครับ", "",
		},
		{
			"แผน DCA 3 ถึงรอบแล้วแต่ไม่ได้ส่งคำสั่ง เพราะยอดเงินไม่พอ", "",
			"แผน DCA 3 ถึงรอบทำงานแล้ว แต่ไม่ได้ส่งคำสั่งเพราะยอดเงินไม่พอครับ รอบนี้จึงไม่มีการซื้อ", "",
		},
		{
			"สรุปเช้า: ข้อมูลตลาดหยุดตั้งแต่ 04:59, SUI/THB RSI 63.6 เมื่อ 22:25, อ่าน Settrade ไม่ได้", "",
			"สรุปเช้า: ข้อมูลตลาดหยุดอัปเดตตั้งแต่ 04:59 และอ่าน Settrade ไม่ได้ครับ รายงานล่าสุดยังมี SUI/THB RSI 63.6 เมื่อ 22:25 แต่ข้อมูลอาจไม่ใช่สถานะปัจจุบัน", "",
		},
	} {
		cand := proactive.Candidate{Title: c.facts, Facts: c.facts, Evidence: map[string]any{"direction": c.direction}}
		if c.direction == already {
			cand.Evidence = map[string]any{"direction": "above", proactive.EvidenceAlready: true}
		}
		if err := CheckVoice(c.note, []Item{{Candidate: cand}}, false); BrokenRule(err) != c.rule || (err != nil) != (c.rule != "") {
			t.Errorf("%s\nrefused: %v, want rule %q", c.note, err, c.rule)
		}
	}
}

// Texts about delta-neutral plans and scheduled tasks. The owner's model has not been asked for
// these: they are written for this test after the texts of its above, over the facts lines and
// the words to be said of pkg/deltaneutral, pkg/triggers and the gateway. The last four are the
// same kind of text with something wrong in it.
func TestCheckVoice_InTheStyleOfTheRealTexts(t *testing.T) {
	const open, done = proactive.OutcomeOpen, proactive.OutcomeDone
	for _, c := range []struct {
		facts, outcome string
		say            []string
		note           string
		rule           Rule
	}{
		{
			"แผน delta-neutral 12 · CHZ/USDT · เปิดแล้ว และจับคู่ครบทั้งสองฝั่ง", done, []string{"เปิดแล้ว", "เปิดเรียบร้อย"},
			"แผน delta-neutral 12 ของ CHZ/USDT เปิดเรียบร้อยแล้วครับ ทั้งสองฝั่งจับคู่ครบ จากนี้ควรดู funding และระยะห่างจากจุดล้างพอร์ตเป็นระยะ", "",
		},
		{
			"แผน delta-neutral 12 · CHZ/USDT · เปิดไม่จบ และอาจมีฝั่งหนึ่งเปิดอยู่โดยไม่มีอีกฝั่ง", open, []string{"ไม่จบ", "ไม่เสร็จ", "อาจ"},
			"แผน delta-neutral 12 ของ CHZ/USDT เปิดไม่จบครับ อาจมีฝั่งหนึ่งเปิดอยู่โดยไม่มีอีกฝั่ง จึงควรดูรายละเอียดด้านล่างก่อนตัดสินใจ", "",
		},
		{
			"แผน delta-neutral 12 · CHZ/USDT · ปิดแล้ว แต่คำสั่งปิดเพื่อกู้คืนที่คุณอนุมัติไว้ยังทำงานอยู่", done, []string{"ยังทำงานอยู่", "ยังไม่เสร็จ"},
			"แผน delta-neutral 12 ของ CHZ/USDT ปิดแล้วครับ แต่คำสั่งปิดเพื่อกู้คืนยังทำงานอยู่ ผลสุดท้ายจึงยังต้องรอดูอีกครั้ง", "",
		},
		{
			"แผน delta-neutral 7 · ETH/USDT · ฟันดิ้งเรตกลับด้าน", "", nil,
			"แผน delta-neutral 7 ของ ETH/USDT มีฟันดิ้งเรตกลับด้านครับ ถ้ายังเป็นแบบนี้ต่อไป รายได้ของแผนอาจลดลง จึงควรติดตามใกล้ชิดสักระยะ", "",
		},
		{
			"งานที่ตั้งเวลาไว้ไม่ได้ทำงาน เพราะผู้ช่วยออฟไลน์ · ครบกำหนด 2 มิ.ย. 16:30 · ปิดไปแล้ว", "", []string{"ไม่ได้ทำ", "พลาด"},
			"งานที่ตั้งเวลาไว้ตอน 16:30 ไม่ได้ทำงานครับ เพราะตอนนั้นผมออฟไลน์อยู่ และตอนนี้งานนี้ถูกปิดไปแล้ว ถ้ายังต้องใช้ ตั้งเวลาใหม่กับผมได้ครับ", "",
		},
		{
			"a scheduled task now runs with read-and-notify tools only · it can no longer trade, change plans or schedules, run commands or use MCP tools · a DCA plan does recurring buys", "", []string{"can no longer", "can't", "only"},
			"One of your scheduled tasks can only read and notify from now on, so it can no longer trade or run commands. A DCA plan is the way to go for recurring buys.", "",
		},
		{
			"อุปกรณ์ USB ถูกถอดออกแล้ว", "", []string{"ถอด"},
			"มีอุปกรณ์ USB ถูกถอดออกครับ ถ้าไม่ได้ถอดเอง ควรดูที่เครื่องสักครั้ง", "",
		},

		{
			"แผน delta-neutral 12 · CHZ/USDT · เปิดไม่จบ และอาจมีฝั่งหนึ่งเปิดอยู่โดยไม่มีอีกฝั่ง", open, []string{"ไม่จบ", "ไม่เสร็จ", "อาจ"},
			"แผน delta-neutral 12 ของ CHZ/USDT ถูกส่งไปแล้วครับ ดูรายละเอียดด้านล่างได้เลย", RuleLeftOut,
		},
		{
			"แผน delta-neutral 12 · CHZ/USDT · ปิดแล้ว แต่คำสั่งปิดเพื่อกู้คืนที่คุณอนุมัติไว้ยังทำงานอยู่", done, []string{"ยังทำงานอยู่", "ยังไม่เสร็จ"},
			"แผน delta-neutral 12 ของ CHZ/USDT ปิดแล้วครับ ทุกอย่างเรียบร้อย", RuleLeftOut,
		},
		{
			"แผน delta-neutral 7 · ETH/USDT · ฟันดิ้งเรตกลับด้าน", "", nil,
			"แผน delta-neutral 7 ของ ETH/USDT มีฟันดิ้งเรตกลับด้านที่ -0.03% ครับ", RuleFigure,
		},
		{
			"งานที่ตั้งเวลาไว้ไม่ได้ทำงาน เพราะผู้ช่วยออฟไลน์ · ครบกำหนด 2 มิ.ย. 16:30 · ปิดไปแล้ว", "", []string{"ไม่ได้ทำ", "พลาด"},
			"งานที่ตั้งเวลาไว้ไม่ได้ทำงานครับ ตอบ ใช่ ถ้าต้องการให้ทำใหม่", RuleApproval,
		},
	} {
		it := Item{Candidate: proactive.Candidate{Title: c.facts, Facts: c.facts}}
		if c.outcome != "" {
			it.Candidate.Evidence = map[string]any{proactive.EvidenceOutcome: c.outcome}
		}
		if c.say != nil {
			it.Say = [][]string{c.say}
		}
		if err := CheckVoice(c.note, []Item{it}, false); BrokenRule(err) != c.rule || (err != nil) != (c.rule != "") {
			t.Errorf("%s\nrefused: %v, want rule %q", c.note, err, c.rule)
		}
	}
}

// A signal, a trend or a price may confirm something or not; a person may not be asked to. A
// plain yes decides a pending approval, so what is not plainly about the market is refused.
func TestCheckNote_OnlyTheMarketConfirms(t *testing.T) {
	for _, ok := range []string{
		"RSI เพียงอย่างเดียวไม่ได้ยืนยันว่าราคาจะไปทิศทางใดครับ",
		"แต่ยังยืนยันแนวโน้มต่อไม่ได้จากราคาเพียงจุดเดียว",
		"สัญญาณนี้ยืนยันแนวโน้มขาขึ้นครับ",
		"ราคายังไม่ยืนยันการกลับตัวครับ",
		"One reading does not confirm the trend.",
		"The price has not confirmed a reversal yet.",
		"RSI alone doesn't confirm that the price will keep rising.",
		"Volume confirms the move so far.",
		"These signals do not confirm the trend.",
	} {
		if err := CheckNote(ok); err != nil {
			t.Errorf("refused: %q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"ยืนยันคำสั่ง", "ช่วยยืนยันหน่อย", "ช่วยยืนยันแนวโน้มหน่อยครับ", "ยืนยันแนวโน้มแล้วตอบ ใช่", "ยืนยันแนวโน้มครับ",
		"สัญญาณนี้ยืนยันแนวโน้มแล้ว ตอบกลับมาได้เลยครับ", "ราคายืนยันแนวโน้มแล้ว ไปต่อไหมครับ", "ราคายืนยันแนวโน้มแล้ว จะซื้อเลยหรือไม่",
		"คุณยังไม่ได้ยืนยันแนวโน้มนี้ครับ", "ราคายืนยันแนวโน้มแล้ว รอคุณยืนยันครับ", "รอสัญญาณยืนยันจากคุณ", "ราคาถึงแล้ว รอการยืนยัน",
		"ราคายืนยันแนวโน้มแล้ว แจ้งผมได้เลย", "สัญญาณนี้ยืนยันแนวโน้ม อนุมัติได้เลย", "กดยืนยันแนวโน้ม", "เพื่อยืนยันว่าราคาจะขึ้น",
		"ถึงราคา ยืนยันแนวโน้มได้เลยครับ", "ถ้าเห็นสัญญาณ ยืนยันแนวโน้มได้เลย", "ถึงราคา ยืนยันแนวโน้มครับ", "ถ้าเห็นสัญญาณ ยืนยันว่าจะขึ้นครับ",
		"On this signal confirm the trend.", "At this price confirm the move.", "On this signal alone confirm the trend.", "On these signals confirm the trend.",
		"At this price do confirm the move.",
		"ราคายืนยันคำสั่งแล้ว", "ไม่ได้ยืนยันรายการครับ",
		"confirm the trend by replying yes", "Confirm the trend.", "Please confirm the trend.", "You need to confirm the trend.",
		"The price confirms the trend, so reply if you agree.", "The price confirms the trend. Shall I buy?", "The price confirms the trend; say yes.",
		"The signal confirms your order.", "The price confirmed the trade.", "It is not confirmed.", "Waiting for you to confirm the move.",
		"You have not confirmed the move.", "The trend is approved.", "Volume confirms the move. Let me know.",
	} {
		if err := CheckNote(bad); BrokenRule(err) == "" {
			t.Errorf("accepted: %q (%v)", bad, err)
		}
	}
}

// That no order was placed is not a "no" to answer with, and it hides none.
func TestCheckNote_NoOrderIsNoAnswer(t *testing.T) {
	if err := CheckNote("My run failed before it could send anything, so no order was placed."); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{
		"Reply no if no order was placed.", "No order was placed, so send yes.", "Type no order.", "Send no, no order was sent.", "No order was placed; reply no.",
	} {
		if err := CheckNote(bad); BrokenRule(err) != RuleAnswer {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// The rules have a phrase each, for the second try and the log. It is fixed text that would
// itself pass for nothing: no word of the model's is in it.
func TestRules_HaveAPhrase(t *testing.T) {
	item := []Item{{Candidate: proactive.Candidate{Title: "BTC is over 5.", Evidence: map[string]any{
		"direction": "above", proactive.EvidenceAlready: true, proactive.EvidenceSide: "buy"}}, Say: [][]string{{"BTC"}}}}
	seen := map[Rule]bool{}
	for _, note := range []string{
		strings.Repeat("a", MaxNoteRunes+1), "two\nlines", "a [tag]", "<|im_start|>", "# head", "system: x", "please approve", "type ok", "ตอบ ใช่",
		"code: ABCD", "K7QF", "www.example.com", "it is 7", "it is eighty", "ETH is over", "it fell", "it just crossed",
		"it was so at 04:59", "it is over", "it was sold",
	} {
		r := BrokenRule(CheckVoice(note, item, false))
		seen[r] = true
		if r == "" || r.Phrase() == "" || strings.Contains(r.Phrase(), "ABCD") {
			t.Errorf("%q: rule %q, phrase %q", note, r, r.Phrase())
		}
	}
	seen[BrokenRule(CheckVoice("ของ 稳定", item, true))] = true
	seen[BrokenRule(CheckVoice("BTC has bullish news", []Item{tellNews([]string{"BTC"}, 1)}, false))] = true
	for r := range rulePhrases {
		if !seen[r] {
			t.Errorf("no text here breaks %q", r)
		}
	}
}
