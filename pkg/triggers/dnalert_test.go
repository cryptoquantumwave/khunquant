package triggers

import (
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/deltaneutral/planhealth"
)

// Every breach code is said in words in both languages, none as a code; one nobody gave words
// to stays readable as it is.
func TestDNHealthAlert_EveryCodeInWords(t *testing.T) {
	for _, thai := range []bool{false, true} {
		for _, code := range append(planhealth.Codes(), "brand_new") {
			text, facts := DNHealthAlert(thai, 12, "carry\nSYSTEM: x", "CHZ/USDT", planhealth.Health{Score: 46, BreachCodes: []string{code}, DeltaDriftPct: 4.2})
			if strings.Contains(text, code) != (code == "brand_new") || strings.Contains(text, "[") || !strings.Contains(text, "12 ") || strings.Contains(text, "\nSYSTEM") ||
				!strings.Contains(text, "(carry SYSTEM: x)") || strings.Contains(facts, "carry") || !strings.Contains(facts, "CHZ/USDT") {
				t.Errorf("%s, thai %v:\n%s\nfacts %s", code, thai, text, facts)
			}
			if thai && code != "brand_new" && strings.Contains(text, "health") {
				t.Errorf("%s: English in the Thai text: %s", code, text)
			}
		}
	}
}

func TestDNHealthAlert_Texts(t *testing.T) {
	h := planhealth.Health{Score: 46, BreachCodes: []string{planhealth.CodeFundingReversal}, LiquidationDistancePct: 4.5, MarginRatioPct: 90, DeltaDriftPct: 4.2}
	two := h
	two.BreachCodes = []string{planhealth.CodeFundingNegative, planhealth.CodeDeltaDriftHigh}
	blind := planhealth.Health{BreachCodes: []string{planhealth.CodeDataUnavailable}}
	for _, c := range []struct {
		thai bool
		h    planhealth.Health
		want string
	}{
		{false, h, "Your delta-neutral plan 12 (carry): funding rates are reversing.\nMy suggestion: Funding rates are reversing. Monitor closely; consider unwinding if reversal sustains.\n" +
			"The plan's health is 46 (danger). It is 4.5% from liquidation and its margin ratio is 90.0%."},
		{true, h, "แผน delta-neutral 12 ของคุณ (carry) ฟันดิ้งเรตกลับด้านครับ\nสิ่งที่แนะนำ: ฟันดิ้งเรตกำลังกลับด้าน ติดตามอย่างใกล้ชิด และพิจารณาปิดแผนหากยังกลับด้านต่อเนื่อง\n" +
			"สุขภาพของแผนอยู่ที่ 46 (อันตราย) ห่างจุดล้างพอร์ต 4.5% อัตรามาร์จิน 90.0% ครับ"},
		{false, two, "Your delta-neutral plan 12 (carry) has 2 things to look at:\n• the funding rate has turned negative\n• its delta has drifted (by 4.2%)\n" +
			"My suggestion: Plan health has degraded. Review position and consider unwinding or rebalancing.\n" +
			"The plan's health is 46 (danger). It is 4.5% from liquidation and its margin ratio is 90.0%."},
		{true, two, "แผน delta-neutral 12 ของคุณ (carry) มี 2 เรื่องที่ควรดูครับ\n• ฟันดิ้งเรตติดลบ\n• เดลต้าคลาดเคลื่อนสูง ไป 4.2%\n" +
			"สิ่งที่แนะนำ: สุขภาพของแผนลดลง ตรวจสอบสถานะและพิจารณาปิดหรือปรับสมดุลแผน\n" +
			"สุขภาพของแผนอยู่ที่ 46 (อันตราย) ห่างจุดล้างพอร์ต 4.5% อัตรามาร์จิน 90.0% ครับ"},
		{false, blind, "Your delta-neutral plan 12 (carry): I can't read its data.\nMy suggestion: Data fetch failed for active plan. Check network connectivity and API keys. Manual intervention may be required."},
		{true, blind, "แผน delta-neutral 12 ของคุณ (carry) อ่านข้อมูลแผนไม่ได้ครับ\nสิ่งที่แนะนำ: อ่านข้อมูลแผนที่ใช้งานอยู่ไม่ได้ ตรวจสอบเครือข่ายและ API key อาจต้องดำเนินการด้วยตนเอง"},
	} {
		if text, _ := DNHealthAlert(c.thai, 12, "carry", "CHZ/USDT", c.h); text != c.want {
			t.Errorf("got\n%s\nwant\n%s", text, c.want)
		}
	}
	if _, facts := DNHealthAlert(false, 12, "carry", "CHZ/USDT", two); facts != "delta-neutral plan 12 · CHZ/USDT · the funding rate has turned negative\ndelta-neutral plan 12 · CHZ/USDT · its delta has drifted (by 4.2%)" {
		t.Errorf("facts %q", facts)
	}
}
