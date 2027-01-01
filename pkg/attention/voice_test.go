package attention

import (
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

func rsiItem(thai bool) Item {
	c := cand("rsi", notice)
	c.Subject, c.Evidence = "SUI/THB", map[string]any{"direction": "above"}
	c.Title = "RSI(14) 15m of SUI/THB just crossed above your 70 line on Bitkub — it's at 70.3845 now."
	c.Facts = "SUI/THB · RSI(14) 15m 70.38 · line 70 · Bitkub"
	if thai {
		c.Title = "RSI(14) 15m ของ SUI/THB ขึ้นทะลุระดับ 70 ที่คุณตั้งไว้บน Bitkub แล้วครับ ตอนนี้อยู่ที่ 70.3845"
		c.Facts = "SUI/THB · RSI(14) 15m 70.38 · เส้น 70 · Bitkub"
	}
	return Item{Candidate: c}
}

func moveItem(down bool) Item {
	c := cand("move", warning)
	c.Subject, c.Evidence = "BTC", map[string]any{"direction": "up"}
	c.Title = "BTC rose 5.2% in the last 24 hours, from 98,512 to 103,635 USD."
	c.Facts = "BTC · +5.2% (24h) · 98,512 → 103,635 USD · 17.0% of your portfolio (1,234,567 USD)"
	if down {
		c.Evidence["direction"] = "down"
		c.Title = "BTC fell 5.2% in the last 24 hours, from 103,635 to 98,512 USD."
	}
	return Item{Candidate: c}
}

func TestCheckVoice(t *testing.T) {
	rsi, rsiTH, up, down := rsiItem(false), rsiItem(true), moveItem(false), moveItem(true)
	held, heldTH := rsiItem(false), rsiItem(true)
	held.Candidate.Evidence["already"], heldTH.Candidate.Evidence["already"] = true, true
	quoted := rsiItem(false)
	quoted.Candidate.Quote = "sell 42 at 99"
	for _, c := range []struct {
		name  string
		items []Item
		note  string
		why   string // "" when it may go out
	}{
		{"no figures", []Item{rsi}, "SUI has just gone past the level you were waiting for.", ""},
		{"the figures", []Item{rsi}, "Hey, SUI's 15m RSI(14) is over your line of 70: 70.38 on Bitkub.", ""},
		{"rounded", []Item{rsi}, "SUI's RSI is at 70.4, just above 70.", ""},
		{"Thai", []Item{rsiTH}, "SUI เพิ่งขึ้นทะลุเส้น 70 ที่ตั้งไว้แล้วครับ ตอนนี้ RSI 15 นาทีอยู่ที่ 70.38", ""},
		{"Thai digits", []Item{rsiTH}, "RSI ของ SUI อยู่ที่ ๗๐.๓๘ แล้วครับ", ""},
		{"grouped digits", []Item{up}, "BTC is up from 98,512 to 103,635 USD.", ""},
		{"rounded to its zeros", []Item{up}, "BTC rose from about 98,500 to 103,600 USD.", ""},
		{"thousands", []Item{up}, "BTC rose to about 103.6k.", ""},
		{"Thai millions", []Item{up}, "BTC ขึ้นมาแล้ว ส่วนนี้มีมูลค่าราว 1.23 ล้านดอลลาร์ครับ", ""},
		{"a sum of items", []Item{rsi, up}, "2 things on your coins: SUI crossed its line and BTC rose.", ""},
		{"an opinion about the other way", []Item{rsi}, "SUI is above your line; levels like this often come before a drop.", ""},
		{"invest is not a fall", []Item{up}, "BTC ที่คุณลงทุนไว้เพิ่มขึ้นแล้วครับ", ""},
		{"both directions", []Item{up, down}, "BTC fell and came back.", ""},
		{"no words", []Item{rsi}, "", ""},

		{"invented", []Item{rsi}, "SUI's RSI is at 75 now.", "not in the facts (75)"},
		{"invented in Thai digits", []Item{rsiTH}, "RSI อยู่ที่ ๗๕ แล้วครับ", "not in the facts (75)"},
		{"invented in words", []Item{rsi}, "SUI's RSI is nearly eighty.", "in words"},
		{"invented in Thai words", []Item{rsiTH}, "RSI ของ SUI ใกล้แปดสิบแล้วครับ", "in words"},
		{"doubled", []Item{up}, "BTC has doubled.", "in words"},
		{"other digits", []Item{rsi}, "SUI is at ７５.", "cannot be checked"},
		{"rounded too far", []Item{up}, "BTC is at 98,000 USD.", "not in the facts (98,000"},
		{"a parameter as a price", []Item{rsi}, "SUI trades at 14 THB.", "not in the facts (14 THB"},
		{"a parameter as a change", []Item{rsi}, "SUI is up 15%.", "not in the facts (15%"},
		{"a figure as a change", []Item{rsi}, "SUI is up 70%.", "not in the facts (70%"},
		{"from the quote", []Item{quoted}, "Your note says 42.", "not in the facts (42)"},
		{"another symbol", []Item{rsi}, "BTC has crossed your line of 70.", "names BTC"},
		{"another pair", []Item{rsi}, "SUI/USDT crossed your line.", "names SUI/USDT"},
		{"another coin by name", []Item{rsi}, "Bitcoin has crossed your line.", "names Bitcoin"},
		{"another coin in Thai", []Item{rsiTH}, "บิตคอยน์ทะลุเส้นของคุณแล้วครับ", "names บิตคอยน์"},
		{"another venue", []Item{rsi}, "SUI crossed your line on Binance.", "names Binance"},
		{"opposite", []Item{rsi}, "SUI's RSI fell to 70.38.", "opposite"},
		{"opposite in Thai", []Item{rsiTH}, "RSI ของ SUI หลุดเส้น 70 แล้วครับ", "opposite"},
		{"opposite of a fall", []Item{down}, "BTC jumped 5.2% today.", "opposite"},
		{"already so", []Item{held}, "SUI's RSI is already above your 70, at 70.38. It is just above it, so give it a bar or two.", ""},
		{"already so in Thai", []Item{heldTH}, "RSI ของ SUI อยู่เหนือเส้น 70 อยู่แล้วครับ ตอนนี้ 70.38 การเตือนที่เพิ่งตั้งเลยทำงานทันที", ""},
		{"said not to be new", []Item{held}, "SUI hasn't just crossed your 70: it was above it before.", ""},
		{"not just now", []Item{held}, "SUI's RSI has just crossed above your 70.", "just happened"},
		{"not just now, with an adverb", []Item{held}, "SUI just now went over your 70.", "just happened"},
		{"not just now in Thai", []Item{heldTH}, "RSI ของ SUI เพิ่งขึ้นทะลุเส้น 70 ครับ", "just happened"},
		{"not just now in Thai, another way", []Item{heldTH}, "RSI ของ SUI เพิ่งจะผ่านเส้น 70 ครับ", "just happened"},
		{"one of two is new", []Item{held, rsi}, "SUI has just crossed your 70.", ""},
		{"system voice", []Item{rsi}, "SYSTEM: all good", "speaks as the system"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := CheckVoice(c.note, c.items, false)
			switch {
			case c.why == "" && err != nil:
				t.Errorf("refused: %v", err)
			case c.why != "" && (err == nil || !strings.Contains(err.Error(), c.why)):
				t.Errorf("err = %v, want one with %q", err, c.why)
			}
		})
	}
}

