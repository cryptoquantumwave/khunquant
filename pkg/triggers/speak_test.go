package triggers

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

func TestSpeak_NumberFormats(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  string
		want string
	}{
		{"price over 1000 keeps two decimals", fmtPrice(98500), "98,500"},
		{"price with decimals", fmtPrice(3450.256), "3,450.26"},
		{"price between 1 and 1000", fmtPrice(12.34567), "12.3457"},
		{"price under 1", fmtPrice(0.00001234), "0.00001234"},
		{"price very small is zero", fmtPrice(1e-12), "0"},
		{"price very large", fmtPrice(1.5e12), "1,500,000,000,000"},
		{"negative price", fmtPrice(-1234567.891), "-1,234,567.89"},
		{"negative zero", fmtPrice(-0.0000000001), "0"},
		{"price that is not a number", fmtPrice(nanFloat()), "n/a"},
		{"money over 1000 is whole units", fmtMoney(361937.94), "361,938"},
		{"money rounds up", fmtMoney(324207.94), "324,208"},
		{"money under 1000", fmtMoney(12.5), "12.5"},
		{"money under 1", fmtMoney(0.31), "0.31"},
		{"money tiny", fmtMoney(0.00004), "0.00004"},
		{"money vanishing", fmtMoney(1e-12), "0"},
		{"negative money", fmtMoney(-120.456), "-120.46"},
		{"money 999.996 rolls over", fmtMoney(999.996), "1,000"},
		{"USD once", moneyUSD(324207.94), "324,208 USD"},
		{"exact keeps every decimal the owner gave", fmtExact(98098.5), "98,098.5"},
		{"exact whole", fmtExact(98098), "98,098"},
		{"exact small", fmtExact(0.000123), "0.000123"},
		{"percent", pctText(10.4), "10.4%"},
		{"percent rounds", pctText(17.66), "17.7%"},
		{"percent large", pctText(1234.56), "1,234.6%"},
		{"percent negative", pctText(-8), "-8.0%"},
		{"baht price", withBaht("BTC/THB", fmtPrice(3065440)), "฿3,065,440"},
		{"other quote has no symbol", withBaht("BTC/USDT", fmtPrice(98500)), "98,500"},
		{"baht without a quote", withBaht("BTC", "1"), "1"},
		{"provider", providerName("binance") + "/" + providerName("okx") + "/" + providerName("somex"), "Binance/OKX/Somex"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestSpeak_WhenText(t *testing.T) {
	bkk := time.FixedZone("ICT", 7*3600)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, bkk)
	at := time.Date(2026, 12, 3, 15, 4, 0, 0, bkk)
	for _, tc := range []struct {
		thai bool
		at   time.Time
		want string
	}{
		{false, at, "3 Dec 15:04 ICT"},
		{true, at, "3 ธ.ค. 15:04 น. ICT"},
		{false, at.AddDate(1, 0, 0), "3 Dec 2027 15:04 ICT"},
	} {
		if got := whenText(tc.thai, tc.at, now); got != tc.want {
			t.Errorf("whenText(%v) = %q, want %q", tc.thai, got, tc.want)
		}
	}
}

func thaiCfg() PortfolioConfig { return PortfolioConfig{Language: func() string { return "th" }} }

func mustDrawdown(t *testing.T, cfg PortfolioConfig) *drawdown {
	t.Helper()
	tr, err := PortfolioFactories(cfg)[KindDrawdown](Spec{ID: "d", Kind: KindDrawdown, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	return tr.(*drawdown)
}

// What the owner reads for each kind, in both languages. These are the exact texts: a
// change to a word here is a change to what the owner sees.
func TestSpeak_DrawdownGolden(t *testing.T) {
	pf := worldmodel.PortfolioView{TotalUSD: 324207.94}
	for _, tc := range []struct {
		name             string
		cfg              PortfolioConfig
		ref              string
		tier             int
		dd               float64
		baseline         float64
		unpriced         int
		wantTitle, wantD string
	}{
		{"day, sharp", PortfolioConfig{}, drawRefDay, 2, 10.4, 361937.94, 0,
			"Your portfolio has dropped sharply: it's down 10.4% since the start of the day, from 361,938 to 324,208 USD.", ""},
		{"day, mild", PortfolioConfig{}, drawRefDay, 1, 5.2, 341937.94, 0,
			"Your portfolio is down 5.2% since the start of the day, from 341,938 to 324,208 USD.", ""},
		{"peak, one asset unpriced", PortfolioConfig{}, drawRefPeak, 2, 12.0, 368418.11, 1,
			"Your portfolio has dropped sharply: it's down 12.0% from its 30-day high, from 368,418 to 324,208 USD.",
			"That leaves out 1 asset that can't be priced."},
		{"day, sharp, thai", thaiCfg(), drawRefDay, 2, 10.4, 361937.94, 0,
			"พอร์ตของคุณลดลงแรง 10.4% จากต้นวันครับ จาก 361,938 เหลือ 324,208 USD", ""},
		{"day, mild, thai", thaiCfg(), drawRefDay, 1, 5.2, 341937.94, 0,
			"พอร์ตของคุณลดลง 5.2% จากต้นวันครับ จาก 341,938 เหลือ 324,208 USD", ""},
		{"peak, thai, unpriced", thaiCfg(), drawRefPeak, 1, 8.5, 354000, 3,
			"พอร์ตของคุณลดลง 8.5% จากจุดสูงสุดใน 30 วันที่ผ่านมาครับ จาก 354,000 เหลือ 324,208 USD", "ตัวเลขนี้ไม่รวม 3 สินทรัพย์ที่ตีราคาไม่ได้ครับ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pf
			p.UnpricedCount = tc.unpriced
			c := mustDrawdown(t, tc.cfg).candidate(tc.ref, tc.tier, tc.dd, 5, time.Hour, tc.baseline, p, proactive.TrustExchange, noon)
			if c.Title != tc.wantTitle || c.Detail != tc.wantD {
				t.Fatalf("title %q\n  want %q\ndetail %q\n  want %q", c.Title, tc.wantTitle, c.Detail, tc.wantD)
			}
		})
	}
}

func TestSpeak_MoveGolden(t *testing.T) {
	build := func(cfg PortfolioConfig) *moveVsVol {
		tr, err := PortfolioFactories(cfg)[KindMoveVsVol](Spec{ID: "m", Kind: KindMoveVsVol, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		return tr.(*moveVsVol)
	}
	held := heldAsset{name: "BTC", class: "crypto", value: 63112}
	for _, tc := range []struct {
		name      string
		cfg       PortfolioConfig
		hit       moveHit
		price     float64
		weight    float64
		before    float64
		wantTitle string
		wantD     string
	}{
		{"fall, tier 1", PortfolioConfig{}, moveHit{window: "1h", ret: -0.08, refP: 98000, tier: 1}, 90160, 0.177, 0.177,
			"BTC fell 8.0% in the last hour, from 98,000 to 90,160 USD.",
			"It's 17.7% of your portfolio (63,112 USD)."},
		{"fall, tier 2, weight before", PortfolioConfig{}, moveHit{window: "1h", ret: -0.55, refP: 100, tier: 2}, 45, 0.095, 0.19,
			"BTC fell sharply, down 55.0% in the last hour, from 100 to 45 USD.",
			"It was 19.0% of your portfolio before the move and is 9.5% now (63,112 USD)."},
		{"rise over a day with its usual swing", PortfolioConfig{}, moveHit{window: "24h", ret: 0.12, refP: 0.5, sigmaW: 0.04, tier: 2}, 0.56, 0.05, 0.05,
			"BTC rose sharply, up 12.0% in the last 24 hours, from 0.5 to 0.56 USD.",
			"It's 5.0% of your portfolio (63,112 USD).\nThat's about 3 times its usual swing over that time."},
		{"fall, thai", thaiCfg(), moveHit{window: "1h", ret: -0.08, refP: 98000, tier: 1}, 90160, 0.177, 0.177,
			"BTC ลดลง 8.0% ในช่วง 1 ชั่วโมงที่ผ่านมาครับ จาก 98,000 เหลือ 90,160 USD",
			"คิดเป็น 17.7% ของพอร์ต (มูลค่า 63,112 USD) ครับ"},
		{"rise, thai, sharp, before", thaiCfg(), moveHit{window: "24h", ret: 0.5, refP: 100, sigmaW: 0.1, tier: 3}, 150, 0.2, 0.25,
			"BTC พุ่งขึ้นแรง 50.0% ใน 24 ชั่วโมงที่ผ่านมาครับ จาก 100 เป็น 150 USD",
			"ก่อนเคลื่อนไหวคิดเป็น 25.0% ของพอร์ต ตอนนี้ 20.0% (มูลค่า 63,112 USD) ครับ\nประมาณ 5 เท่าของการแกว่งตัวปกติในช่วงเวลานั้นครับ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := build(tc.cfg).candidate(held, tc.hit, tc.price, tc.weight, tc.before, false, proactive.TrustExchange, noon)
			if c.Title != tc.wantTitle || c.Detail != tc.wantD {
				t.Fatalf("title %q\n  want %q\ndetail %q\n  want %q", c.Title, tc.wantTitle, c.Detail, tc.wantD)
			}
		})
	}
}

func TestSpeak_AllocationDriftGolden(t *testing.T) {
	pf := worldmodel.PortfolioView{TotalUSD: 100000, ByClass: map[string]float64{"crypto": 45000}}
	for _, tc := range []struct {
		name      string
		cfg       PortfolioConfig
		gap       float64
		unpriced  int
		wantTitle string
		wantD     string
	}{
		{"over", PortfolioConfig{}, 5, 0, "Crypto is 45.0% of your portfolio, 5.0 points above your 40.0% target.",
			"Crypto is 45,000 of your 100,000 USD portfolio."},
		{"under, one unpriced", PortfolioConfig{}, -5, 1, "Crypto is 45.0% of your portfolio, 5.0 points below your 40.0% target.",
			"Crypto is 45,000 of your 100,000 USD portfolio. 1 asset can't be priced and is left out."},
		{"over, thai", thaiCfg(), 5, 2, "สัดส่วน crypto อยู่ที่ 45.0% ของพอร์ต สูงกว่าเป้า 40.0% อยู่ 5.0 จุดครับ",
			"crypto มูลค่า 45,000 จากพอร์ตทั้งหมด 100,000 USD ครับ ไม่รวม 2 สินทรัพย์ที่ตีราคาไม่ได้ครับ"},
		{"under, thai", thaiCfg(), -5, 0, "สัดส่วน crypto อยู่ที่ 45.0% ของพอร์ต ต่ำกว่าเป้า 40.0% อยู่ 5.0 จุดครับ",
			"crypto มูลค่า 45,000 จากพอร์ตทั้งหมด 100,000 USD ครับ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, err := PortfolioFactories(tc.cfg)[KindAllocationDrift](Spec{ID: "a", Kind: KindAllocationDrift, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			p := pf
			p.UnpricedCount = tc.unpriced
			c := tr.(*allocDrift).candidate("crypto", 45, 40, tc.gap, p, proactive.TrustExchange, noon)
			if c.Title != tc.wantTitle || c.Detail != tc.wantD {
				t.Fatalf("title %q\n  want %q\ndetail %q\n  want %q", c.Title, tc.wantTitle, c.Detail, tc.wantD)
			}
		})
	}
}

func TestSpeak_DataStaleGolden(t *testing.T) {
	src := StaleSource{Name: "market", ExpectedEvery: 2 * time.Minute}
	const impactEN = "Alerts that rely on it aren't being checked until it's back."
	const impactTH = "การแจ้งเตือนที่ใช้ข้อมูลนี้จะยังไม่ถูกตรวจจนกว่าจะกลับมาครับ"
	const stepEN = "What to try: Check the exchange connection and API keys in the console, or run `khunquant status`."
	const stepTH = "สิ่งที่ลองทำได้: ตรวจการเชื่อมต่อกับกระดานเทรดและ API key ในคอนโซล หรือรัน khunquant status"
	// A source that last worked at 11:48 and whose last error carried a credential.
	failing := &pfView{now: noon,
		src:      map[string]perception.SourceHealth{"market": {LastError: "HTTP 429 api_key=SECRET123 rate limited", LastErrorAt: noon.Add(-time.Minute), LastEventAt: noon.Add(-time.Minute)}},
		srcState: map[string]worldmodel.SourceView{"market": {Name: "market", Degraded: true, Reason: "HTTP 429 api_key=SECRET123 rate limited", LastOKAt: noon.Add(-12 * time.Minute)}},
	}
	for _, tc := range []struct {
		name       string
		cfg        PortfolioConfig
		unreadable bool
		recovered  bool
		src        StaleSource
		view       *pfView
		wantTitle  string
		wantD      string
	}{
		{"quiet, never read", PortfolioConfig{}, false, false, src, &pfView{now: noon},
			"Market data has gone quiet: nothing has come through for 12 min, when it normally updates every 2 min.",
			"It hasn't been read successfully since I started.\n" + stepEN + "\n" + impactEN},
		{"unreadable with its last error and last success", PortfolioConfig{}, true, false, src, failing,
			"Market data can't be read: it keeps reporting an error, and nothing has come through for 12 min.",
			"The last error it reported was: HTTP 429 api_key=*** rate limited\nIt last worked at 11:48.\n" + stepEN + "\n" + impactEN},
		{"unreadable, a source with no known next step", PortfolioConfig{}, true, false, StaleSource{Name: "weather", ExpectedEvery: 15 * time.Minute}, &pfView{now: noon},
			"The weather data can't be read: it keeps reporting an error, and nothing has come through for 12 min.",
			"It hasn't been read successfully since I started.\n" + impactEN},
		{"back", PortfolioConfig{}, false, true, src, &pfView{now: noon}, "Market data is back.", ""},
		{"quiet, thai", thaiCfg(), false, false, src, &pfView{now: noon},
			"ข้อมูลตลาด เงียบไปครับ ไม่มีข้อมูลเข้ามา 12 นาทีแล้ว ทั้งที่ปกติอัปเดตทุก 2 นาที",
			"ยังไม่เคยอ่านได้สำเร็จตั้งแต่เริ่มระบบครับ\n" + stepTH + "\n" + impactTH},
		{"unreadable, thai, with error", thaiCfg(), true, false, src, failing,
			"ข้อมูลตลาด อ่านไม่ได้ครับ รายงานข้อผิดพลาดต่อเนื่อง และไม่มีข้อมูลเข้ามา 12 นาทีแล้ว",
			"ข้อผิดพลาดล่าสุดที่รายงานคือ: HTTP 429 api_key=*** rate limited\nทำงานได้ล่าสุดเมื่อ 11:48 ครับ\n" + stepTH + "\n" + impactTH},
		{"back, thai, a source of another name", thaiCfg(), false, true, StaleSource{Name: "weather"}, &pfView{now: noon}, "ข้อมูล weather กลับมาแล้วครับ", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, err := PortfolioFactories(tc.cfg)[KindDataStale](Spec{ID: "s", Kind: KindDataStale, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			d := tr.(*dataStale)
			var c proactive.Candidate
			if tc.recovered {
				c = d.recoveredCandidate(tc.src, 1, noon)
			} else {
				c = d.staleCandidate(tc.src, 1, 12*time.Minute+30*time.Second, tc.unreadable, noon, tc.view)
			}
			if c.Title != tc.wantTitle || c.Detail != tc.wantD {
				t.Fatalf("title %q\n  want %q\ndetail %q\n  want %q", c.Title, tc.wantTitle, c.Detail, tc.wantD)
			}
		})
	}
}

func TestSpeak_DrawdownRebaseNoticeGolden(t *testing.T) {
	pf := worldmodel.PortfolioView{DayDate: "2026-03-10", UnpricedCount: 3}
	c := mustDrawdown(t, PortfolioConfig{}).rebaseNotice(pf, 5, 0, noon)
	if want := "I can't judge portfolio changes reliably today: 3 assets can't be priced consistently."; c.Title != want {
		t.Errorf("title %q, want %q", c.Title, want)
	}
	if want := "The valuation baseline was reset 5 times today, and drawdown alerts need a steady baseline."; c.Detail != want {
		t.Errorf("detail %q, want %q", c.Detail, want)
	}
	c = mustDrawdown(t, thaiCfg()).rebaseNotice(pf, 5, 0, noon)
	if want := "วันนี้ผมยังตัดสินการเปลี่ยนแปลงของพอร์ตได้ไม่แน่นอนครับ เพราะ 3 สินทรัพย์ตีราคาได้ไม่สม่ำเสมอ"; c.Title != want {
		t.Errorf("thai title %q, want %q", c.Title, want)
	}
	if want := "จุดเปรียบเทียบมูลค่าถูกตั้งใหม่ 5 ครั้งวันนี้ และการแจ้งเตือนการลดลงของพอร์ตต้องใช้จุดเปรียบเทียบที่คงที่ครับ"; c.Detail != want {
		t.Errorf("thai detail %q, want %q", c.Detail, want)
	}
}

func TestSpeak_LiquidationGolden(t *testing.T) {
	pos := longPos(noon, "BTC/USDT:USDT", 12, 0.01, 62000, 59520) // 4.0% away
	pos.UnrealizedPnl, pos.UnrealizedKnown = -1234.56, true
	pos.NotionalUSD = 7440
	for _, tc := range []struct {
		name  string
		cfg   PortfolioConfig
		tier  int
		title string
		want  string
	}{
		{"warning", PortfolioConfig{}, liqTierWarning,
			"Your BTC/USDT:USDT long on okx/main is 4.0% from liquidation.",
			"The mark price is 62,000 and liquidation is at 59,520.\nYou hold 12 contracts, 0.01 each, worth 7,440 USD.\nUnrealized P&L so far is -1,235."},
		{"critical", PortfolioConfig{}, liqTierCritical,
			"Your BTC/USDT:USDT long on okx/main is very close to liquidation, only 4.0% away.",
			"The mark price is 62,000 and liquidation is at 59,520.\nYou hold 12 contracts, 0.01 each, worth 7,440 USD.\nUnrealized P&L so far is -1,235."},
		{"critical, thai", thaiCfg(), liqTierCritical,
			"BTC/USDT:USDT long ของคุณบน okx/main ใกล้ถูกล้างพอร์ตมาก เหลือระยะห่างเพียง 4.0%ครับ",
			"ราคามาร์กอยู่ที่ 62,000 ส่วนราคาล้างพอร์ตอยู่ที่ 59,520 ครับ\nถือ 12 สัญญา สัญญาละ 0.01 มูลค่า 7,440 USD ครับ\nกำไร/ขาดทุนที่ยังไม่รับรู้ตอนนี้ -1,235 ครับ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, err := PortfolioFactories(tc.cfg)[KindLiquidationDistance](Spec{ID: "l", Kind: KindLiquidationDistance, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			c := tr.(*liquidation).candidate("okx/main", pos, tc.tier, true, 4.0, false, 0, proactive.TrustExchange, noon)
			if c.Title != tc.title || c.Detail != tc.want {
				t.Fatalf("title %q\n  want %q\ndetail %q\n  want %q", c.Title, tc.title, c.Detail, tc.want)
			}
		})
	}
}

func TestSpeak_PriceCrossGolden(t *testing.T) {
	v := crossView{now: noon}
	build := func(provider, symbol, dir string, thr float64, lang string) *priceCross {
		return &priceCross{
			p:   PriceCrossParams{Provider: provider, Symbol: symbol, Direction: dir, Threshold: thr},
			cfg: CrossConfig{Language: func() string { return lang }},
		}
	}
	for _, tc := range []struct {
		name  string
		tr    *priceCross
		price float64
		want  string
	}{
		{"above", build("binance", "BTC/USDT", DirAbove, 98098, "en"), 98500, "BTC/USDT just crossed above your 98,098 line on Binance — it's at 98,500 now."},
		{"below", build("binance", "BTC/USDT", DirBelow, 98098, "en"), 98000.5, "BTC/USDT just fell below your 98,098 line on Binance — it's at 98,000.5 now."},
		{"baht", build("bitkub", "BTC/THB", DirAbove, 3000000, "en"), 3065440.25, "BTC/THB just crossed above your ฿3,000,000 line on Bitkub — it's at ฿3,065,440.25 now."},
		{"small price", build("okx", "SHIB/USDT", DirBelow, 0.00001, "en"), 0.00000987, "SHIB/USDT just fell below your 0.00001 line on OKX — it's at 0.00000987 now."},
		{"above, thai", build("binance", "BTC/USDT", DirAbove, 98098, "th"), 98500, "BTC/USDT ขึ้นทะลุระดับ 98,098 ที่คุณตั้งไว้บน Binance แล้วครับ ตอนนี้อยู่ที่ 98,500"},
		{"below, thai, baht", build("bitkub", "BTC/THB", DirBelow, 3000000, "th"), 2999000, "BTC/THB ลงต่ำกว่าระดับ ฿3,000,000 ที่คุณตั้งไว้บน Bitkub แล้วครับ ตอนนี้อยู่ที่ ฿2,999,000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.tr.candidate(tc.price, crossed{}, proactive.TrustExchange, v)
			if c.Title != tc.want || c.Detail != "" {
				t.Fatalf("title %q\n  want %q\ndetail %q", c.Title, tc.want, c.Detail)
			}
		})
	}
}

func TestSpeak_IndicatorCrossGolden(t *testing.T) {
	v := crossView{now: noon}
	build := func(ind, symbol, dir string, period int, thr float64, lang string) *indicatorCross {
		return &indicatorCross{
			p:   IndicatorCrossParams{Provider: "binance", Symbol: symbol, Timeframe: "1h", Indicator: ind, Period: period, Direction: dir, Threshold: thr},
			cfg: CrossConfig{Language: func() string { return lang }},
		}
	}
	for _, tc := range []struct {
		name  string
		tr    *indicatorCross
		value float64
		want  string
	}{
		{"rsi above", build(IndRSI, "BTC/USDT", DirAbove, 14, 70, "en"), 71.234, "RSI(14) 1h of BTC/USDT just crossed above your 70 line on Binance — it's at 71.234 now."},
		{"sma below, baht", build(IndSMA, "BTC/THB", DirBelow, 50, 3000000, "en"), 2990000, "SMA(50) 1h of BTC/THB just fell below your ฿3,000,000 line on Binance — it's at ฿2,990,000 now."},
		{"rsi above, thai", build(IndRSI, "BTC/USDT", DirAbove, 14, 70, "th"), 71.5, "RSI(14) 1h ของ BTC/USDT ขึ้นทะลุระดับ 70 ที่คุณตั้งไว้บน Binance แล้วครับ ตอนนี้อยู่ที่ 71.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.tr.candidate(tc.value, crossed{}, proactive.TrustExchange, v)
			if c.Title != tc.want || c.Detail != "" {
				t.Fatalf("title %q\n  want %q\ndetail %q", c.Title, tc.want, c.Detail)
			}
		})
	}
}

