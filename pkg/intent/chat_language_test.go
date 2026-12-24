package intent

import (
	"slices"
	"testing"
)

func TestChatLanguage(t *testing.T) {
	const (
		thai    = "พอร์ตวันนี้เป็นยังไงบ้าง"
		mixed   = "ดู BTC/USDT กับ ETH/USDT ให้หน่อย"
		english = "how is my portfolio doing today"
	)
	for name, tc := range map[string]struct {
		texts []string
		want  string
	}{
		"nothing":                           {nil, ""},
		"one Thai message":                  {[]string{thai}, LanguageThai},
		"Thai with tickers and English":     {[]string{mixed, mixed}, LanguageThai},
		"English":                           {[]string{english, english}, LanguageEnglish},
		"a pasted English text, Thai owner": {[]string{thai, english}, LanguageThai},
		"a pasted Thai text, English owner": {[]string{english, thai}, LanguageEnglish},
		"the owner changed language long ago": {
			append(slices.Repeat([]string{english}, 20), slices.Repeat([]string{thai}, 5)...), LanguageThai,
		},
		"commands do not count":     {[]string{thai, "/status now please", "/help me with this", "/list all plans"}, LanguageThai},
		"nor do texts without text": {[]string{thai, "👍", "123 456", "?? !!"}, LanguageThai},
		"nor do single Latin words": {[]string{thai, "ok", "BTC", "BTC/USDT", "yes", "thanks!"}, LanguageThai},
		"only those":                {[]string{"ok", "BTC", "/start", "👍"}, ""},
		"nor what a channel adds":   {[]string{"[image: photo] [file: my report.pdf]", "[voice]"}, ""},
		"a transcript does":         {[]string{"[voice: พอร์ตเป็นไงบ้าง]"}, LanguageThai},
		"an English transcript":     {[]string{"[voice: how is the portfolio]"}, LanguageEnglish},
		"nor a reply that quotes": {
			[]string{english, "[quoted assistant message from Bot]: ผมอ่านบัญชีไม่ได้ครับ\n\nwhy is that so", "[quoted message]: ข้อความ\n\nx", "[System: cron] งานเสร็จแล้ว"},
			LanguageEnglish,
		},
		"another script": {[]string{"你好 世界"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ChatLanguage(tc.texts); got != tc.want {
				t.Fatalf("ChatLanguage = %q, want %q", got, tc.want)
			}
		})
	}
}
