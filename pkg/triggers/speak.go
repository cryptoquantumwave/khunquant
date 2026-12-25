package triggers

import (
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The words and numbers of the messages the owner reads.
//
// Every figure in a message is written here, by code, from trigger data; the model never
// writes or restates one. The text is meant to read as the assistant talking to the owner:
// whole sentences, numbers as a person writes them (thousands separators, decimals that
// suit the size, the currency once), and no internal vocabulary (no tier, no "line 10.0%",
// no "·" chains: those are for the facts line under the agent's own words, see factsLine).
// A tier may choose a word ("a sharp drop" against "a drop"); it is never
// shown as a number.
//
// Thai sentences end with the polite particle ครับ, as the assistant does in chat.

// say picks the English or the Thai form.
func say(thai bool, en, th string) string {
	if thai {
		return th
	}
	return en
}

// groupThousands puts a comma between groups of three digits of the integer part of s,
// which is a plain decimal number as strconv writes it ("-1234567.5" gives
// "-1,234,567.5").
func groupThousands(s string) string {
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	intPart, frac, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	n := len(intPart)
	for i := 0; i < n; i++ {
		if i > 0 && (n-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(intPart[i])
	}
	if hasFrac {
		b.WriteString("." + frac)
	}
	return b.String()
}

// fmtFixed writes v with at most prec decimals, without trailing zeros and with
// thousands separators. A number that is not finite is written "n/a": no caller means
// to show one.
func fmtFixed(v float64, prec int) string {
	if !finite(v) {
		return "n/a"
	}
	s := strconv.FormatFloat(v, 'f', prec, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "" || s == "-" || s == "-0" {
		s = "0"
	}
	return groupThousands(s)
}

// fmtPrice is a price or an indicator value: two decimals from 1,000 up, four from 1,
// eight below ("98,500", "3,450.25", "1.2346", "0.00001234").
func fmtPrice(v float64) string {
	switch a := math.Abs(v); {
	case a >= 1000:
		return fmtFixed(v, 2)
	case a >= 1:
		return fmtFixed(v, 4)
	}
	return fmtFixed(v, 8)
}

// fmtMoney is an amount of money, or a price in dollars: whole units from 1,000 up
// ("324,208"), two decimals from 1, four from a cent, eight below.
func fmtMoney(v float64) string {
	switch a := math.Abs(v); {
	case a >= 1000:
		return fmtFixed(v, 0)
	case a >= 1:
		return fmtFixed(v, 2)
	case a >= 0.01:
		return fmtFixed(v, 4)
	}
	return fmtFixed(v, 8)
}

// fmtExact writes a number the owner chose (a line, a threshold) with every decimal they
// gave it, and thousands separators.
func fmtExact(v float64) string {
	if !finite(v) {
		return "n/a"
	}
	return groupThousands(strconv.FormatFloat(v, 'f', -1, 64))
}

// moneyUSD is an amount in US dollars, the currency named once at the end.
func moneyUSD(v float64) string { return fmtMoney(v) + " USD" }

// pctText is a percentage to one decimal, with separators.
func pctText(v float64) string {
	if !finite(v) {
		return "n/a"
	}
	return groupThousands(strconv.FormatFloat(v, 'f', 1, 64)) + "%"
}

// withBaht writes a price as ฿3,065,440 when the pair is quoted in baht, and as a plain
// number otherwise (the pair's name already says the quote currency).
func withBaht(symbol, num string) string {
	if quoteOf(symbol) == "THB" {
		return "฿" + num
	}
	return num
}

// capFirst upper-cases the first letter of s.
func capFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if r[0] >= 'a' && r[0] <= 'z' {
		r[0] -= 'a' - 'A'
	}
	return string(r)
}

var providerNames = map[string]string{
	"binance": "Binance", "okx": "OKX", "bybit": "Bybit", "bitkub": "Bitkub", "kucoin": "KuCoin",
	"coinbase": "Coinbase", "kraken": "Kraken", "settrade": "Settrade", "webull": "Webull",
	"gateio": "Gate.io", "htx": "HTX", "bitget": "Bitget", "mexc": "MEXC",
}

// providerName is how the owner writes an exchange's name.
func providerName(id string) string {
	if n, ok := providerNames[strings.ToLower(id)]; ok {
		return n
	}
	return capFirst(id)
}

var thaiMonths = [...]string{"ม.ค.", "ก.พ.", "มี.ค.", "เม.ย.", "พ.ค.", "มิ.ย.", "ก.ค.", "ส.ค.", "ก.ย.", "ต.ค.", "พ.ย.", "ธ.ค."}

// whenText writes a moment as the owner reads one: "3 Dec 15:04 ICT", with the year added
// when it is not the year of now. The time is in t's own zone, which it names: a reminder
// can be set in a zone that is not the one the owner is in now.
func whenText(thai bool, t, now time.Time) string {
	month := t.Format("Jan")
	if thai {
		month = thaiMonths[t.Month()-1]
	}
	out := strconv.Itoa(t.Day()) + " " + month
	if t.Year() != now.In(t.Location()).Year() {
		out += " " + strconv.Itoa(t.Year())
	}
	out += " " + t.Format("15:04")
	if thai {
		out += " น."
	}
	return out + " " + t.Format("MST")
}

// When is a moment as whenText writes it, for the messages code writes elsewhere.
func When(thai bool, t, now time.Time) string { return whenText(thai, t, now) }

// minutes is a duration as a whole number of minutes.
func minutes(d time.Duration) string { return fmtFixed(float64(int(d/time.Minute)), 0) }

// durationText is a length of time as a person says it: minutes below two hours,
// then hours, and days from a day up, to one decimal.
func durationText(thai bool, d time.Duration) string {
	if d < 2*time.Hour {
		return minutes(d) + say(thai, " min", " นาที")
	}
	v, one, many, th := d.Hours(), "hour", "hours", "ชั่วโมง"
	if d >= 24*time.Hour {
		v, one, many, th = d.Hours()/24, "day", "days", "วัน"
	}
	n := fmtFixed(v, 1)
	switch {
	case thai:
		return n + " " + th
	case n == "1":
		return n + " " + one
	}
	return n + " " + many
}

// windowText says the span a move was measured over.
func windowText(thai bool, window string) string {
	switch window {
	case "1h":
		return say(thai, "in the last hour", "ในช่วง 1 ชั่วโมงที่ผ่านมา")
	case "24h":
		return say(thai, "in the last 24 hours", "ใน 24 ชั่วโมงที่ผ่านมา")
	}
	return say(thai, "over "+window, "ในช่วง "+window)
}

// leftOutText says how many accounts that cannot be read are not in the figures.
func leftOutText(thai bool, n int) string {
	if thai {
		return "ตัวเลขนี้ไม่รวม " + strconv.Itoa(n) + " บัญชีที่อ่านไม่ได้ครับ"
	}
	if n == 1 {
		return "That leaves out 1 account that can't be read."
	}
	return "That leaves out " + strconv.Itoa(n) + " accounts that can't be read."
}

// assetsText counts assets: "1 asset", "3 assets".
func assetsText(thai bool, n int) string {
	if thai {
		return strconv.Itoa(n) + " สินทรัพย์"
	}
	if n == 1 {
		return "1 asset"
	}
	return strconv.Itoa(n) + " assets"
}

// clipTitle keeps a title inside the registry's bound (MaxTitleBytes): a candidate over it is
// refused, and a refused alert is a lost alert. Only a title made of long names chosen from
// outside (a 64-character pair and an account) can reach it; it is cut at a letter, with an
// ellipsis.
func clipTitle(s string) string {
	if len(s) <= MaxTitleBytes {
		return s
	}
	cut := MaxTitleBytes - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " ") + "…"
}
