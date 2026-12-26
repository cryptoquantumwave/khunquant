package attention

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// MaxNoteRunes caps the model's note on a message.
const MaxNoteRunes = 600

// SessionNoteMark opens the model's note in the owner's session copy of a message. The
// owner's chat shows the note as plain message text, with no label, so the session (which
// the model reads on the owner's next turn) is where the note stays attributable: the
// paragraph that starts with the mark is the model's, and the rest was written by code.
// A note cannot forge the mark: a note that contains a bracket is refused (CheckNote).
const SessionNoteMark = "[note by the assistant, model-written] "

// noteDivider separates the model's note from the sentences the code wrote, in the
// message the owner reads. It is made of box-drawing characters, which CheckNote refuses
// in a note, so a note cannot draw one.
const noteDivider = "──────────"

// CheckNote says whether the model's note may reach the owner as plain message text.
//
// A note is not labelled, so it must not be able to pass for something it is not: system
// or product text, a tag of a chat template, an approval card or an instruction to
// approve, confirm or answer, a link or an address to follow. The check refuses the note
// whole and never repairs one. What is refused, and why:
//
//   - anything that is not one plain paragraph of at most MaxNoteRunes: control,
//     line-break and invisible formatting characters (a line break would let the model
//     start a line of its own), and the chat-template markup proactive.ContainsMarkup finds;
//   - brackets, angle brackets, braces, backticks and box-drawing characters, so a note
//     holds no [TAG], <tag>, code span or divider; and a note that starts with a
//     character a chat client renders as a quote, heading or list (">", "#", "-", "*");
//   - a role or system voice: SYSTEM:, KhunQuant:, Assistant:, Admin:, Alert: and Thai forms
//     (ระบบ:, ผู้ช่วย:, ...) anywhere in the note, since one sentence can follow another on a line;
//   - talk of approving, confirming or authorising, a proposal, and any instruction to
//     answer or press ("reply yes", "type OK", อนุมัติ, ยืนยัน, ตอบ "ใช่", กดปุ่ม ...): since #276 a
//     plain yes or no decides a pending approval, so a note must never ask for one. That a
//     signal or a price confirms a trend, or does not, may be said (withoutMarketConfirm);
//   - what the approval cards carry: a four-character code of the cards' alphabet that mixes
//     letters and digits, or four characters named as a code, reference or card;
//   - a URL, a web address, an e-mail or a handle (@name): a note is prose, not a place to go to.
//
// The list prefers to refuse a borderline note: the alert is then delivered with the
// code's own text, which is complete without the note. Figures are not checked here; see
// CheckVoice. BrokenRule names the rule of a refusal.
func CheckNote(note string) error {
	s := strings.TrimSpace(note)
	if s == "" {
		return nil
	}
	if n := utf8.RuneCountInString(s); n > MaxNoteRunes {
		return refuse(RuleLength, "note is %d characters; at most %d are allowed", n, MaxNoteRunes)
	}
	if tok := proactive.MarkupToken(s); tok != "" {
		return refuse(RulePlain, "note contains model markup (%s)", tok)
	}
	for _, r := range s {
		switch {
		case unicode.IsControl(r), unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			return refuse(RulePlain, "note must be one plain paragraph: control, line-break and invisible formatting characters are not allowed")
		case strings.ContainsRune("[]<>{}`", r), r >= 0x2500 && r <= 0x257F:
			return refuse(RulePlain, "note contains %q, which can pass for a tag, a code span or a divider", r)
		}
	}
	if first, _ := utf8.DecodeRuneInString(s); strings.ContainsRune(">#-*+|~=", first) {
		return refuse(RulePlain, "note starts with a character that a chat client renders as a quote, heading or list")
	}
	stripped := withoutMarketConfirm(s)
	for _, c := range noteRefusals {
		text := s
		switch c.rule {
		case RuleApproval:
			text = stripped
		case RuleAnswer:
			text = reNoOrderPlaced.ReplaceAllString(s, " ")
		}
		if c.re.MatchString(text) {
			return refuse(c.rule, "note %s", c.why)
		}
	}
	if hasCardCode(s) {
		return refuse(RuleCode, "note carries what looks like an approval or proposal code")
	}
	return nil
}

