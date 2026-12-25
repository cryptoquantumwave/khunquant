package sweep

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// What code says of a sweep's changes when no model is asked (Config.ByCode), and when the
// model failed too often over them.
//
// Nobody judges here whether a change is worth a message, so the bar is higher than the noise
// floor. What clears it: the portfolio's total, or the price of something the owner holds,
// moved by SpeakMove; a holding known to be worth MinHolding of the portfolio came (one without
// a price is dust, or a token somebody sent) or went (one whose worth is no longer known
// counts: the log keeps the amount and not the value); a futures position was opened, closed or
// changed in size; and, while no trigger tells the owner, an account or a source of data that
// cannot be read any more. What never does: the price of something that is only watched, the
// total of a class, a detector's signal, a plan's next run, and a fill or a plan's new status,
// which come with a message of their own. While nothing clears the bar the mark stays, so that
// smaller changes add up, as noise does.
const (
	SpeakMove  = 0.05
	MinHolding = 0.01
	// echo is how long after code told of a move of the portfolio the prices of what is in it
	// that went the same way count as told: an hourly close is logged up to an hour after the
	// snapshot that already had the move, and would bring it up again.
	echo = 2 * time.Hour
	// maxSummaryLines bounds the message; the rest are counted.
	maxSummaryLines = 5
)

// Summary is one message about what changed, written by code.
type Summary struct {
	// Key names its content: the same changes give the same key.
	Key string
	// Title is one sentence with the largest change, Detail a line for each other one.
	Title, Detail string
	// Facts is all of it in one line, "" when that is too long.
	Facts     string
	Subject   string
	Direction string // "up" or "down" when it is about one move
	Severity  proactive.Severity
	Trust     proactive.Trust

	portfolio string // "up" or "down" when the portfolio's own move is in it
}

// finding is one change in words.
type finding struct {
	key       string // the change and its new value
	en, says  string // the sentence in English, for Match, and in the owner's language
	fact      string
	subject   string
	direction string
	rank      float64 // the larger goes first
	speaks    bool    // it clears the bar
	trust     proactive.Trust
}

// view is what the summary of a sweep is written with.
type view struct {
	thai         bool
	zone         *time.Location
	since        time.Time
	held         func(asset string) bool                           // whether the owner holds enough of it to care
	worth        func(asset string, qty float64) (yes, known bool) // whether that much of it is
	accountsTold bool
	echoes       string // the way of a move that code told of a moment ago, see echo
}

func (v view) pick(en, th string) string {
	if v.thai {
		return th
	}
	return en
}

// findings are the changes of d that code has words for. One asset watched at two venues is
// one finding, the larger move.
func (v view) findings(d worldmodel.Diff) []finding {
	var out []finding
	prices := map[string]int{} // base asset: index in out
	for _, c := range d.Changes {
		f, ok := v.finding(c)
		if !ok {
			continue
		}
		f.key, f.trust = fmt.Sprintf("%s|%s|%v", c.Subject, c.Key, c.New), c.Trust
		if strings.HasPrefix(c.Subject, "price:") {
			if i, again := prices[f.subject]; again {
				if f.rank > out[i].rank {
					out[i] = f
				}
				continue
			}
			prices[f.subject] = len(out)
		}
		out = append(out, f)
	}
	accounts := slices.ContainsFunc(out, func(f finding) bool { return strings.HasPrefix(f.key, "portfolio|missing_accounts|") })
	out = slices.DeleteFunc(out, func(f finding) bool { // the same said twice
		return accounts && strings.HasPrefix(f.key, "source:"+worldmodel.PortfolioSource+"|")
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].rank > out[j].rank })
	return out
}

