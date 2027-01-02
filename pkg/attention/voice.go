package attention

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Checks on the words the agent writes about the items of a message.
//
// The words lead the message and the owner may act on them, so they may not say more than
// the code's facts do. CheckVoice holds them to the items: the figures, the times, the symbols
// and the venues have to be there, a direction may not be the opposite of the item's, what was
// so already may not be told as if it had just happened, an order has the side and the outcome
// it had (checkTrade), and what an item says must be named (Item.Say) may not be left out. What it
// cannot check it does not claim to: a right number put to a wrong use passes, and so does a
// wrong direction next to a right one. The facts line under the words is always the code's.
//
// A text that fails is refused whole and never repaired; the template goes out instead.

// CheckVoice says whether note may lead a message about items. It is CheckNote and the
// comparison with the items' facts. thai says that the owner is written to in Thai, which
// also limits the scripts of the note (checkScript). An empty note passes.
func CheckVoice(note string, items []Item, thai bool) error {
	if err := CheckNote(note); err != nil {
		return err
	}
	note = strings.TrimSpace(note)
	if note == "" {
		return nil
	}
	if thai {
		if err := checkScript(note, items); err != nil {
			return err
		}
	}
	facts := itemsText(items)
	noteRest, factsRest, err := checkMoments(asciiDigits(note), asciiDigits(facts))
	if err != nil {
		return err
	}
	if err := checkFigures(noteRest, factsRest, len(items)); err != nil {
		return err
	}
	if err := checkNames(note, facts); err != nil {
		return err
	}
	if err := checkAlready(note, items); err != nil {
		return err
	}
	if err := checkDirection(note, items); err != nil {
		return err
	}
	if err := checkUnseen(note, items); err != nil {
		return err
	}
	if err := checkTrade(note, items); err != nil {
		return err
	}
	return checkSaid(note, items)
}

// checkScript refuses, in a note to an owner written to in Thai, a word with letters of a
// script other than Thai and Latin, unless the model was given that word. Common and
// Inherited letters (µ, ℹ, a length mark) belong to no script.
func checkScript(note string, items []Item) error {
	var told strings.Builder
	for _, it := range items {
		if it.Candidate.Trust != proactive.TrustUntrusted {
			told.WriteString(it.Candidate.Subject + "\n" + it.Candidate.Title + "\n" + it.Candidate.Facts + "\n")
		}
	}
	foreign := func(r rune) bool {
		return unicode.IsLetter(r) && !unicode.In(r, unicode.Thai, unicode.Latin, unicode.Common, unicode.Inherited)
	}
	words := strings.FieldsFunc(note, func(r rune) bool { return !foreign(r) && !unicode.IsMark(r) })
	for _, w := range words {
		w = strings.TrimLeftFunc(w, unicode.IsMark) // the mark of a Thai letter before the word
		if w != "" && !strings.Contains(told.String(), w) {
			return refuse(RuleScript, "note has a word of another script (%s)", w)
		}
	}
	return nil
}

