package attention

import (
	"regexp"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// What the words may say of an order. A receipt is the one place where a wrong word costs
// money: an order that may be open, told as done, is one the owner does not look for.
//
// The rules know what became of the order from code (proactive.EvidenceOutcome) and look for
// the words that say another thing. They judge words, not sentences, and prefer to refuse:
// the full receipt goes out either way.

var (
	// Words that say that something was traded.
	reTraded = regexp.MustCompile(`(?i)\b(?:bought|sold|purchased|filled|executed|completed|succeeded|successful(?:ly)?|(?:went|gone) through)\b|` +
		`สำเร็จ|เรียบร้อย|(?:ซื้อ|ขาย)(?:\s?[A-Z0-9/.,]+\s?)*(?:ได้|ไป|ครบ)*แล้ว|(?:ซื้อ|ขาย)ได้\s?[0-9]|จับคู่(?:ได้|ไป|ครบ)*แล้ว`)
	// Words that say that an order went out.
	reOrdered = regexp.MustCompile(`(?i)\b(?:placed|sent|submitted)\b|ส่งคำสั่ง\S*แล้ว|(?:ซื้อ|ขาย)ให้แล้ว`)
	// Words that say that nothing was traded.
	reNoTrade = regexp.MustCompile(`(?i)\bno (?:order|trade|buy|sell|purchase)\b|\b(?:bought|sold|placed|sent)\snothing\b|` +
		`\bnothing\s(?:(?:was|is|got|has|been)\s){0,2}(?:bought|sold|placed|sent|traded|filled|executed)\b|\b(?:not|never|cannot|\w+n['\x{2019}]t)\s(?:\w+\s){0,2}(?:buy|bought|sell|sold|place|placed|fill|filled|execute|executed|send|sent|submit|submitted|go|gone|trade|traded|happen)\b|` +
		`\b(?:failed|refused|rejected|skipped)\b|ไม่(?:ได้)?(?:มี)?(?:การ)?(?:ซื้อ|ขาย|ส่ง|สั่ง)|ไม่มี(?:คำสั่ง|รายการ)|ไม่สำเร็จ|ล้มเหลว|ถูกปฏิเสธ|ถูกข้าม`)
	// What takes a claim back: a denial, a doubt, a condition or a part, to the end of its
	// clause, and the time a plan was due.
	reNoClaim = regexp.MustCompile(`(?i)\b(?:placed|sent|bought|sold)\s(?:no|nothing)\b[^.,;:!?]*|\b(?:not|no|nothing|never|without|cannot|unable|whether|if|until|before|once|may|might|could|would|partly|partially|\w+n['\x{2019}]t)\b[^.,;:!?]*|` +
		`\bfilled so far\b|จับคู่\S*\s?[0-9][0-9.,]*|(?:ไม่|อาจ|หรือไม่|ถ้า|หาก|ก่อน|จนกว่า|เมื่อ|บางส่วน)\S*|(?:ถึง|ครบ)(?:รอบ|เวลา|กำหนด)\S*`)

	// What is not done any more: the end of a plan, next to its last trade.
	reNoMore = regexp.MustCompile(`(?i)\b(?:won['\x{2019}]t|will\snot|will\sno\slonger)\s(?:\w+\s){0,2}(?:buy|sell|trade|place|order)\b(?:[^.,;:!?]*\b(?:again|more|anymore|longer)\b)?|\bno\s(?:more|further)\b[^.,;:!?]*|` +
		`(?:จะ)?ไม่(?:มี)?(?:การ)?(?:ซื้อ|ขาย|ส่งคำสั่ง|ส่ง|มีคำสั่ง)\S*(?:อีก|เพิ่ม|ต่อ)`)

	// An order by its side is a thing, and "คำสั่งซื้อแล้ว" says nothing of a purchase.
	reThaiOrder = regexp.MustCompile(`คำสั่ง(?:ซื้อ|ขาย)`)

	// The other side of a trade, once "ซื้อขาย" (trading) is taken out.
	reTrading = regexp.MustCompile(`ซื้อ\s?ขาย|ซื้อหรือขาย`)
	reBuys    = regexp.MustCompile(`(?i)\b(?:buy|buys|buying|bought|purchased?)\b|ซื้อ`)
	reSells   = regexp.MustCompile(`(?i)\b(?:sell|sells|selling|sold)\b|ขาย`)
)

// checkTrade refuses a note about an order that has the wrong side, or that does not say what
// became of it.
func checkTrade(note string, items []Item) error {
	for _, it := range items {
		plain := reTrading.ReplaceAllString(note, " ")
		side, _ := it.Candidate.Evidence[proactive.EvidenceSide].(string)
		if side == "buy" && reSells.MatchString(plain) || side == "sell" && reBuys.MatchString(plain) {
			return refuse(RuleTrade, "note has the wrong side of a %s order", side)
		}
		denied := reNoTrade.MatchString(reNoMore.ReplaceAllString(plain, " "))
		claims := reNoClaim.ReplaceAllString(reThaiOrder.ReplaceAllString(plain, "คำสั่ง"), " ")
		switch it.Candidate.Evidence[proactive.EvidenceOutcome] {
		case proactive.OutcomeDone:
			if denied {
				return refuse(RuleTrade, "note says that an order that filled did not")
			}
		case proactive.OutcomeNone:
			if !denied || reTraded.MatchString(claims) || reOrdered.MatchString(claims) {
				return refuse(RuleTrade, "note does not say that no order was placed")
			}
		case proactive.OutcomeOpen:
			if reTraded.MatchString(claims) {
				return refuse(RuleTrade, "note says that an order is done that is not known to be")
			}
		}
	}
	return nil
}
