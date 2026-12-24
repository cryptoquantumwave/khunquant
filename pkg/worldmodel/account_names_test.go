package worldmodel

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/orderfeed"
)

func recordAccount(t *testing.T, s *Store, account string) {
	t.Helper()
	unhealthy := []string{"okx/" + account}
	apply(t, s, healthEvent(t0, HealthPayload{Source: PortfolioSource, State: "degraded", FailedAccounts: unhealthy}))
	apply(t, s, futuresEvent(t0.Add(time.Second), "okx", account, longBTC(2)))
	apply(t, s, fillEvent(t0.Add(2*time.Second), orderfeed.OrderEvent{
		Provider: "okx", Account: account, Symbol: "BTC/USDT", Side: "buy",
		Filled: 1, FilledKnown: true, At: t0.Add(2 * time.Second),
	}))
}

func wantRecorded(t *testing.T, s *Store, account string) {
	t.Helper()
	key := "okx/" + account
	if ps, ok := s.View().FuturesPositions(key); !ok || len(ps) != 1 || ps[0].Account != key {
		t.Errorf("%q: futures positions = %v, %v", account, ps, ok)
	}
	if _, ok := s.View().LastFill(key, "BTC/USDT"); !ok {
		t.Errorf("%q: the fill was not recorded", account)
	}
}

func TestApply_AccountNamesWithSpaces(t *testing.T) {
	for _, account := range []string{"main", "OKX Main", "บัญชีหลัก 2", "a+b@c.d-e_f", "Main (TH)", "Main #2"} {
		t.Run(account, func(t *testing.T) {
			s := newMemStore(t, newClock())
			recordAccount(t, s, account)
			sv, ok := s.View().SourceState(PortfolioSource)
			if !ok || !sv.Degraded || len(sv.Failed) != 1 || sv.Failed[0] != "okx/"+account {
				t.Errorf("source state = %+v, %v", sv, ok)
			}
			wantRecorded(t, s, account)
			if n := s.Stats().DroppedBadName; n != 0 {
				t.Errorf("dropped %d events", n)
			}
		})
	}
}

// Entries the health report accepted before stay accepted: a bare provider (an
// account with no name) and the characters of a symbol.
func TestApply_FailedAccountShapesStayAccepted(t *testing.T) {
	s := newMemStore(t, newClock())
	names := []string{"okx", "okx/a:b", "settrade/x+y"}
	apply(t, s, healthEvent(t0, HealthPayload{Source: PortfolioSource, State: "degraded", FailedAccounts: names}))
	if sv, _ := s.View().SourceState(PortfolioSource); len(sv.Failed) != len(names) {
		t.Fatalf("failed = %v", sv.Failed)
	}
}

func readLog(t *testing.T) (read func() string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "log")
	if err := logger.EnableFileLogging(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logger.DisableFileLogging)
	return func() string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}

func TestApply_RefusedAccountNamesAreWarnedOnce(t *testing.T) {
	bad := map[string]string{
		"newline": "a\nb", "tab": "a\tb", "double quote": `a"b`, "quote": "a'b", "backtick": "a`b",
		"angle": "a<b", "comma": "a,b", "brace": "a{b", "pipe": "a|b", "colon": "a:b", "slash": "a/b",
		"leading": " a", "trailing": "a ", "doubled": "a  b", "nbsp": "a\u00a0b", "bidi": "a\u202eb",
		"filler": "a\u3164b", "too long": strings.Repeat("a", MaxTokenLen+1),
	}
	for label, account := range bad {
		t.Run(label, func(t *testing.T) {
			read := readLog(t)
			s := newMemStore(t, newClock())
			for range 3 {
				apply(t, s, futuresEvent(t0, "okx", account, longBTC(2)))
			}
			if ps, ok := s.View().FuturesPositions("okx/" + account); ok {
				t.Fatalf("recorded %v", ps)
			}
			log := read()
			if n := strings.Count(log, "account name refused"); n != 1 {
				t.Fatalf("%d warnings, want 1:\n%s", n, log)
			}
			if strings.ContainsAny(account, "\n\t\"") && strings.Contains(log, account) {
				t.Fatalf("the raw name is in the log:\n%s", log)
			}
		})
	}
}