// itemsText is all the code's text about items. The Quote is not in it: it came from
// outside and the model was not given it.
func itemsText(items []Item) string {
	var b strings.Builder
	for _, it := range items {
		for _, s := range []string{it.Candidate.Title, it.TitleRest, it.Candidate.Facts, it.Candidate.Detail, it.Prose, it.Candidate.Subject} {
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// figure is a number as it stands in a text.
type figure struct {
	text  string
	value float64
	step  float64 // the unit of its last written digit: 0.01 for 70.38, 100000 for 1.2 million
	pct   bool    // a percentage
	money bool    // an amount or a price: a currency stands next to it
	label bool    // the parameter of an indicator or a timeframe: the 14 and the 15 of RSI(14) 15m
}

const (
	currencyBefore = `[฿$]|USD\s?|THB\s?`
	unitAfter      = `เปอร์เซ็นต์|เปอร์เซนต์|percent|per cent|บาท|ดอลลาร์|dollars?|baht|USDT|USDC|USD|THB|[%฿$]`
)

var (
	// A number with the words and signs that give it its size and its kind.
	reFigure = regexp.MustCompile(`(` + currencyBefore + `)?([0-9][0-9,]*(?:\.[0-9]+)?)` +
		`(?:\s?(thousand|million|billion|พันล้าน|หมื่นล้าน|แสนล้าน|ล้าน|แสน|หมื่น|พัน|[kKMB]\b))?` +
		`(?:\s?(` + unitAfter + `))?`)

	// Numbers written in words. They cannot be compared, so they are refused.
	reNumberWords = regexp.MustCompile(`(?i)\b(?:eleven|twelve|(?:thir|four|fif|six|seven|eigh|nine)teen|twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety|hundreds?|thousands?|millions?|billions?|doubled|tripled|quadrupled|halved)\b|` +
		`(?:หนึ่ง|เอ็ด|สอง|ยี่|สาม|สี่|ห้า|หก|เจ็ด|แปด|เก้า|หลาย)(?:สิบ|ร้อย|พัน|หมื่น|แสน|ล้าน)|เท่าตัว`)

	multipliers = map[string]float64{
		"k": 1e3, "thousand": 1e3, "พัน": 1e3, "หมื่น": 1e4, "แสน": 1e5,
		"m": 1e6, "million": 1e6, "ล้าน": 1e6, "b": 1e9, "billion": 1e9, "พันล้าน": 1e9, "หมื่นล้าน": 1e10, "แสนล้าน": 1e11,
	}
)

// asciiDigits writes the Thai digits as 0-9.
func asciiDigits(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '๐' && r <= '๙' {
			return '0' + r - '๐'
		}
		return r
	}, s)
}

// figures are the numbers of s, which has 0-9 only (asciiDigits).
func figures(s string) []figure {
	var out []figure
	for _, m := range reFigure.FindAllStringSubmatchIndex(s, -1) {
		group := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return s[m[2*i]:m[2*i+1]]
		}
		num := strings.ReplaceAll(group(2), ",", "")
		v, err := strconv.ParseFloat(num, 64)
		if err != nil {
			continue
		}
		f := figure{text: strings.TrimSpace(s[m[0]:m[1]]), value: v, step: 1}
		if _, frac, ok := strings.Cut(num, "."); ok {
			f.step = math.Pow10(-len(frac))
		}
		if by, ok := multipliers[strings.ToLower(group(3))]; ok {
			f.value, f.step = f.value*by, f.step*by
		}
		switch unit := strings.ToLower(group(4)); {
		case unit == "%", strings.HasPrefix(unit, "เปอร์"), strings.HasPrefix(unit, "per"):
			f.pct = true
		case unit != "" || group(1) != "":
			f.money = true
		}
		before, after := s[:m[2*2]], s[m[2*2+1]:]
		f.label = strings.HasSuffix(before, "(") && len(before) > 1 && isLatin(before[len(before)-2]) ||
			after != "" && strings.IndexByte("mhdwM", after[0]) >= 0 && (len(after) == 1 || !isLatin(after[1]))
		out = append(out, f)
	}
	return out
}

func isLatin(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }

// checkFigures refuses a note with a number the facts do not have, both without their times
// and dates and with 0-9 only. n is how many items the
// message has, which a note may say.
func checkFigures(note, facts string, n int) error {
	for _, r := range note {
		if unicode.IsNumber(r) && (r < '0' || r > '9') {
			return refuse(RuleWords, "note writes a number with %q, which cannot be checked", r)
		}
	}
	have := figures(facts)
	for _, f := range figures(note) {
		if n > 1 && !f.pct && !f.money && f.value == float64(n) {
			continue
		}
		if !slices.ContainsFunc(have, f.from) {
			return refuse(RuleFigure, "note holds a number that is not in the facts (%s)", f.text)
		}
	}
	if w := reNumberWords.FindString(reFigure.ReplaceAllString(note, " ")); w != "" {
		return refuse(RuleWords, "note writes a number in words (%s)", w)
	}
	return nil
}

// from reports whether f is the fact's number, as it stands or sensibly rounded: to the last
// digit f writes, and by at most 5% of the number (70.38 is 70.4 or 70, and 0.6 is not 1);
// or to the zeros a whole f ends in, by at most 0.5% (98,512 is 98,500). A percentage has to come from a percentage and an
// amount from something that is neither a percentage nor an indicator's parameter; a bare
// number may come from any.
func (f figure) from(fact figure) bool {
	if f.pct && !fact.pct || f.money && (fact.pct || fact.label) {
		return false
	}
	off := math.Abs(f.value - fact.value)
	if off <= 1e-9*math.Max(1, fact.value) {
		return true
	}
	return off <= f.step/2*(1+1e-9) && off <= 0.05*fact.value || off <= f.zeros()/2 && off <= 0.005*fact.value
}

// zeros is the unit of the last digit of f that is not a zero, when f is a whole number:
// 100 for 98,500.
func (f figure) zeros() float64 {
	if f.value < 10 || f.value > 1e15 || f.value != math.Trunc(f.value) {
		return 0
	}
	z := 1.0
	for math.Mod(f.value, z*10) == 0 {
		z *= 10
	}
	return z
}