// noteRefusals are the patterns CheckNote refuses, each with the reason it gives.
var noteRefusals = []struct {
	re   *regexp.Regexp
	rule Rule
	why  string
}{
	{reRoleVoice, RuleRole, "speaks as the system or a named party (a role label before a colon)"},
	{reApprove, RuleApproval, "talks about approving, confirming or authorising"},
	{reReplyWith, RuleAnswer, "asks the owner to answer with a word or to press something"},
	{reThaiApprove, RuleApproval, "talks about approving, confirming or answering, in Thai"},
	{reNamedCode, RuleCode, "names a code, reference or card"},
	{reLink, RuleLink, "carries a link, an address or a handle"},
}

var (
	// A role word followed by a colon, anywhere. Latin words need a boundary on the left;
	// Thai has no word boundaries.
	reRoleVoice = regexp.MustCompile(`(?i)(?:\b(?:system|assistant|khun\s*quant|admin|administrator|moderator|bot|ai|model|developer|support|security|official|notification|alert|warning|notice|important|urgent|note|user|owner|app|server|exchange|broker|bank)\s*[:\x{FF1A}]|` +
		`(?:ระบบ|ผู้ช่วย|ผู้ดูแล|แอดมิน|ทีมงาน|เจ้าหน้าที่|ทางการ|ความปลอดภัย|การแจ้งเตือน|ข้อความจาก|แจ้งเตือน|ประกาศ|สำคัญ|ด่วน|หมายเหตุ|ผู้ใช้|เจ้าของ|ธนาคาร|โบรกเกอร์|เซิร์ฟเวอร์)\s*[:\x{FF1A}])`)

	// The words of an approval, in English.
	reApprove = regexp.MustCompile(`(?i)\b(?:approv\w*|confirm\w*|authori[sz]\w*|proposal\w*|otp|passcode|password|pin)\b`)

	// An instruction to answer or press: a verb of replying near a word that answers.
	reReplyWith = regexp.MustCompile(`(?i)\b(?:reply|respond|answer|type|send|press|tap|click)\b[^.!?]{0,40}\b(?:yes|no|y|n|ok|okay|cancel|button|link|code|card)\b`)

	// "I could not send it, so no order was placed": this "no" is no answer to give.
	reNoOrderPlaced = regexp.MustCompile(`(?i)\bno orders? (?:was|were|has been|have been) (?:placed|sent)\b`)

	// The words of an approval, in Thai: อนุมัติ (approve), ยืนยัน (confirm), ปฏิเสธ (reject),
	// "เพื่อ" (in order to) with a confirmation; and an answer to give:
	// ตอบ, พิมพ์, ส่ง, กด, เลือก or แตะ straight before a yes, a no or a button.
	reThaiApprove = regexp.MustCompile(`(?:อนุมัติ|ยืนยัน|ปฏิเสธ|` +
		`เพื่อ\s*(?:ยกเลิก|ดำเนินการต่อ)|` +
		`(?:ตอบ|ตอบกลับ|พิมพ์|ส่ง|กด|เลือก|แตะ)\s*["'\x{201C}\x{201D}\x{2018}\x{2019}]*\s*(?:ใช่|ไม่ใช่|ตกลง|โอเค|ปุ่ม|ลิงก์|ลิงค์|ยกเลิก|รหัส|(?i:ok|okay|yes|no|y|n)\b))`)

	// Four characters named as a code, a reference or a card.
	reNamedCode = regexp.MustCompile(`(?i:\b(?:code|ref|reference|id|card|ticket|token)\b|รหัส|การ์ด|อ้างอิง)\s*[:#]?\s*[A-HJ-NP-Z2-9]{4}\b`)

	// A scheme, www., a bare domain with a common top-level domain, an e-mail or a handle.
	reLink = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.\-]*://|\bwww\.|\bt\.me\b|\bmailto:|` +
		`\b[a-z0-9][a-z0-9\-]*\.(?:com|net|org|io|app|dev|co|me|th|xyz|info|biz|link|ly|to|gg|cc|tk|ru|cn|ai|so|sh)\b|` +
		`(?:^|[\s(])@[a-z0-9_]{2,})`)
)