func (v view) finding(c worldmodel.Change) (f finding, ok bool) {
	was, wasOK := number(c.Old)
	now, nowOK := number(c.New)
	set := func(rank float64, speaks bool, en, th, fact string) (finding, bool) {
		f.rank, f.speaks, f.en, f.says, f.fact = rank, speaks, en, v.pick(en, th), fact
		return f, true
	}
	// moved is a value that went from was to now.
	moved := func(who, whoTH, unit string, speaks bool, rank float64) (finding, bool) {
		if !wasOK || !nowOK || was == 0 {
			return f, false
		}
		by := (now - was) / math.Abs(was)
		if math.Abs(by) < NoiseFloor {
			return f, false
		}
		f.direction = "up"
		verb, verbTH, to := "rose", "เพิ่มขึ้น", "เป็น"
		if by < 0 {
			f.direction, verb, verbTH, to = "down", "fell", "ลดลง", "เหลือ"
		}
		p := percent(math.Abs(by))
		return set(rank+math.Min(math.Abs(by), 9), speaks && math.Abs(by) >= SpeakMove,
			strings.TrimSpace(fmt.Sprintf("%s %s %s, from %s to %s %s", who, verb, p, amount(was), amount(now), unit)),
			strings.TrimSpace(fmt.Sprintf("%s %s %s จาก %s %s %s %s", whoTH, verbTH, p, amount(was), to, amount(now), unit)),
			fmt.Sprintf("%s · %s%s · %s → %s %s", v.pick(who, whoTH), map[string]string{"up": "+", "down": "-"}[f.direction], p, amount(was), amount(now), unit))
	}
	kind, rest, _ := strings.Cut(c.Subject, ":")
	switch {
	case c.Subject == "portfolio" && c.Key == "total_usd":
		f.subject = "portfolio"
		return moved("your portfolio", "พอร์ตของคุณ", "USD", true, 50)
	case c.Subject == "portfolio" && c.Key == "missing_accounts":
		if !nowOK || now <= was || v.accountsTold {
			return f, false
		}
		n := strconv.Itoa(int(now))
		f.subject = "portfolio"
		left := "are"
		if n == "1" {
			left = "is"
		}
		return set(60, true, n+" of your accounts can't be read and "+left+" left out of your total",
			"อ่านไม่ได้ "+n+" บัญชี ยอดรวมของพอร์ตจึงยังไม่นับส่วนนี้", v.pick("accounts not read: "+n, "อ่านไม่ได้ "+n+" บัญชี"))
	case kind == "price" && c.Key == "close_1h":
		_, symbol, _ := strings.Cut(rest, ":")
		base, quote, _ := strings.Cut(symbol, "/")
		quote, _, _ = strings.Cut(quote, ":")
		if f.subject = symbolBase(symbol); f.subject == "" || !v.held(f.subject) {
			return f, false
		}
		return moved(safeWord(base, maxSummaryNameRunes), safeWord(base, maxSummaryNameRunes), safeWord(quote, 8), true, 40)
	case kind == "position":
		venue, asset, _ := strings.Cut(rest, ":")
		worth, known := v.worth(asset, max(was, now))
		name, at := safeWord(asset, maxSummaryNameRunes), safeWord(venue, maxSummaryNameRunes)
		f.subject = symbolBase(asset)
		switch {
		case c.Old == nil && nowOK:
			return set(30, worth, fmt.Sprintf("a new holding appeared, %s %s at %s", amount(now), name, at),
				fmt.Sprintf("มี %s %s เข้ามาใหม่ที่ %s", amount(now), name, at), fmt.Sprintf(v.pick("new: %s %s (%s)", "เข้าใหม่: %s %s (%s)"), amount(now), name, at))
		case c.New == nil && wasOK:
			return set(30, worth || !known, fmt.Sprintf("there is no %s at %s any more, it was %s", name, at, amount(was)),
				fmt.Sprintf("%s ไม่อยู่ที่ %s แล้ว เดิมมี %s", name, at, amount(was)), fmt.Sprintf(v.pick("gone: %s (%s)", "หายไป: %s (%s)"), name, at))
		}
	case kind == "futures":
		_, symbol, _ := strings.Cut(rest, ":")
		who := strings.TrimSpace(safeWord(symbol, maxSummaryNameRunes) + " " + safeWord(c.Key, 12))
		f.subject = symbolBase(symbol)
		unit := v.pick("contracts", "สัญญา")
		switch {
		case c.Old == nil && nowOK:
			return set(35, true, "the "+who+" was opened, "+amount(now)+" contracts", "เปิด "+who+" "+amount(now)+" สัญญา", who+" · "+v.pick("opened", "เปิด")+" · "+amount(now)+" "+unit)
		case c.New == nil && wasOK:
			return set(35, true, "the "+who+" was closed, it was "+amount(was)+" contracts", "ปิด "+who+" แล้ว เดิม "+amount(was)+" สัญญา", who+" · "+v.pick("closed", "ปิดแล้ว"))
		case wasOK && nowOK:
			return set(35, true, fmt.Sprintf("the size of the %s went from %s to %s contracts", who, amount(was), amount(now)),
				fmt.Sprintf("ขนาดของ %s เปลี่ยนจาก %s เป็น %s สัญญา", who, amount(was), amount(now)), who+" · "+amount(was)+" → "+amount(now)+" "+unit)
		}
	case kind == "order" && c.Key == "fill":
		_, symbol, _ := strings.Cut(rest, ":")
		var side, unit string
		var qty float64
		s, _ := c.New.(string)
		n, _ := fmt.Sscan(s, &side, &qty, &unit)
		name, what := safeWord(symbol, maxSummaryNameRunes), safeWord(side, 4)
		if n >= 2 {
			what += " " + amount(qty)
		}
		if n == 3 && unit != "@" && unit != "at" {
			what += " " + safeWord(unit, 12)
		}
		f.subject = symbolBase(symbol)
		return set(20, false, "an order was filled, "+name+": "+what, "คำสั่งจับคู่แล้ว "+name+": "+what, name+" · "+what)
	case kind == "plan" && c.Key == "status":
		id, _ := c.New.(string)
		family, n, _ := strings.Cut(rest, ":")
		name, status := strings.ToUpper(safeWord(family, 8))+" "+safeWord(n, 12), strings.ReplaceAll(safeWord(id, 24), "_", " ")
		return set(15, false, "the status of plan "+name+" is now "+status, "สถานะของแผน "+name+" ตอนนี้คือ "+status, name+" · "+status)
	case kind == "source" && c.Key == "state":
		if s, _ := c.New.(string); s != "degraded" || v.accountsTold {
			return f, false
		}
		name := safeWord(rest, maxSummaryNameRunes)
		return set(55, true, "a source of data can't be read now: "+name, "ตอนนี้อ่านแหล่งข้อมูลหนึ่งไม่ได้: "+name, v.pick("not read: ", "อ่านไม่ได้: ")+name)
	}
	return f, false
}