var (
	reTicker = regexp.MustCompile(`[A-Z][A-Z0-9]+`)
	rePair   = regexp.MustCompile(`\b[A-Z0-9]{2,}/[A-Z0-9]{2,}(?::[A-Z0-9]+)?`)

	// plainCapitals are words in capitals that name no asset and no venue.
	plainCapitals = map[string]bool{
		"USD": true, "THB": true, "USDT": true, "RSI": true, "EMA": true, "SMA": true, "MACD": true, "API": true, "IP": true,
		"DCA": true, "PNL": true, "OK": true, "AM": true, "PM": true, "UTC": true, "ICT": true, "FYI": true, "TP": true, "SL": true,
	}

	// knownNames are assets and venues people write by name, each with the forms that count
	// as having it in the facts. The list is short on purpose: it catches the slip a model
	// makes (Bitcoin for another coin, Binance for Bitkub), not every name there is.
	knownNames = []struct {
		re   *regexp.Regexp
		have []string
	}{
		{regexp.MustCompile(`(?i)\bbitcoin\b|บิตคอยน์|บิทคอยน์`), []string{"btc", "bitcoin"}},
		{regexp.MustCompile(`(?i)\bether(?:eum)?\b|อีเธอเรียม|อีเธอร์`), []string{"eth"}},
		{regexp.MustCompile(`(?i)\bsolana\b|โซลานา`), []string{"sol"}},
		{regexp.MustCompile(`(?i)\bripple\b|ริปเปิล`), []string{"xrp"}},
		{regexp.MustCompile(`(?i)\bdogecoin\b|โดชคอยน์`), []string{"doge"}},
		{regexp.MustCompile(`(?i)\bcardano\b|คาร์ดาโน`), []string{"ada"}},
		{regexp.MustCompile(`(?i)\bbitkub\b|บิทคับ`), []string{"bitkub"}},
		{regexp.MustCompile(`(?i)\bbinance\b|ไบแนนซ์`), []string{"binance"}},
		{regexp.MustCompile(`(?i)\bokx\b`), []string{"okx"}},
		{regexp.MustCompile(`(?i)\bbybit\b`), []string{"bybit"}},
		{regexp.MustCompile(`(?i)\bkucoin\b`), []string{"kucoin"}},
		{regexp.MustCompile(`(?i)\bcoinbase\b`), []string{"coinbase"}},
		{regexp.MustCompile(`(?i)\bkraken\b`), []string{"kraken"}},
		{regexp.MustCompile(`(?i)\bsettrade\b`), []string{"settrade"}},
		{regexp.MustCompile(`(?i)\bwebull\b`), []string{"webull"}},
	}
)

// checkNames refuses a note that names an asset, a pair or a venue the facts do not name.
func checkNames(note, facts string) error {
	upper, lower := strings.ToUpper(facts), strings.ToLower(facts)
	for _, p := range rePair.FindAllString(note, -1) {
		if !strings.Contains(upper, p) {
			return refuse(RuleName, "note names %s, which is not in the facts", p)
		}
	}
	known := map[string]bool{}
	for _, t := range reTicker.FindAllString(facts, -1) {
		known[t] = true
	}
	for _, t := range reTicker.FindAllString(note, -1) {
		if !known[t] && !plainCapitals[t] {
			return refuse(RuleName, "note names %s, which is not in the facts", t)
		}
	}
	for _, n := range knownNames {
		if w := n.re.FindString(note); w != "" && !slices.ContainsFunc(n.have, func(s string) bool { return strings.Contains(lower, s) }) {
			return refuse(RuleName, "note names %s, which is not in the facts", w)
		}
	}
	return nil
}

// checkSaid refuses a note that leaves out what an item says has to be in it. Of a thing that
// is done it has to be said outright: "it was not closed" does not say that it was.
func checkSaid(note string, items []Item) error {
	for _, it := range items {
		text := note
		if it.Candidate.Evidence[proactive.EvidenceOutcome] == proactive.OutcomeDone {
			text = reNoClaim.ReplaceAllString(note, " ")
		}
		for _, forms := range it.Say {
			if !slices.ContainsFunc(forms, func(form string) bool { return names(text, form) }) {
				return refuse(RuleLeftOut, "note leaves out %s", strings.Join(forms, " or "))
			}
		}
	}
	return nil
}

