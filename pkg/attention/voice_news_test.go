package attention

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Beside news the words may still say what the other items say.
func TestCheckVoice_BesideNews(t *testing.T) {
	news := tellNews([]string{"BTC"}, 1)
	item := func(trigger, facts, direction string) Item {
		it := Item{Candidate: proactive.Candidate{TriggerID: trigger, Facts: facts, Trust: proactive.TrustSystem}}
		if direction != "" {
			it.Candidate.Evidence = map[string]any{"direction": direction}
		}
		return it
	}
	eth := item("alerts", "ETH · +6.0% in 1h", "up")
	webull := item("connection", "Can't read: main (Webull) since 01:40", "")
	news = tellNews([]string{"BTC", "SUI"}, 2)
	for _, tc := range []struct {
		note string
		with []Item
		ok   bool
	}{
		{"ETH rose 6% and there is news on BTC.", []Item{eth}, true},
		{"ETH fell and there is news on BTC.", []Item{eth}, false}, // the news vouches for no direction
		{"ETH rose and the BTC news is bearish.", []Item{eth}, false},
		{"Webull หลุดไปตั้งแต่ 01:40 ครับ และมีข่าว BTC", []Item{webull}, true},
		{"I lost Webull at 01:40. There is news on BTC, see below.", []Item{webull}, true},
		{"Webull has been gone since 01:40 and BTC fell.", []Item{webull}, false},
		{"นอกเหนือจากนั้นมีข่าว BTC ครับ", nil, true},
		{"The details on BTC are below.", nil, true},
		{"BTC went up.", nil, false},
		// Pointing at what is under the words, and ordinary ways of saying there is news.
		{"เลื่อนลงไปอ่านสรุปด้านล่างได้ครับ", nil, true},
		{"BTC ลงมาครับ", nil, false},
		{"ลองลงไปดูลิงก์ข่าวของ SUI ได้ครับ", nil, true},
		{"SUI ลงไปครับ", nil, false},
		{"มีข่าว BTC ขึ้นมาครับ", nil, true},
		{"มีข่าวเกี่ยวกับ BTC และ SUI ขึ้นมาครับ", nil, true},
		{"ราคาขึ้นมาครับ มีข่าว BTC", nil, false},
		{"มีข่าว BTC และ SUI ครับ สรุปอยู่ด้านล่าง", nil, true},
		{"เช้านี้มีข่าวเกี่ยวกับ SUI เข้ามาครับ ถ้าว่างลองอ่านดูได้เลย", nil, true},
		{"เมื่อคืนมีข่าวของ BTC เข้ามาครับ สรุปกับลิงก์อยู่ข้างล่างนี้", nil, true},
		{"นอกจากเรื่องอื่นแล้ว ยังมีข่าว BTC ให้อ่านต่อครับ", nil, true},
		{"ระหว่างที่คุณพักอยู่ มีข่าวของสินทรัพย์ที่ผมตามให้ คือ BTC กับ SUI ครับ", nil, true},
		{"ผมรวมข่าว BTC ไว้ให้แล้วครับ ลองเปิดลิงก์อ่านรายละเอียดได้", nil, true},
		// An outage beside the news may be said to be down; a price may not.
		{"Webull was down from 01:40, and there is news on BTC.", []Item{webull}, true},
		{"Webull was down and BTC fell.", []Item{webull}, false},
		{"BTC was down.", nil, false},
	} {
		err := CheckVoice(tc.note, append([]Item{news}, tc.with...), false)
		if (err == nil) != tc.ok {
			t.Errorf("%q: %v", tc.note, err)
		}
	}
}

// The fact about the news is a facts line however many assets there are.
func TestTellNews_FitsAFactsLine(t *testing.T) {
	var assets []string
	for i := range maxDigestItems {
		assets = append(assets, fmt.Sprintf("ABCDEFGHIJ%02d", i))
	}
	got := tellNews(assets, maxDigestItems).Candidate.Facts
	if utf8.RuneCountInString(got) > proactive.MaxFactsRunes || !strings.Contains(got, assets[0]) ||
		!strings.Contains(got, " more (12 items)") {
		t.Errorf("%d: %s", utf8.RuneCountInString(got), got)
	}
}