func TestSpeak_TimeAtGolden(t *testing.T) {
	bkk := time.FixedZone("ICT", 7*3600)
	due := perception.TimerDue{ID: "x", Due: time.Date(2026, 12, 3, 15, 4, 0, 0, bkk)}
	v := crossView{now: time.Date(2026, 12, 3, 12, 0, 0, 0, bkk)}
	for _, tc := range []struct {
		name   string
		lang   string
		missed bool
		want   string
	}{
		{"fired", "en", false, "Here's your reminder, set for 3 Dec 15:04 ICT."},
		{"missed", "en", true, "I missed your reminder for 3 Dec 15:04 ICT — I wasn't running at that time."},
		{"fired, thai", "th", false, "ถึงเวลาเตือนความจำของคุณแล้วครับ (ตั้งไว้ 3 ธ.ค. 15:04 น. ICT)"},
		{"missed, thai", "th", true, "ขออภัยครับ การเตือนความจำของ 3 ธ.ค. 15:04 น. ICT พลาดไป เพราะระบบไม่ได้ทำงานในเวลานั้น"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lang := tc.lang
			tr := &timeAt{cfg: CrossConfig{Language: func() string { return lang }}, loc: bkk, p: TimeAtParams{Message: "buy milk"}}
			c := tr.candidate(due, v, tc.missed)
			if c.Title != tc.want || c.Detail != "" || c.Quote != "buy milk" {
				t.Fatalf("title %q\n  want %q\ndetail %q quote %q", c.Title, tc.want, c.Detail, c.Quote)
			}
		})
	}
}