// names reports whether note has form as a word of its own, in capitals or not, or is one of
// the ways people write an asset or a venue of that name (knownNames).
func names(note, form string) bool {
	low, form := strings.ReplaceAll(strings.ToLower(note), "\u2019", "'"), strings.ToLower(form)
	for _, n := range knownNames {
		if slices.Contains(n.have, form) && n.re.MatchString(note) {
			return true
		}
	}
	joins := func(s string, i, j int) bool { return i >= 0 && j < len(s) && isWord(s[i]) && isWord(s[j]) }
	for from := 0; form != ""; {
		i := strings.Index(low[from:], form)
		if i < 0 {
			return false
		}
		i += from
		if end := i + len(form); !joins(low, i-1, i) && !joins(low, end-1, end) {
			return true
		}
		from = i + 1
	}
	return false
}

func isWord(b byte) bool { return isLatin(b) || b >= '0' && b <= '9' }

var (
	// Words that say a thing went up or down, or stands above or below. Only past forms in
	// English: "it could drop" next to a rise is an opinion, not a contradiction. Thai ลง
	// and ขึ้น alone are not here: they end words of every other meaning (ลงทุน, มากขึ้น).
	reUp   = regexp.MustCompile(`(?i)\b(?:rose|risen|climbed|jumped|surged|soared|rallied|gained|above)\b|พุ่ง|ปรับขึ้น|เพิ่มขึ้น|ขึ้นทะลุ|ทะลุขึ้น|ขึ้นเหนือ|ขึ้นมา|ขึ้นไป|เหนือ|สูงกว่า`)
	reDown = regexp.MustCompile(`(?i)\b(?:fell|fallen|dropped|declined|slid|plunged|crashed|tumbled|sank|lost|below)\b|ร่วง|ดิ่ง|ลดลง|ปรับลง|ลงต่ำ|ทะลุลง|ตกลงมา|ลงมา|ลงไป|หลุด|ต่ำกว่า`)
)

// checkDirection refuses a note that has only words of the opposite direction. It judges
// only when every item has one and the same direction, so that the words can be about
// nothing else.
func checkDirection(note string, items []Item) error {
	dir := 0
	for _, it := range items {
		if unseen(it.Candidate) {
			continue // see checkUnseen
		}
		d := directionOf(it.Candidate)
		if d == 0 || dir != 0 && d != dir {
			return nil
		}
		dir = d
	}
	up, down := reUp.MatchString(note), reDown.MatchString(note)
	if dir > 0 && down && !up || dir < 0 && up && !down {
		return refuse(RuleDirection, "note says the opposite of the direction in the facts")
	}
	return nil
}

// reJustNow is a claim that a value went over its line a moment ago. "Just above" is where
// it stands, and "เพิ่งตั้ง" is about the alert, so the word needs a verb of moving.
var reJustNow = regexp.MustCompile(`(?i)\b(?:just|newly|freshly)(?:\s+now)?\s+(?:crossed|broke|broken|moved|gone|went|passed|pushed|climbed|risen|rose|jumped|hit|reached|touched|fell|fallen|dropped|slipped|slid|dipped|sank|come|came)\b|` +
	`เพิ่ง(?:จะ|ได้)?\s*(?:ขึ้น|ตัด|ทะลุ|ข้าม|พุ่ง|แตะ|ผ่าน|เกิน|ลง|หลุด|ร่วง|ตก|ต่ำ|เหนือ)|เมื่อกี้|เมื่อสักครู่`)

// reNotJustNow is the same said not to be so.
var reNotJustNow = regexp.MustCompile(`(?i)(?:\bnot|n['\x{2019}]t)\s+just\b|(?:ไม่ได้|ไม่ใช่)\s*เพิ่ง`)

// checkAlready refuses a note that says it has just happened when the condition of every
// item held before anybody looked (proactive.EvidenceAlready). Next to an item that did just
// happen the words can be about that one, and pass.
func checkAlready(note string, items []Item) error {
	for _, it := range items {
		if held, _ := it.Candidate.Evidence[proactive.EvidenceAlready].(bool); !held {
			return nil
		}
	}
	if w := reJustNow.FindString(reNotJustNow.ReplaceAllString(note, " ")); w != "" {
		return refuse(RuleAlready, "note says it just happened (%s), and it was so already", w)
	}
	return nil
}

// directionOf is 1 for a candidate about a rise, -1 for a fall and 0 when it has none.
func directionOf(c proactive.Candidate) int {
	switch c.Evidence["direction"] {
	case "above", "up":
		return 1
	case "below", "down":
		return -1
	}
	if _, ok := c.Evidence["drawdown_pct"]; ok {
		return -1
	}
	return 0
}
