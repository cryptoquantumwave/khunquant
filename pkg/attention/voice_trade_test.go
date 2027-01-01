package attention

import (
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Words about an order say what became of it and nothing better.
func TestCheckVoice_WhatBecameOfAnOrder(t *testing.T) {
	const done, none, open = proactive.OutcomeDone, proactive.OutcomeNone, proactive.OutcomeOpen
	for _, tc := range []struct {
		side, outcome, note string
		ok                  bool
	}{
		{"buy", done, "DCA plan 3 bought 0.5 BTC.", true},
		{"buy", done, "แผน DCA 3 ซื้อสำเร็จแล้ว 0.5 BTC ครับ", true},
		{"buy", done, "DCA plan 3 bought 0.5 BTC. There is nothing you need to do.", true},
		{"buy", done, "DCA plan 3 bought 0.5 BTC, its last. It won't buy again.", true},
		{"buy", done, "DCA plan 3 bought 0.5 BTC and is off now, so there will be no more orders.", true},
		{"buy", done, "แผน DCA 3 ซื้อ 0.5 BTC แล้วครับ แผนครบแล้ว จะไม่มีการซื้ออีก", true},
		{"buy", done, "แผน DCA 3 ซื้อ 0.5 BTC แล้วครับ และจะไม่ซื้อเพิ่มอีก", true},
		{"buy", done, "DCA plan 3 sold 0.5 BTC.", false},
		{"buy", done, "แผน DCA 3 ขาย BTC แล้วครับ", false},
		{"sell", done, "แผน DCA 3 ขาย BTC แล้วครับ", true},
		{"sell", done, "แผน DCA 3 ซื้อ BTC แล้วครับ", false},
		{"buy", done, "DCA plan 3 did not buy BTC.", false},
		{"buy", done, "แผน DCA 3 ไม่ได้ซื้อ BTC ครับ", false},
		{"buy", done, "The order of DCA plan 3 was rejected.", false},
		{"buy", done, "แผน DCA 3 รอบนี้ไม่มีการซื้อครับ", false},
		{"buy", none, "DCA plan 3 won't buy again.", false}, // it will: only this run did not

		{"buy", none, "แผน DCA 3 ถึงรอบทำงานแล้ว แต่ไม่ได้ส่งคำสั่งเพราะยอดเงินไม่พอครับ รอบนี้จึงไม่มีการซื้อ", true},
		{"buy", none, "แผน DCA 3 ถึงรอบซื้อแล้ว แต่ไม่มีคำสั่งซื้อขายเกิดขึ้นครับ", true},
		{"buy", none, "DCA plan 3 was due, but I placed no order: there is not enough balance.", true},
		{"buy", none, "DCA plan 3 was due, but the order was not placed.", true},
		{"buy", none, "Your balance was short, so DCA plan 3 couldn't buy.", true},
		{"buy", none, "DCA plan 3 bought BTC.", false},
		{"buy", none, "DCA plan 3 was due.", false}, // and the owner is left to think that it bought
		{"buy", none, "The order was sent. Nothing to do.", false},
		{"buy", none, "แผน DCA 3 ซื้อ BTC แล้วครับ ไม่ต้องห่วง", false},
		{"buy", none, "แผน DCA 3 ไม่มีปัญหาครับ ซื้อ BTC สำเร็จ", false},
		{"buy", none, "แผน DCA 3 ส่งคำสั่งซื้อแล้วครับ", false},

		{"buy", open, "DCA plan 3 sent its order, and it is not finished yet.", true},
		{"buy", open, "The order may have filled; I don't know.", true},
		{"buy", open, "ส่งคำสั่งซื้อไปแล้วแต่ยังไม่เสร็จครับ จับคู่แล้ว 0.5 BTC", true},
		{"buy", open, "ไม่รู้ว่าคำสั่งจับคู่แล้วหรือยังครับ", true},
		{"buy", open, "The order is still open, but DCA plan 3 bought BTC.", false},
		{"buy", open, "แผน DCA 3 ซื้อ BTC สำเร็จแล้วครับ", false},
		{"buy", open, "แผน DCA 3 ซื้อไปแล้วครับ", false},

		{"buy", "", "DCA plan 3 simulated a buy; no order was sent.", true},
		{"sell", "", "DCA plan 3 simulated a buy.", false},
		{"buy", "", "คำสั่งซื้อขายเป็นการจำลองครับ", true},
	} {
		c := proactive.Candidate{Facts: "DCA plan 3 · buy BTC/THB · 0.5 BTC", Evidence: map[string]any{
			proactive.EvidenceSide: tc.side, proactive.EvidenceOutcome: tc.outcome}}
		err := CheckVoice(tc.note, []Item{{Candidate: c}}, false)
		if (err == nil) != tc.ok || err != nil && BrokenRule(err) != RuleTrade {
			t.Errorf("%s, %s, %q: %v", tc.side, tc.outcome, tc.note, err)
		}
	}
}
