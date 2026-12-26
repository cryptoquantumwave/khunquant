package dca

import (
	"strings"
	"testing"
	"time"
)

func TestNotPlacedText_EveryReasonInBothLanguages(t *testing.T) {
	p := &Plan{ID: 4, Side: "sell", Symbol: "BTC/THB", Provider: "bitkub", FrequencyExpr: "1,4,16,19,31,34,46,49 * * * *",
		Trigger: &Trigger{Symbol: "SUI/THB", Timeframe: "15m"}}
	var texts []string
	codes := []string{nothingFilled, needsReauth, insufficient, invalidOrder, "ExchangeNotAvailable", "not_sent"}
	for code := range notPlacedWhy {
		codes = append(codes, code)
	}
	for _, code := range codes {
		en, th := NotPlacedText(false, false, p, code), NotPlacedText(true, true, p, code)
		texts = append(texts, en, th)
		if !strings.HasPrefix(en, "DCA plan 4 (sell BTC/THB): its condition was met, but ") || !strings.Contains(en, "The plan stays on") {
			t.Errorf("%s: %s", code, en)
		}
		if !strings.HasPrefix(th, "[paper] แผน DCA 4 (ขาย BTC/THB): เงื่อนไขเป็นจริงแล้ว") || !strings.Contains(th, "แผนยังเปิดอยู่") {
			t.Errorf("%s: %s", code, th)
		}
		if strings.Contains(en, "no order was placed") == (code == nothingFilled) {
			t.Errorf("%s: %s", code, en)
		}
	}
	at := time.Date(2026, 3, 11, 12, 1, 0, 0, time.UTC)
	for _, th := range []bool{false, true} {
		texts = append(texts, ConditionUnreadableText(th, false, p), NotCheckedText(th, false, false, p, at),
			NotCheckedText(th, false, true, p, at), NoNewCandlesText(th, false, p, at))
	}
	for _, s := range texts {
		t.Log(s)
		if strings.Contains(s, "%") || strings.Contains(s, "เพราะexchange") {
			t.Errorf("badly formatted: %s", s)
		}
	}

	// Refusals in a row turn off a plan with a total cap only.
	const off = "refused orders in a row turn it off"
	if got := NotPlacedText(false, false, p, insufficient); strings.Contains(got, off) {
		t.Error(got)
	}
	p.MaxTotalExec = 2
	if got := NotPlacedText(false, false, p, insufficient); !strings.Contains(got, off) {
		t.Error(got)
	}

	// A plan without a condition, and one on the owner's own schedule.
	p.FrequencyExpr = "0 9 * * *"
	if got := NotPlacedText(false, false, p, NoPrice); !strings.Contains(got, "at its next scheduled time") {
		t.Error(got)
	}
	p.Trigger = nil
	if got := NotPlacedText(false, false, p, NoPrice); !strings.Contains(got, "it was due, but no order was placed") {
		t.Error(got)
	}
}
