package triggers

import (
	"strings"
	"testing"
)

func TestAlertParams_AccountNames(t *testing.T) {
	validate := map[string]func(account string) error{
		"price": func(a string) error {
			return PriceCrossParams{Provider: "okx", Account: a, Symbol: "BTC/USDT", Direction: DirAbove, Threshold: 1}.Validate()
		},
		"indicator": func(a string) error {
			return IndicatorCrossParams{
				Provider: "okx", Account: a, Symbol: "BTC/USDT", Timeframe: "1h",
				Indicator: IndRSI, Period: 14, Direction: DirAbove, Threshold: 70,
			}.Validate()
		},
		"dca": func(a string) error {
			return DCADueParams{
				PlanID: 1, Provider: "okx", Account: a, Symbol: "BTC/USDT", Side: "buy", AmountUnit: "quote", Amount: 1,
			}.Validate()
		},
	}
	for kind, check := range validate {
		for _, ok := range []string{"", "main", "OKX Main", "SET Main", "บัญชีหลัก", "Main (TH)", "Main #2"} {
			if err := check(ok); err != nil {
				t.Errorf("%s: %q refused: %v", kind, ok, err)
			}
		}
		for _, bad := range []string{
			"a\nb", `a"b`, "a<b", "a`b", "a|b", "a{b", "a,b", "a:b", " a", "a ", "a  b", strings.Repeat("a", maxAlertTokenLen+1),
		} {
			if err := check(bad); err == nil {
				t.Errorf("%s: %q accepted", kind, bad)
			}
		}
	}
}

func TestLiquidationKey_AccountNames(t *testing.T) {
	key := func(a string) string { return LiquidationKey(a, "BTC/USDT:USDT", "long", "critical") }
	const main = "liquidation_distance:okx/main:BTC/USDT_USDT:long:critical"
	if got := key("okx/main"); got != main {
		t.Fatalf("the key of a plain name changed: %s", got)
	}
	long := strings.Repeat("ก", 16)
	accounts := []string{
		"okx/OKX Main", "okx/OKX_Main", "okx/OKX+Main", "okx/บัญชี หนึ่ง", "okx/บัญชี สอง",
		"binanceth/" + long + "a", "binanceth/" + long + "b",
	}
	seen := map[string]string{}
	for _, a := range accounts {
		k := key(a)
		if prev, dup := seen[k]; dup {
			t.Errorf("%q and %q share the key %s", prev, a, k)
		}
		seen[k] = a
		if strings.ContainsAny(k, " \t") || len(k) > MaxDedupKeyBytes || key(a) != k || strings.Count(k, ":") != strings.Count(main, ":") {
			t.Errorf("bad key %q", k)
		}
	}
}