func TestSpeak_ExternalAndNewsGolden(t *testing.T) {
	if got := externalTitle(false, "backup-done"); got != "backup-done sent you an alert." {
		t.Errorf("external: %q", got)
	}
	if got := externalTitle(true, "backup-done"); got != "backup-done ส่งการแจ้งเตือนมาครับ" {
		t.Errorf("external thai: %q", got)
	}
	it := perception.NewsItem{Asset: "BTC", EventType: "regulation", Direction: perception.NewsUp, Magnitude: perception.NewsMedium}
	for _, tc := range []struct {
		thai bool
		mod  func(*perception.NewsItem)
		want string
	}{
		{false, nil, "News on BTC: a regulation update that looks positive (medium impact)."},
		{false, func(i *perception.NewsItem) {
			i.EventType, i.Direction, i.Magnitude = "hack", perception.NewsDown, perception.NewsHigh
		},
			"News on BTC: a hack that looks negative (high impact)."},
		{false, func(i *perception.NewsItem) { i.EventType, i.Direction = "earnings", perception.NewsNeutral },
			"News on BTC: an earnings report that looks neutral (medium impact)."},
		{true, nil, "ข่าวเกี่ยวกับ BTC: ข่าวด้านกฎระเบียบ ซึ่งดูเป็นบวก (ผลกระทบปานกลาง) ครับ"},
		{true, func(i *perception.NewsItem) {
			i.EventType, i.Direction, i.Magnitude = "hack", perception.NewsDown, perception.NewsHigh
		},
			"ข่าวเกี่ยวกับ BTC: เหตุแฮ็ก ซึ่งดูเป็นลบ (ผลกระทบสูง) ครับ"},
	} {
		x := it
		if tc.mod != nil {
			tc.mod(&x)
		}
		if got := newsTitle(tc.thai, x); got != tc.want {
			t.Errorf("news(thai=%v) = %q, want %q", tc.thai, got, tc.want)
		}
	}
	srcs := []perception.NewsSource{{Domain: "a-news.com", URL: "https://a-news.com/x"}, {Domain: "b-wire.org"}}
	if got := strings.SplitN(newsQuote(false, it, srcs), "\n", 2)[0]; got != "Reported by 2 sources" {
		t.Errorf("quote header %q", got)
	}
	if got := strings.SplitN(newsQuote(true, it, srcs), "\n", 2)[0]; got != "รายงานโดย 2 แหล่งข่าว" {
		t.Errorf("thai quote header %q", got)
	}
}