// A second refused name is not hidden by the first one's rate limit.
func TestApply_EachRefusedAccountNameIsWarned(t *testing.T) {
	read := readLog(t)
	s := newMemStore(t, newClock())
	apply(t, s, fillEvent(t0, orderfeed.OrderEvent{Provider: "okx", Account: "a<b", Symbol: "BTC/USDT", Side: "buy"}))
	apply(t, s, healthEvent(t0, HealthPayload{Source: PortfolioSource, State: "degraded", FailedAccounts: []string{"okx/c<d"}}))
	if n := strings.Count(read(), "account name refused"); n != 2 {
		t.Fatalf("%d warnings, want 2:\n%s", n, read())
	}
}

// One refused name must not hide the failure of the others.
func TestApply_HealthSkipsOnlyTheRefusedName(t *testing.T) {
	read := readLog(t)
	s := newMemStore(t, newClock())
	apply(t, s, healthEvent(t0, HealthPayload{
		Source: PortfolioSource, State: "degraded", FailedAccounts: []string{"okx/a<b", "okx/OKX Main"},
	}))
	sv, _ := s.View().SourceState(PortfolioSource)
	if !sv.Degraded || !slices.Equal(sv.Failed, []string{"okx/OKX Main"}) {
		t.Fatalf("source = %+v", sv)
	}
	if n := strings.Count(read(), "account name refused"); n != 1 {
		t.Fatalf("%d warnings:\n%s", n, read())
	}
}

// With no usable name left the source is still failing, without saying that any
// account that can be named is.
func TestApply_HealthWithOnlyRefusedNames(t *testing.T) {
	s := newMemStore(t, newClock())
	apply(t, s, futuresEvent(t0, "okx", "main", longBTC(2)))
	apply(t, s, healthEvent(t0.Add(time.Second), HealthPayload{
		Source: FuturesSource, State: "degraded", FailedAccounts: []string{"okx/a<b"},
	}))
	if sv, _ := s.View().SourceState(FuturesSource); !sv.Degraded || len(sv.Failed) != 0 || sv.ConsecutiveDegraded != 1 {
		t.Fatalf("source = %+v", sv)
	}
	if ps, _ := s.View().FuturesPositions("okx/main"); len(ps) != 1 || ps[0].AccountDegraded {
		t.Fatalf("a healthy account is marked unreadable: %+v", ps)
	}
	apply(t, s, futuresEvent(t0.Add(time.Minute), "okx", "main", longBTC(2)))
	if sv, _ := s.View().SourceState(FuturesSource); sv.Degraded {
		t.Fatalf("a good read did not end it: %+v", sv)
	}
}

// An order placed without naming the account is counted and not warned about.
func TestApply_FillWithoutAnAccountIsQuiet(t *testing.T) {
	read := readLog(t)
	s := newMemStore(t, newClock())
	apply(t, s, fillEvent(t0, orderfeed.OrderEvent{Provider: "okx", Symbol: "BTC/USDT", Side: "buy"}))
	if n := s.Stats().DroppedBadName; n != 1 {
		t.Fatalf("dropped = %d", n)
	}
	if strings.Contains(read(), "account name refused") {
		t.Fatalf("warned:\n%s", read())
	}
}

func TestPersist_AccountWithSpaceSurvivesARestart(t *testing.T) {
	db, clk := openDB(t), newClock()
	s := newDBStore(t, db, clk)
	for _, account := range []string{"OKX Main", "บัญชีหลัก"} {
		recordAccount(t, s, account)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	s2 := newDBStore(t, db, clk)
	wantRecorded(t, s2, "OKX Main")
	wantRecorded(t, s2, "บัญชีหลัก")
}

// The model's context names an account as the owner did, so that a tool call can
// use the name it reads.
func TestContributor_AccountNameIsKept(t *testing.T) {
	for _, account := range []string{"OKX Main", "OKX_Main", "บัญชีหลัก"} {
		it := changeItem(Change{Subject: "futures:okx/" + account + ":BTC/USDT:USDT", Key: "long", New: 2.0})
		if !strings.Contains(it.text, "okx/"+account+" ") {
			t.Errorf("%q rendered as %q", account, it.text)
		}
		it = changeItem(Change{Subject: "order:okx/" + account + ":BTC/USDT", Key: "fill", New: "buy 1"})
		if !strings.Contains(it.text, "okx/"+account+" ") {
			t.Errorf("%q rendered as %q", account, it.text)
		}
	}
}
