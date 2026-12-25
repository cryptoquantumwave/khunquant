package dca

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// everyText is each message about a plan that code writes, in both languages.
func everyText() map[string]string {
	out := map[string]string{}
	at := time.Date(2026, 3, 11, 12, 1, 0, 0, time.UTC)
	capped := func() *Plan {
		return &Plan{ID: 3, Name: "my plan", Provider: "bitkub", Symbol: "BTC/THB", Side: "buy", MaxTotalExec: 5, Done: 2,
			FrequencyExpr: "0 9 * * *", OffNotice: insufficient}
	}
	open := capped()
	open.MaxTotalExec, open.Side = 0, "sell"
	open.Trigger = &Trigger{Symbol: "ETH/THB", Timeframe: "15m", Expression: "close > 5"}
	finished := capped()
	finished.Done = 5
	for _, th := range []bool{false, true} {
		put := func(name, text string) { out[fmt.Sprintf("%s, thai %v", name, th)] = text }
		for _, kind := range []string{"filled", "pending", "unknown"} {
			r := PendingReceipt{Execution: 2, Receipt: Receipt{Kind: kind, Side: "buy", Symbol: "BTC/THB", Qty: 0.00001, Price: 1673500, OrderID: "K7QF-9"}}
			put(kind+", capped", ReceiptText(th, capped(), r))
			r.Execution = 5
			put(kind+", the last", ReceiptText(th, capped(), r))
			r.Execution, r.Late, r.Unrecorded, r.OrderID = 0, at, true, ""
			put(kind+", uncapped", ReceiptText(th, open, r))
			r.Paper = true
			put(kind+", paper", ReceiptText(th, open, r))
		}
		put("off", OffAfterFailuresText(th, false, capped()))
		put("not finished", RunNotFinishedText(th, true, capped()))
		put("not finished, the last", RunNotFinishedText(th, false, finished))
		for code := range notPlacedWhy {
			put("not placed "+code, NotPlacedText(th, false, capped(), code))
		}
		for _, code := range []string{nothingFilled, insufficient, invalidOrder, needsReauth, "NetworkError"} {
			put("not placed "+code, NotPlacedText(th, false, open, code))
		}
		put("unreadable", ConditionUnreadableText(th, false, open))
		put("not checked", NotCheckedText(th, false, false, open, at))
		put("no account", NotCheckedText(th, false, true, open, at))
		put("no candles", NoNewCandlesText(th, true, open, at))

		lang := "en"
		if th {
			lang = "th"
		}
		d := &Deps{Lang: func() string { return lang }}
		notice := func(name string, n Notice) {
			put("mandate, "+name, fmt.Sprintf("%s|%s|%s|%s|%v", n.Title, n.Body, n.Severity, n.DedupKey, n.Silent))
		}
		chk := checkOut{Quote: Quote{QuoteCcy: "THB", Price: 1673500}, Used: 10, PeriodN: "week"}
		fill := Fill{Filled: 0.00001, AvgPrice: 1673500, Known: true, Done: true}
		for _, res := range []recordOut{
			{Result: resultDone, Fill: fill, USD: 5}, {Result: resultDone, Fill: Fill{Filled: 1, Paper: true}, USD: 5},
			{Result: resultUnproven, Reason: "timeout from <exchange>"}, {Result: resultPending, Reason: "order 9 placed", USD: 5},
			{Result: resultFailed, Reason: "below minimum"}, {Result: resultRefused, Reason: "the plan is off"},
		} {
			notice(fmt.Sprintf("%s, paper %v", res.Result, res.Fill.Paper), d.notice("3", "BTC/THB", chk, res))
		}
		notice("reminder", ReminderNotice(th, 3, "AB3K"))
		notice("expired", MandateExpiredNotice(th, 3, "BTC/THB", "m1", at, "UTC"))
		notice("muted", MutedSkipNotice(th, 3, "BTC/THB", at, "UTC", 2, "2026-03-11"))
		notice("dial", DialSkipNotice(th, 3, "BTC/THB", "the owner's setting is off", "2026-03-11"))
	}
	return out
}

// The messages about a plan are byte for byte what they were before the agent could say them.
// The file was made from the code of that time.
func TestTexts_AreWhatTheyWere(t *testing.T) {
	path := filepath.Join("testdata", "texts.golden.json")
	texts := everyText()
	if len(texts) < 80 {
		t.Fatalf("only %d texts", len(texts))
	}
	got, err := json.MarshalIndent(texts, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if os.Getenv("KQ_UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(want, got) {
		t.Errorf("a text changed:\n%s", got)
	}
}
