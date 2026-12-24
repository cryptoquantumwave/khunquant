package triggers

import (
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// The longest names there can be still give notices the registry takes: a refused
// candidate is a notice nobody reads.
func TestAccountNotices_LongestNamesFitTheBounds(t *testing.T) {
	long := strings.Repeat("ก", 21) // 63 bytes, the most DisplayAccountKey shows
	var accounts []string
	classes := map[string]perception.FailureClass{}
	for _, p := range []string{"settrade", "webull", "binanceth", "bitkub", "okx", "binance", "mt5"} {
		key := p + "/" + long
		accounts = append(accounts, key)
		classes[key] = perception.FailKeyRejected
	}
	for _, lang := range []string{"en", "th"} {
		cfg := PortfolioConfig{Language: func() string { return lang }}
		tr := &dataStale{cfg: cfg}
		for _, n := range []int{1, 2, len(accounts)} {
			for _, c := range []struct {
				name string
				err  error
			}{
				{"out", checkCandidate(KindDataStale, tr.accountsOutCandidate(accounts[:n], classes, 1, noon))},
				{"back", checkCandidate(KindDataStale, tr.accountsBackCandidate(accounts[:n], 1, noon))},
			} {
				if c.err != nil {
					t.Errorf("%s %s %d accounts: %v", lang, c.name, n, c.err)
				}
			}
		}
		got := tr.accountsOutCandidate(accounts, classes, 1, noon).Detail
		if !strings.Contains(got, "• ") || !strings.Contains(got, say(lang == "th", "more.", "และอีก")) {
			t.Errorf("%s: no line or no closing line:\n%s", lang, got)
		}
	}
}

func TestDurationText(t *testing.T) {
	for d, want := range map[time.Duration][2]string{
		12 * time.Minute:   {"12 min", "12 นาที"},
		119 * time.Minute:  {"119 min", "119 นาที"},
		2 * time.Hour:      {"2 hours", "2 ชั่วโมง"},
		12 * time.Hour:     {"12 hours", "12 ชั่วโมง"},
		150 * time.Minute:  {"2.5 hours", "2.5 ชั่วโมง"},
		24 * time.Hour:     {"1 day", "1 วัน"},
		36 * time.Hour:     {"1.5 days", "1.5 วัน"},
		7 * 24 * time.Hour: {"7 days", "7 วัน"},
	} {
		if got := [2]string{durationText(false, d), durationText(true, d)}; got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

func TestSpeak_DrawdownRebaseNoticeNamesAccounts(t *testing.T) {
	pf := worldmodel.PortfolioView{DayDate: "2026-03-10", Missing: []string{"okx/OKX Main"}}
	for _, tc := range []struct {
		cfg           PortfolioConfig
		accounts      int
		title, detail string
	}{
		{
			PortfolioConfig{}, 5,
			"I can't judge portfolio changes reliably today: which accounts I can read keeps changing.",
			"The valuation baseline was reset 5 times today, and drawdown alerts need a steady baseline.\n" +
				"Left out right now: OKX Main (OKX).",
		},
		{
			thaiCfg(), 5,
			"วันนี้ผมยังตัดสินการเปลี่ยนแปลงของพอร์ตได้ไม่แน่นอนครับ เพราะบัญชีที่อ่านได้เปลี่ยนไปมา",
			"จุดเปรียบเทียบมูลค่าถูกตั้งใหม่ 5 ครั้งวันนี้ และการแจ้งเตือนการลดลงของพอร์ตต้องใช้จุดเปรียบเทียบที่คงที่ครับ\n" +
				"ตอนนี้ยังไม่รวม: OKX Main (OKX) ครับ",
		},
		{
			PortfolioConfig{}, 2,
			"I can't judge portfolio changes reliably today: " +
				"which accounts I can read and which assets can be priced keep changing.",
			"The valuation baseline was reset 5 times today, and drawdown alerts need a steady baseline.\n" +
				"Left out right now: OKX Main (OKX).",
		},
		{
			thaiCfg(), 2,
			"วันนี้ผมยังตัดสินการเปลี่ยนแปลงของพอร์ตได้ไม่แน่นอนครับ เพราะทั้งบัญชีที่อ่านได้และสินทรัพย์ที่ตีราคาได้เปลี่ยนไปมา",
			"จุดเปรียบเทียบมูลค่าถูกตั้งใหม่ 5 ครั้งวันนี้ และการแจ้งเตือนการลดลงของพอร์ตต้องใช้จุดเปรียบเทียบที่คงที่ครับ\n" +
				"ตอนนี้ยังไม่รวม: OKX Main (OKX) ครับ",
		},
	} {
		c := mustDrawdown(t, tc.cfg).rebaseNotice(pf, 5, tc.accounts, noon)
		if c.Title != tc.title || c.Detail != tc.detail {
			t.Errorf("title %q\ndetail %q", c.Title, c.Detail)
		}
		if err := checkCandidate(KindDrawdown, c); err != nil {
			t.Error(err)
		}
	}
}

// One account of each class, as the owner reads it.
func TestSpeak_AccountNoticeGoldenPerClass(t *testing.T) {
	const (
		otherEN = "\nI'm still watching your other accounts. Portfolio figures leave this one out."
		otherTH = "\nบัญชีอื่นผมยังดูให้อยู่ครับ ยอดพอร์ตจะไม่รวมบัญชีนี้"
	)
	for _, tc := range []struct {
		account, name, en, th string
		class                 perception.FailureClass
	}{
		{
			"okx/OKX Main", "OKX Main (OKX)",
			"the API key was refused. Fix: check its expiry and allowed IPs, or save a new key in the console.",
			"API key ใช้ไม่ได้ วิธีแก้: ตรวจวันหมดอายุและ IP ที่อนุญาต หรือใส่ key ใหม่ในคอนโซล",
			perception.FailKeyRejected,
		},
		{
			"webull/main", "main (Webull)",
			"the login has expired. Fix: ask me in chat to reconnect Webull, then approve it in the app.",
			"การเข้าสู่ระบบหมดอายุ วิธีแก้: บอกผมในแชทให้เชื่อมต่อ Webull ใหม่ แล้วกดอนุมัติในแอป",
			perception.FailNeedsReauth,
		},
		{
			"okx/b", "b (OKX)",
			"the login has expired. Fix: sign in to this account again.",
			"การเข้าสู่ระบบหมดอายุ วิธีแก้: เข้าสู่ระบบบัญชีนี้ใหม่",
			perception.FailNeedsReauth,
		},
		{
			"settrade/SET Main", "SET Main (Settrade)",
			"access is refused for this user. Fix: ask the exchange or broker to allow API access.",
			"ผู้ใช้นี้ไม่ได้รับอนุญาต วิธีแก้: ติดต่อกระดานเทรดหรือโบรกเกอร์ให้เปิดสิทธิ์ใช้ API",
			perception.FailNotPermitted,
		},
		{
			"bitkub/1", "1 (Bitkub)",
			"too many requests. Fix: stop other programs using the same key.",
			"เรียกใช้ถี่เกินไป วิธีแก้: ปิดโปรแกรมอื่นที่ใช้ API key เดียวกัน",
			perception.FailRateLimited,
		},
		{
			"binance/main", "main (Binance)",
			"the exchange isn't answering. Fix: it usually clears by itself; if it doesn't, check this device's internet.",
			"กระดานเทรดไม่ตอบกลับ วิธีแก้: มักหายเอง ถ้ายังไม่หายให้ตรวจอินเทอร์เน็ตของเครื่องนี้",
			perception.FailUnreachable,
		},
		{
			"okx/b", "b (OKX)",
			"the reason isn't clear. Fix: look in the gateway log.",
			"ยังไม่ทราบสาเหตุ วิธีแก้: ดูในบันทึกของ gateway",
			perception.FailUnknown,
		},
	} {
		classes := map[string]perception.FailureClass{tc.account: tc.class}
		for _, lang := range []string{"en", "th"} {
			tr := &dataStale{cfg: PortfolioConfig{Language: func() string { return lang }}}
			c := tr.accountsOutCandidate([]string{tc.account}, classes, 1, noon)
			title, detail := "I can't read "+tc.name+".", "• "+tc.name+": "+tc.en+otherEN
			if lang == "th" {
				title, detail = "ผมอ่านบัญชี "+tc.name+" ไม่ได้ครับ", "• "+tc.name+": "+tc.th+otherTH
			}
			if c.Title != title || c.Detail != detail {
				t.Errorf("%s %s:\n title  %q\n detail %q", tc.class, lang, c.Title, c.Detail)
			}
		}
	}
}

func TestSpeak_ClosedMarketLine(t *testing.T) {
	for thai, want := range map[bool]string{
		false: "• SET Main (Settrade): the market is closed. It will be read again when it opens.",
		true:  "• SET Main (Settrade): ตลาดปิดอยู่ จะอ่านได้อีกครั้งเมื่อตลาดเปิด",
	} {
		if got := accountLine(thai, "settrade/SET Main", perception.FailMarketClosed); got != want {
			t.Errorf("thai=%v: %q", thai, got)
		}
	}
}
