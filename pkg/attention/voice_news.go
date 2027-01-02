package attention

import (
	"regexp"
	"slices"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// News in the words of a model.
//
// The agent is told which assets there is news on and how many items, and nothing of what
// the articles say. So its words may not say it either: which way it points, how much it
// matters or what happened would be a guess that reads as a report.

// evidenceUnseen marks an item whose content the model has not been told.
const evidenceUnseen = "content_unseen"

func unseen(c proactive.Candidate) bool { return c.Evidence[evidenceUnseen] == true }

var (
	// What happened, how it looks and how much it matters: the classes a news item has.
	reNewsClaim = regexp.MustCompile(`(?i)\b(?:hack\w*|exploit\w*|stolen|breach\w*|delist\w*|listing|listed on|regulat\w*|lawsuit|sued|banned|` +
		`earnings|partnership\w*|partnered|macro\w*|positive|negative|neutral|bullish|bearish|(?:good|bad) news|(?:high|medium|low|big|major) impact)\b|` +
		`แฮ็?ก|โจรกรรม|ถูกขโมย|เพิกถอน|จดทะเบียน|ลิสต์|กฎระเบียบ|กำกับดูแล|ฟ้อง|แบน|ผลประกอบการ|พันธมิตร|ร่วมมือ|เศรษฐกิจมหภาค|` +
		`(?:เป็น|เชิง|ด้าน)(?:บวก|ลบ|กลาง)|ข่าว(?:ดี|ร้าย)|ผลกระทบ`)
	// Movement that reUp and reDown leave out, since beside a figure it may be an opinion.
	reMoving = regexp.MustCompile(`(?i)\b(?:rising|falling|dropping|surging|plunging|sliding|(?:is|are|was|were|went|gone) (?:up|down))\b|ราคา(?:ขึ้น|ลง)`)
	// Words of place that point at the message and not at a price.
	rePlace = regexp.MustCompile(`(?i)\b(?:above|below)\b|นอกเหนือ|` +
		// scrolling down to read, and news that has "come up"
		`เลื่อนลง(?:ไป|มา)?|ลง(?:ไป|มา)(?:อ่าน|ดู)|` +
		`ข่าว(?:ใหม่)?(?:\s?(?:ของ|เกี่ยวกับ))?(?:\s?(?:และ\s?|,\s?)?[A-Z0-9]+)*\s?ขึ้นมา`)
	// What an account or a source that went away is said to be.
	reLostTouch = regexp.MustCompile(`(?i)\blost\b|\b(?:is|was|were|went|gone) down\b|หลุด`)
)

// checkUnseen refuses a note that says something of news the model was not told, unless
// an item it was told says it.
func checkUnseen(note string, items []Item) error {
	var told strings.Builder
	news, moved, connection := false, false, false
	for _, it := range items {
		c := it.Candidate
		switch {
		case c.Trust == proactive.TrustUntrusted:
		case unseen(c):
			news = true
		default:
			told.WriteString(c.Subject + "\n" + c.Title + "\n" + c.Facts + "\n")
			moved = moved || directionOf(c) != 0 || strings.Contains(c.Facts, "%") // a change of its own
			connection = connection || c.TriggerID == string(wording.Connection)
		}
	}
	if !news {
		return nil
	}
	have := strings.ToLower(told.String())
	claims := reNewsClaim.FindAllString(note, -1)
	if slices.ContainsFunc(claims, func(w string) bool { return !strings.Contains(have, strings.ToLower(w)) }) {
		return refuse(RuleUnseen, "note says what is in the news, which was not told")
	}
	if moved {
		return nil // the words may be about that item
	}
	rest := rePlace.ReplaceAllString(note, " ")
	if connection {
		rest = reLostTouch.ReplaceAllString(rest, " ")
	}
	if reUp.MatchString(rest) || reDown.MatchString(rest) || reMoving.MatchString(rest) {
		return refuse(RuleUnseen, "note says which way something went, and the news was not told")
	}
	return nil
}