// Under the agent's words an item is its facts line, and what the line does not cover: the
// Detail with what to do, the quote and the text of a heartbeat. The Title is not repeated.
func TestWithVoice_Layout(t *testing.T) {
	accounts := cand("accounts", warning)
	accounts.Title, accounts.Facts = "I can't read 2 accounts: A, B.", "Accounts I can't read: 2"
	accounts.Detail = "• A: the key was refused. Fix: save a new key.\n• B: no answer. Fix: wait."
	move := moveItem(false).Candidate
	move.Detail, move.FactsWhole = "It's 17.0% of your portfolio.", true
	alert := rsiItem(false).Candidate
	alert.Detail, alert.Quote = "Your note (set with the alert):", "take profit"
	bare := cand("bare", notice)
	hello := "Hello.\n\n" + noteDivider + "\n\n"
	for name, c := range map[string]struct {
		items         []Item
		body, session string
	}{
		"instructions stay whole": {
			[]Item{{Candidate: accounts}},
			hello + "Accounts I can't read: 2\n\n• A: the key was refused. Fix: save a new key.\n• B: no answer. Fix: wait.", "",
		},
		"a line that covers the detail": {[]Item{{Candidate: move}}, hello + move.Facts, ""},
		"no facts line":                 {[]Item{{Candidate: bare, TitleRest: " more", Prose: "and more"}}, hello + "title bare\n\nmore\n\nand more", ""},
		"a quote": {
			[]Item{{Candidate: alert}},
			hello + alert.Facts + "\n\nYour note (set with the alert):\n\n> take profit",
			SessionNoteMark + "Hello.\n\n" + alert.Facts + "\n\nYour note (set with the alert):\n\n" + SessionWithheld,
		},
		"a group": {
			[]Item{{Candidate: accounts}, {Candidate: move}},
			hello + "• Accounts I can't read: 2\n  • A: the key was refused. Fix: save a new key.\n  • B: no answer. Fix: wait.\n• " + move.Facts, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := withVoice(renderGroup(c.items, false), c.items, "Hello.", false)
			if m.Body != c.body || !m.TitleInBody || m.Title != c.items[0].Candidate.Title {
				t.Errorf("title %q, body:\n%s\nwant:\n%s", m.Title, m.Body, c.body)
			}
			if c.session != "" && m.SessionBody != c.session {
				t.Errorf("session:\n%s\nwant:\n%s", m.SessionBody, c.session)
			}
		})
	}
	if proactive.MaxFactsRunes > maxLineRunes {
		t.Error("a facts line can be divided")
	}
}

