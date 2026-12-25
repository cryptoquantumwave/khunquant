package attention

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Clock times and dates in the words of a model.
//
// "04:59" is a time and not the figures 4 and 59: a digest is full of them, and their digits
// would vouch for any number near. So a time or a date of the words has to be one of the
// facts', whole, and neither counts as a figure. A day said in words ("last night") is not
// checked: the line under the words has the time.

var (
	// 04:59, 4:59 PM, and 04.59 where น. or AM/PM says that it is a time.
	reTime = regexp.MustCompile(`(?i)\b([0-9]{1,2}):([0-9]{2})\b(?:\s?([ap])\.?m\b\.?)?|\b([0-9]{1,2})\.([0-9]{2})\s?(?:น\.|([ap])\.?m\b\.?)`)
	// A whole hour: 5 AM, 22 น.
	reHour = regexp.MustCompile(`(?i)\b([0-9]{1,2})\s?(?:น\.|นาฬิกา|([ap])\.?m\b\.?)`)
	// Times in words and in the Thai spoken count. They cannot be compared, so they are refused.
	reClockWords = regexp.MustCompile(`(?i)\b(?:noon|midnight|o['\x{2019}]?clock)\b|เที่ยงคืน|เที่ยงวัน|` +
		`(?:หนึ่ง|สอง|สาม|สี่|ห้า|หก|เจ็ด|แปด|เก้า|สิบ|เอ็ด|[0-9])\s?(?:ทุ่ม|โมง)|ตี\s?(?:หนึ่ง|สอง|สาม|สี่|ห้า)`)

	// English months are matched with their capital: "70 may still rise" is not a date.
	reDate = regexp.MustCompile(`\b([0-9]{1,2})(?:st|nd|rd|th)?\s?(?:of\s)?(` + monthNames + `)|\b(` + monthNames + `)\s?([0-9]{1,2})(?:st|nd|rd|th)?\b`)
)

const monthNames = `\b(?:Jan(?:uary)?|Feb(?:ruary)?|Mar(?:ch)?|Apr(?:il)?|May|June?|July?|Aug(?:ust)?|Sept?(?:ember)?|Oct(?:ober)?|Nov(?:ember)?|Dec(?:ember)?)\b|` +
	`ม\.ค\.|ก\.พ\.|มี\.ค\.|เม\.ย\.|พ\.ค\.|มิ\.ย\.|ก\.ค\.|ส\.ค\.|ก\.ย\.|ต\.ค\.|พ\.ย\.|ธ\.ค\.|` +
	`มกราคม|กุมภาพันธ์|มีนาคม|เมษายน|พฤษภาคม|มิถุนายน|กรกฎาคม|สิงหาคม|กันยายน|ตุลาคม|พฤศจิกายน|ธันวาคม`

var (
	englishMonths  = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	longThaiMonths = []string{"มกราคม", "กุมภาพันธ์", "มีนาคม", "เมษายน", "พฤษภาคม", "มิถุนายน", "กรกฎาคม", "สิงหาคม", "กันยายน", "ตุลาคม", "พฤศจิกายน", "ธันวาคม"}
)

// month is 1 to 12 for one of monthNames.
func month(name string) int {
	name = strings.ToLower(name)
	if i := slices.Index(thaiMonths[:], name); i >= 0 {
		return i + 1
	}
	if i := slices.Index(longThaiMonths, name); i >= 0 {
		return i + 1
	}
	return slices.Index(englishMonths, name[:min(3, len(name))]) + 1
}

// clock is the minute of the day of an hour and a minute, with "a" or "p" of a 12-hour time.
func clock(hour, minute, half string) int {
	h, _ := strconv.Atoi(hour)
	m, _ := strconv.Atoi(minute)
	switch strings.ToLower(half) {
	case "a":
		h %= 12
	case "p":
		h = h%12 + 12
	}
	return h*60 + m
}

// moments are the times (minutes of the day) and the dates (month*100+day) of s, which has
// 0-9 only, and s without them.
func moments(s string) (times, dates []int, rest string) {
	for _, m := range reTime.FindAllStringSubmatch(s, -1) {
		times = append(times, clock(m[1]+m[4], m[2]+m[5], m[3]+m[6]))
	}
	rest = reTime.ReplaceAllString(s, " ; ")
	for _, m := range reDate.FindAllStringSubmatch(rest, -1) {
		day, _ := strconv.Atoi(m[1] + m[4])
		dates = append(dates, month(m[2]+m[3])*100+day)
	}
	return times, dates, reDate.ReplaceAllString(rest, " ; ")
}

// checkMoments refuses a note with a time or a date the facts do not have, and returns the
// note and the facts without them, for the check of the figures.
func checkMoments(note, facts string) (noteRest, factsRest string, err error) {
	if w := reClockWords.FindString(note); w != "" {
		return "", "", refuse(RuleTime, "note writes a time in words (%s)", w)
	}
	haveTimes, haveDates, factsRest := moments(facts)
	times, dates, noteRest := moments(note)
	for _, m := range reHour.FindAllStringSubmatch(noteRest, -1) {
		times = append(times, clock(m[1], "0", m[2]))
	}
	noteRest = reHour.ReplaceAllString(noteRest, " ; ")
	for _, t := range times {
		if !slices.Contains(haveTimes, t) {
			return "", "", refuse(RuleTime, "note holds a time that is not in the facts (%02d:%02d)", t/60, t%60)
		}
	}
	for _, d := range dates {
		if !slices.Contains(haveDates, d) {
			return "", "", refuse(RuleTime, "note holds a date that is not in the facts (day %d of month %d)", d%100, d/100)
		}
	}
	return noteRest, factsRest, nil
}