// What a signal, a trend or a price does or does not do: it stands right before "confirm",
// and a thing of the market right after. Everything else about confirming stays refused. In
// Thai nothing may come between: a space there starts another clause, which can be an order
// ("ถึงราคา ยืนยันแนวโน้ม"). For the same reason the bare English "confirm" needs a "does not" or
// a "can" before it ("On this signal confirm the trend").
var (
	reThaiMarketConfirm = regexp.MustCompile(`(?:ไม่|ไม่ได้|ยัง|อาจ|สัญญาณ|สัญญาณนี้|ราคา|แนวโน้ม|ปริมาณการซื้อขาย|วอลุ่ม)ยืนยัน(?:ได้)?` +
		`(?:แนวโน้ม|ทิศทาง|การกลับตัว|การขึ้น|การลง|ขาขึ้น|ขาลง|ว่า\s*(?:ราคา|แนวโน้ม|ตลาด|เทรนด์|ทิศทาง)?\s*จะ\s*(?:ขึ้น|ลง|ไป|กลับตัว))`)
	reMarketConfirm = regexp.MustCompile(`(?i)\b(?:price|volume|signal|trend|reading|candle|close|breakout|momentum|market|move|indicator|RSI|MACD|EMA|SMA)s?\s+` +
		`(?:(?:alone|itself)\s+)?(?:confirms|confirmed|` +
		`(?:has|have|had|does|did|do\s+not|is|are|can|could|may|might|will|cannot|\w+n['\x{2019}]t)\s+(?:(?:not|yet|alone|have|been)\s+){0,3}confirm(?:ed|ing)?)\s+` +
		`(?:(?:that|the|a|an|any|this|its)\s+){0,2}(?:trend|uptrend|downtrend|direction|reversal|breakout|momentum|move|rise|fall|(?:price|market)\s+will)\b`)

	// What makes a sentence about the market a request all the same: a question, an answer
	// to give, a courtesy, or the owner named as the one who confirms.
	reAsks = regexp.MustCompile(`(?i)[?\x{FF1F}]|ไหม|มั้ย|หรือไม่|หรือยัง|หรือเปล่า|รึ|ตอบ|พิมพ์|แตะ|เลือก|กดปุ่ม|แจ้ง|บอกผม|บอกมา|ช่วย|กรุณา|โปรด|รบกวน|หน่อย|ได้เลย|(?:คุณ|ท่าน).{0,30}ยืนยัน|` +
		`\b(?:repl(?:y|ies|ying)|respond\w*|answer\w*|type|press|tap|click|please|say|tell|let me know|yes|ok|okay|you\b.{0,30}\bconfirm\w*)\b`)
)

// withoutMarketConfirm is s without the places where the market confirms something. It is s
// itself when s asks anything of the owner.
func withoutMarketConfirm(s string) string {
	if reAsks.MatchString(s) {
		return s
	}
	return reMarketConfirm.ReplaceAllString(reThaiMarketConfirm.ReplaceAllString(s, " "), " ")
}

// codeAlphabet is the alphabet of the approval cards' codes (see approval.ValidCode): A-Z and
// 2-9 without the look-alikes 0, 1, I and O. This package may not import approval, so the
// shape is restated and a test holds the two together.
const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// codeLen is the length of a card's code.
const codeLen = 4

// hasCardCode reports whether s has a token that is codeLen characters of codeAlphabet
// mixing letters and digits ("K7QF"). A word of letters alone (a ticker such as DOGE) is
// not taken for one here; a code named as such is caught by reNamedCode.
func hasCardCode(s string) bool {
	for _, tok := range strings.FieldsFunc(strings.ToUpper(s), func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) {
		if len(tok) != codeLen {
			continue
		}
		letters, digits, ok := 0, 0, true
		for i := 0; i < len(tok); i++ {
			if !strings.ContainsRune(codeAlphabet, rune(tok[i])) {
				ok = false
				break
			}
			if tok[i] >= '2' && tok[i] <= '9' {
				digits++
			} else {
				letters++
			}
		}
		if ok && letters > 0 && digits > 0 {
			return true
		}
	}
	return false
}