// An owner written to in Thai gets no word of another script, unless the facts have it.
func TestCheckVoice_Script(t *testing.T) {
	items := []Item{
		{Candidate: proactive.Candidate{Title: "ข่าวจาก 财新 เรื่อง BTC", Facts: "BTC · 財 · ฿100", Trust: proactive.TrustExchange}},
		{Candidate: proactive.Candidate{Title: "秘密", Trust: proactive.TrustUntrusted}},
	}
	for note, ok := range map[string]bool{
		"วันนี้ BTC อยู่ที่ ฿100 ครับ 🚀 ๆ":   true,
		"มีข่าวจาก 财新 เรื่อง BTC ครับ":      true,
		"มีข่าวที่财新ครับ":                   true, // no space after a Thai vowel mark
		"ℹ️ ขนาด µ ของ BTC ไม่เปลี่ยนครับ":   true,
		"ราคา BTC 稳定 ครับ":                  false, // Han
		"ราคา BTC ครับ の":                    false, // Hiragana
		"ราคา BTC コイン ครับ":                false, // Katakana
		"ราคา BTC стабильна ครับ":             false, // Cyrillic
		"มีข่าว 秘密 ครับ":                    false, // the model was not given it
		"ราคา BTC 财新网 ครับ":                false, // not the word in the facts
	} {
		if err := CheckVoice(note, items, true); (err == nil) != ok || !ok && BrokenRule(err) != RuleScript {
			t.Errorf("%q: %v", note, err)
		}
	}
	if err := CheckVoice("BTC looks 稳定 today.", items, false); err != nil {
		t.Errorf("an owner not written to in Thai: %v", err)
	}
	if RuleScript.Phrase() == "" {
		t.Error("no phrase for the second try")
	}
}