// percent is a share as a percentage with one decimal.
func percent(v float64) string { return strconv.FormatFloat(v*100, 'f', 1, 64) + "%" }

// amount is a number as a person reads it: whole above a thousand, otherwise four significant
// digits, with commas.
func amount(v float64) string {
	s := strconv.FormatFloat(v, 'f', 0, 64)
	if a := math.Abs(v); a < 1000 && a > 0 {
		s = strconv.FormatFloat(v, 'f', max(3-int(math.Floor(math.Log10(a))), 0), 64)
		if strings.Contains(s, ".") {
			s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
		}
	}
	whole, frac, _ := strings.Cut(s, ".")
	for i := len(whole) - 3; i > 0 && whole[i-1] != '-'; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if frac != "" {
		return whole + "." + frac
	}
	return whole
}

var thaiMonths = [...]string{"ม.ค.", "ก.พ.", "มี.ค.", "เม.ย.", "พ.ค.", "มิ.ย.", "ก.ค.", "ส.ค.", "ก.ย.", "ต.ค.", "พ.ย.", "ธ.ค."}

func (v view) when() string {
	t := v.since
	if v.zone != nil {
		t = t.In(v.zone)
	}
	month := t.Format("Jan")
	if v.thai {
		month = thaiMonths[t.Month()-1]
	}
	return strconv.Itoa(t.Day()) + " " + month + " " + t.Format("15:04")
}