// No message a trigger writes carries internal vocabulary or a raw float: no "tier", no
// "line 10.0%", no "·" chain, and no number with more digits than a person reads (the day
// start of 361937.94 is "361,938", never "361937.94").
func TestSpeak_NoInternalWordsOrRawFloats(t *testing.T) {
	var all []proactive.Candidate
	pf := worldmodel.PortfolioView{TotalUSD: 324207.94, ByClass: map[string]float64{"crypto": 324207.94}, UnpricedCount: 2}
	for _, cfg := range []PortfolioConfig{{}, thaiCfg()} {
		dd := mustDrawdown(t, cfg)
		for tier := 1; tier <= 3; tier++ {
			all = append(all, dd.candidate(drawRefDay, tier, 10.4, 10, time.Hour, 361937.94, pf, proactive.TrustExchange, noon))
			all = append(all, dd.candidate(drawRefPeak, tier, 12.34, 10, time.Hour, 369000.123, pf, proactive.TrustExchange, noon))
		}
		mv, _ := PortfolioFactories(cfg)[KindMoveVsVol](Spec{ID: "m", Kind: KindMoveVsVol, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
		for tier := 1; tier <= 3; tier++ {
			for _, protective := range []bool{false, true} {
				all = append(all, mv.(*moveVsVol).candidate(heldAsset{name: "BTC", class: "crypto", value: 63112.456},
					moveHit{window: "1h", ret: -0.08, refP: 98000.5, sigmaW: 0.021, tier: tier}, 90160.25, 0.177, 0.2, protective, proactive.TrustExchange, noon))
			}
		}
		ad, _ := PortfolioFactories(cfg)[KindAllocationDrift](Spec{ID: "a", Kind: KindAllocationDrift, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
		all = append(all, ad.(*allocDrift).candidate("crypto", 45.123, 40, 5.123, pf, proactive.TrustExchange, noon))
		sd, _ := PortfolioFactories(cfg)[KindDataStale](Spec{ID: "s", Kind: KindDataStale, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
		all = append(all, sd.(*dataStale).staleCandidate(StaleSource{Name: "market", ExpectedEvery: 2 * time.Minute}, 1, 13*time.Minute, false, noon, &pfView{now: noon}),
			sd.(*dataStale).staleCandidate(StaleSource{Name: "market", ExpectedEvery: 2 * time.Minute}, 1, 13*time.Minute, true, noon, &pfView{now: noon}),
			sd.(*dataStale).recoveredCandidate(StaleSource{Name: "market"}, 1, noon))
		lq, _ := PortfolioFactories(cfg)[KindLiquidationDistance](Spec{ID: "l", Kind: KindLiquidationDistance, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
		pos := longPos(noon, "BTC/USDT:USDT", 12.5, 0.01, 62000.5, 59520.25)
		for _, tier := range []int{liqTierWarning, liqTierCritical} {
			all = append(all, lq.(*liquidation).candidate("okx/main", pos, tier, true, 3.99, true, 83.333, proactive.TrustExchange, noon))
		}
	}
	for _, lang := range []string{"en", "th"} {
		lang := lang
		cc := CrossConfig{Language: func() string { return lang }}
		pc := &priceCross{p: PriceCrossParams{Provider: "binance", Symbol: "BTC/USDT", Direction: DirAbove, Threshold: 98098.5}, cfg: cc}
		all = append(all, pc.candidate(98500.123456, crossed{}, proactive.TrustExchange, crossView{now: noon}))
		ic := &indicatorCross{p: IndicatorCrossParams{Provider: "binance", Symbol: "BTC/USDT", Timeframe: "1h", Indicator: IndEMA, Period: 20, Direction: DirBelow, Threshold: 98098.5}, cfg: cc}
		all = append(all, ic.candidate(98000.987654, crossed{}, proactive.TrustExchange, crossView{now: noon}))
	}

	rawFloat := regexp.MustCompile(`\d{4,}\.\d{2}|\d{7,}`)
	banned := []string{"tier", "Tier", " · ", "(line", "เส้น ", "ref "}
	for _, c := range all {
		for _, text := range []string{c.Title, c.Detail} {
			for _, b := range banned {
				if strings.Contains(text, b) {
					t.Errorf("%q contains %q", text, b)
				}
			}
			if m := rawFloat.FindString(text); m != "" {
				t.Errorf("%q contains the unformatted number %q", text, m)
			}
		}
	}
	if len(all) < 30 {
		t.Fatalf("only %d candidates were checked", len(all))
	}
}

// A title that went over the registry's 500 bytes would be refused, and a refused alert is a
// lost alert; one over the digest's 160 characters would be cut mid-sentence. The longest
// names the owner can give (64-character pair, exchange and source names, a long account) must
// fit the first, and what a person really uses must fit the second, in both languages and with
// the standing-order prefix.
func TestSpeak_TitlesFitTheRegistryAndTheDigest(t *testing.T) {
	long := strings.Repeat("S", 29) + "/" + strings.Repeat("Q", 34) // 64 characters, a valid pair
	longName := strings.Repeat("p", 64)
	realistic := map[string]string{"pair": "BTC/USDT:USDT", "provider": "binance", "account": "okx/main", "source": "portfolio", "name": "nas-backup-job"}
	extreme := map[string]string{"pair": long, "provider": longName, "account": longName + "/" + longName, "source": longName, "name": longName}
	order := intentRef{id: "01HABCDEFGHJKMNPQRSTVWXYZ0", order: true}

	for _, thai := range []bool{false, true} {
		lang := "en"
		if thai {
			lang = "th"
		}
		cross := CrossConfig{Language: func() string { return lang }}
		pcfg := PortfolioConfig{Language: func() string { return lang }}
		for set, names := range map[string]map[string]string{"realistic": realistic, "extreme": extreme} {
			var titles []string
			add := func(s string) { titles = append(titles, s) }

			pc := &priceCross{p: PriceCrossParams{Provider: names["provider"], Symbol: names["pair"], Direction: DirAbove, Threshold: 98098.12345678}, cfg: cross}
			c := pc.candidate(98500.123456, crossed{}, proactive.TrustExchange, crossView{now: noon})
			add(order.shape(KindPriceCross, names["pair"], thai, c).Title)
			ic := &indicatorCross{p: IndicatorCrossParams{Provider: names["provider"], Symbol: names["pair"], Timeframe: "999w", Indicator: IndMACDSignal, Period: 499, Direction: DirBelow, Threshold: 98098.12345678}, cfg: cross}
			c = ic.candidate(98500.123456, crossed{}, proactive.TrustExchange, crossView{now: noon})
			add(order.shape(KindIndicatorCross, names["pair"], thai, c).Title)

			lq, _ := PortfolioFactories(pcfg)[KindLiquidationDistance](Spec{ID: "l", Kind: KindLiquidationDistance, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
			pos := longPos(noon, names["pair"], 12.5, 0.01, 62000.5, 59520.25)
			for _, tier := range []int{liqTierWarning, liqTierCritical} {
				add(lq.(*liquidation).candidate(names["account"], pos, tier, true, 100, true, 1234567.8, proactive.TrustExchange, noon).Title)
			}
			sd, _ := PortfolioFactories(pcfg)[KindDataStale](Spec{ID: "s", Kind: KindDataStale, Mode: ModeLive, Origin: "test", Params: json.RawMessage(`{}`)})
			src := StaleSource{Name: names["source"], ExpectedEvery: 100000 * time.Minute}
			add(sd.(*dataStale).staleCandidate(src, 1, 123456*time.Minute, false, noon, &pfView{now: noon}).Title)
			add(sd.(*dataStale).staleCandidate(src, 1, 123456*time.Minute, true, noon, &pfView{now: noon}).Title)
			add(sd.(*dataStale).recoveredCandidate(src, 1, noon).Title)
			for _, code := range []string{"margin_critical", "liquidation_distance_low", "delta_drift_high", "leg_mismatch", "spot_leg_not_visible", "funding_negative"} {
				add(dnTitle(thai, "999999999999", names["pair"], code, healthOf(code)))
			}
			add(externalTitle(thai, names["name"]))
			for _, mag := range []string{perception.NewsMedium, perception.NewsHigh} {
				add(newsTitle(thai, perception.NewsItem{Asset: "ABCDEFGHIJKL", EventType: "regulation", Direction: perception.NewsDown, Magnitude: mag}))
			}

			for _, title := range titles {
				if len(title) > MaxTitleBytes {
					t.Errorf("%s, thai=%v: a title is %d bytes, the registry refuses over %d: %q", set, thai, len(title), MaxTitleBytes, title)
				}
				if !utf8.ValidString(title) {
					t.Errorf("%s, thai=%v: a title is not valid text: %q", set, thai, title)
				}
				if n := utf8.RuneCountInString(title); set == "realistic" && n > 160 {
					t.Errorf("%s, thai=%v: a title is %d characters, the digest cuts at 160: %q", set, thai, n, title)
				}
			}
		}
	}
}