// summarise writes the message about d, less what a trigger has already decided (topics, by the
// rule of Filter, for each change on its own). told is how many changes that left out.
//
// all takes every change code has words for, for a range of changes that a model was to judge
// and could not; when none of them clears the bar the message is Info, which waits for the
// digest. Without it only what clears the bar is said. ok is false when nothing is.
func (v view) summarise(d worldmodel.Diff, topics []Topic, all bool) (s Summary, told int, ok bool) {
	var fs []finding
	s.Severity = proactive.SeverityInfo
	for _, f := range v.findings(d) {
		if !f.speaks && !all {
			continue
		}
		if f.direction != "" && f.direction == v.echoes && strings.HasPrefix(f.key, "price:") {
			told++
			continue
		}
		if kept, _ := Filter([]proactive.Decision{{Kind: proactive.DecideNotify, Text: f.en}}, topics); len(kept) == 0 {
			told++
			continue
		}
		if f.speaks {
			s.Severity = proactive.SeverityNotice
			if f.subject == "portfolio" && f.direction != "" {
				s.portfolio = f.direction
			}
		}
		fs = append(fs, f)
	}
	if len(fs) == 0 {
		return Summary{}, told, false
	}
	sort.SliceStable(fs, func(i, j int) bool { return fs[i].speaks && !fs[j].speaks })
	sum := sha256.New()
	s.Trust = fs[0].trust
	var lines, facts []string
	for i, f := range fs {
		fmt.Fprintln(sum, f.key)
		s.Trust = proactive.MinTrust(s.Trust, f.trust)
		if i < maxSummaryLines {
			facts = append(facts, f.fact)
			if i > 0 {
				lines = append(lines, "• "+f.says)
			}
		}
	}
	if n := len(fs) - maxSummaryLines; n > 0 {
		lines = append(lines, fmt.Sprintf(v.pick("• and %d more", "• และอีก %d เรื่อง"), n))
	}
	s.Key = "summary:" + hex.EncodeToString(sum.Sum(nil)[:6])
	s.Title = fmt.Sprintf(v.pick("Since %s, %s.", "ตั้งแต่ %s %s ครับ"), v.when(), fs[0].says)
	s.Detail, s.Subject = strings.Join(lines, "\n"), fs[0].subject
	if s.Facts = strings.Join(facts, " · "); len([]rune(s.Facts)) > proactive.MaxFactsRunes || len(fs) > maxSummaryLines {
		s.Facts = ""
	}
	if len(fs) == 1 {
		s.Direction = fs[0].direction
	}
	return s, told, true
}

// view is what the summary of the changes since a time is written with, from what the portfolio
// holds now. While nothing is known of the portfolio everything counts as held.
func (r *Runner) view(since time.Time, accountsTold bool) view {
	v := view{since: since, accountsTold: accountsTold, held: func(string) bool { return true }, worth: func(string, float64) (bool, bool) { return true, false }}
	if st := r.cfg.State; r.cfg.Now().Sub(st.movedAt) < echo {
		v.echoes = st.moved
	}
	if r.cfg.Thai != nil {
		v.thai = r.cfg.Thai()
	}
	if r.cfg.Zone != nil {
		v.zone = r.cfg.Zone()
	}
	if r.cfg.Portfolio == nil {
		return v
	}
	pv, ok := r.cfg.Portfolio()
	if !ok || pv.TotalUSD <= 0 {
		return v
	}
	value, unit := map[string]float64{}, map[string]float64{}
	for _, p := range pv.Positions {
		base := symbolBase(p.Asset)
		if base == "" {
			continue
		}
		value[base] += p.Value
		if p.Qty > 0 && p.Value > 0 {
			unit[base] = p.Value / p.Qty
		}
	}
	futures := map[string]bool{}
	if r.cfg.Futures != nil {
		for _, f := range r.cfg.Futures() {
			futures[symbolBase(f.Symbol)] = true
		}
	}
	v.held = func(asset string) bool { return futures[asset] || value[asset] >= MinHolding*pv.TotalUSD }
	v.worth = func(asset string, qty float64) (bool, bool) {
		u, known := unit[symbolBase(asset)]
		return qty*u >= MinHolding*pv.TotalUSD, known
	}
	return v
}
