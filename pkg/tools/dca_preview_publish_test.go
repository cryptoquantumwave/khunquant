package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

type chatSink struct {
	mu   sync.Mutex
	sent []bus.OutboundMessage
	err  error
}

func (s *chatSink) PublishOutbound(_ context.Context, m bus.OutboundMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.sent = append(s.sent, m)
	return nil
}

func (f *oneShotFix) publishing(sink *chatSink, thai bool) *CreateDCAPlanTool {
	return NewCreateDCAPlanTool(f.cfg, f.store, f.cron).WithPreview(sink, func() bool { return thai })
}

const previewEN = "```\n" + `PREVIEW - nothing has been created yet.

This plan places a REAL market order WITHOUT asking you again when its condition is met.

  Name:       SUI once oneshot-say
  Order:      SELL 300 THB of SUI/THB (worth now: about 12.5 SUI at 24 THB, about 12.50 USD)
  Venue:      oneshot-say, account "default"
  Condition:  rsi14 >= 70, where rsi14 = RSI(14) of SUI/THB on 15m candles
  Judged:     only on closed 15m candles, about 1 minute after each 15m candle closes. A move inside an open candle does not count.
  Right now:  NOT true (SUI/THB candle closed 12:00 UTC: rsi14=52.14, close=20.2)
  Times:      at most 1, then the plan turns itself off
  Expires:    2026-04-10 12:01 UTC (30 days from now, set because no end date was given)` +
	"\n```\n" + `Reply yes to create it, or tell me what to change.`

const previewTH = "```\n" + `ตัวอย่างก่อนยืนยัน - ยังไม่ได้สร้างอะไร

แผนนี้จะส่งคำสั่งตลาดด้วยเงินจริงเมื่อเงื่อนไขเป็นจริง โดยไม่ถามคุณอีก

  ชื่อ: SUI once oneshot-say
  คำสั่ง: ขาย 300 THB ของ SUI/THB (มูลค่าตอนนี้: ประมาณ 12.5 SUI ที่ราคา 24 THB, ประมาณ 12.50 USD)
  ที่: oneshot-say บัญชี "default"
  เงื่อนไข: rsi14 >= 70 โดย rsi14 = RSI(14) ของ SUI/THB บนแท่ง 15m
  ตรวจเมื่อ: เฉพาะแท่ง 15m ที่ปิดแล้ว ประมาณ 1 นาทีหลังแต่ละแท่งปิด การแกว่งภายในแท่งที่ยังไม่ปิดไม่นับ
  ตอนนี้: ยังไม่จริง (แท่งของ SUI/THB ปิดเวลา 12:00 UTC: rsi14=52.14, close=20.2)
  จำนวนครั้ง: ไม่เกิน 1 ครั้ง แล้วแผนจะปิดตัวเอง
  หมดอายุ: 2026-04-10 12:01 UTC (30 วันนับจากนี้ ตั้งให้เพราะไม่ได้ระบุวันสิ้นสุด)` +
	"\n```\n" + `ตอบว่า ตกลง เพื่อสร้างแผนนี้ หรือบอกสิ่งที่อยากแก้`

const warningsEN = "```\n" + `PREVIEW - nothing has been created yet.
The confirmation was not accepted: there was no preview of this exact order from the last hour. This is it.

This plan places a REAL market order WITHOUT asking you again when its condition is met.

  Name:       SUI once binanceth
  Order:      SELL 300 THB of SUI/THB (worth now: about 12.5 SUI at 24 THB, about 12.50 USD)
  Venue:      binanceth, account "main"
  Condition:  rsi14 >= 70, where rsi14 = RSI(14) of SUI/THB on 15m candles
  Judged:     only on closed 15m candles, at the times of your schedule '0 * * * *' (UTC). A move inside an open candle does not count.
  Right now:  NOT true (SUI/THB candle closed 12:00 UTC: rsi14=52.14, close=20.2)
  Times:      at most 1, then the plan turns itself off
  Expires:    2026-04-10 12:01 UTC (30 days from now, set because no end date was given)

WARNING: as things are now this order would be refused: the execute_dca_order tool is turned off, so nothing can place this order

WARNING: as things are now this order would be refused: the kill switch is engaged (/stop): scheduled orders are refused until you send /resume

WARNING: as things are now this order would be refused: account "main" on provider "binanceth" does not have "trade" permission — add it to config.exchanges.binanceth.accounts[].permissions

WARNING: as things are now this order would be refused: DCA order notional 12.50 USD exceeds configured max_dca_amount_per_order_usd 5.00

WARNING: as things are now this order would be refused: order notional 12.50 USD exceeds configured max_order_value_usd 6.00

WARNING: the schedule '0 * * * *' (UTC) checks less often than the 15m candles close: a crossing between two checks is missed.` +
	"\n```\n" + `Reply yes to create it, or tell me what to change.`

const warningsTH = "```\n" + `ตัวอย่างก่อนยืนยัน - ยังไม่ได้สร้างอะไร
ยังไม่รับการยืนยัน: ไม่มีตัวอย่างของคำสั่งนี้จากช่วงหนึ่งชั่วโมงที่ผ่านมา นี่คือตัวอย่าง

แผนนี้จะส่งคำสั่งตลาดด้วยเงินจริงเมื่อเงื่อนไขเป็นจริง โดยไม่ถามคุณอีก

  ชื่อ: SUI once binanceth
  คำสั่ง: ขาย 300 THB ของ SUI/THB (มูลค่าตอนนี้: ประมาณ 12.5 SUI ที่ราคา 24 THB, ประมาณ 12.50 USD)
  ที่: binanceth บัญชี "main"
  เงื่อนไข: rsi14 >= 70 โดย rsi14 = RSI(14) ของ SUI/THB บนแท่ง 15m
  ตรวจเมื่อ: เฉพาะแท่ง 15m ที่ปิดแล้ว ตามตารางเวลาของคุณ '0 * * * *' (UTC) การแกว่งภายในแท่งที่ยังไม่ปิดไม่นับ
  ตอนนี้: ยังไม่จริง (แท่งของ SUI/THB ปิดเวลา 12:00 UTC: rsi14=52.14, close=20.2)
  จำนวนครั้ง: ไม่เกิน 1 ครั้ง แล้วแผนจะปิดตัวเอง
  หมดอายุ: 2026-04-10 12:01 UTC (30 วันนับจากนี้ ตั้งให้เพราะไม่ได้ระบุวันสิ้นสุด)

คำเตือน: ตามสภาพตอนนี้คำสั่งนี้จะถูกปฏิเสธ: เครื่องมือส่งคำสั่ง DCA ถูกปิดอยู่

คำเตือน: ตามสภาพตอนนี้คำสั่งนี้จะถูกปฏิเสธ: สวิตช์หยุดฉุกเฉิน (/stop) เปิดอยู่ คำสั่งตามเวลาจะไม่ถูกส่งจนกว่าคุณจะส่ง /resume

คำเตือน: ตามสภาพตอนนี้คำสั่งนี้จะถูกปฏิเสธ: บัญชี "main" บน binanceth ไม่มีสิทธิ์ซื้อขาย หรือไม่พบบัญชีนี้ในการตั้งค่า

คำเตือน: ตามสภาพตอนนี้คำสั่งนี้จะถูกปฏิเสธ: มูลค่า 12.50 USD เกินเพดาน max_dca_amount_per_order_usd 5.00 USD

คำเตือน: ตามสภาพตอนนี้คำสั่งนี้จะถูกปฏิเสธ: มูลค่า 12.50 USD เกินเพดาน max_order_value_usd 6.00 USD

คำเตือน: ตารางเวลา '0 * * * *' (UTC) ตรวจห่างกว่าการปิดแท่ง 15m การข้ามเส้นระหว่างการตรวจสองครั้งจะถูกพลาด` +
	"\n```\n" + `ตอบว่า ตกลง เพื่อสร้างแผนนี้ หรือบอกสิ่งที่อยากแก้`

func TestPublishedPreview_Golden(t *testing.T) {
	for _, tc := range []struct {
		name string
		thai bool
		want string
	}{{"en", false, previewEN}, {"th", true, previewTH}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOneShotFix(t, "oneshot-say")
			f.closedAt()
			sink := &chatSink{}
			res := f.publishing(sink, tc.thai).Execute(chatCtx("1", "a", "t1"), oneShotArgs("oneshot-say", 1))
			if len(sink.sent) != 1 || sink.sent[0].Content != tc.want {
				t.Fatalf("published:\n%+v\nresult: %s", sink.sent, res.ForLLM)
			}
			if res.IsError || !res.Silent || res.ForUser != "" || !strings.Contains(res.ForLLM, tc.want) ||
				!strings.Contains(res.ForLLM, "has sent the owner the preview") || !strings.Contains(res.ForLLM, "Do not repeat or summarise") {
				t.Errorf("result: %+v", res)
			}
		})
	}
	for _, tc := range []struct {
		name string
		thai bool
		want string
	}{{"warnings en", false, warningsEN}, {"warnings th", true, warningsTH}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOneShotFix(t, "binanceth")
			f.closedAt()
			f.cfg.Exchanges.BinanceTH = config.BinanceTHExchangeConfig{Enabled: true, Accounts: []config.ExchangeAccount{
				{Name: "main", Permissions: []config.PermissionScope{config.ScopeMarketData}},
			}}
			f.cfg.Tools.ExecuteDCAOrder.Enabled = false
			f.cfg.TradingRisk.MaxDCAAmountPerOrderUSD, f.cfg.TradingRisk.MaxOrderValueUSD = 5, 6
			SetKillFlag(func() bool { return true })
			t.Cleanup(func() { SetKillFlag(nil) })
			args := oneShotArgs("binanceth", 1)
			args["account"], args["confirm"] = "main", true
			args["schedule"] = map[string]any{"cron": "0 * * * *"}
			sink := &chatSink{}
			f.publishing(sink, tc.thai).Execute(chatCtx("1", "a", "t1"), args)
			if len(sink.sent) != 1 || sink.sent[0].Content != tc.want {
				t.Fatalf("published:\n%+v", sink.sent)
			}
		})
	}
}

func TestPublishedPreview_OncePerPreviewAndOnlyThenConfirmable(t *testing.T) {
	f := newOneShotFix(t, "oneshot-once-said")
	f.closedAt()
	sink := &chatSink{err: errors.New("channel down")}
	tool := f.publishing(sink, false)
	call := func(chat, turn string, confirm bool) *ToolResult {
		args := oneShotArgs("oneshot-once-said", 1)
		if confirm {
			args["confirm"] = true
		}
		return tool.Execute(chatCtx("1", chat, turn), args)
	}

	res := call("a", "t1", false)
	if !res.IsError || !strings.Contains(res.ForLLM, "could not be shown") {
		t.Fatalf("result: %+v", res)
	}
	sink.err = nil
	// Nothing was shown, so nothing can be confirmed: this one shows it.
	call("a", "t2", true)
	f.assertNoPlan(t)
	if len(sink.sent) != 1 || !strings.Contains(sink.sent[0].Content, "confirmation was not accepted") {
		t.Fatalf("published: %+v", sink.sent)
	}
	for _, c := range []struct {
		turn    string
		confirm bool
	}{{"t2", false}, {"t2", true}, {"t3", false}} {
		if res = call("a", c.turn, c.confirm); res.IsError || !res.Silent || !strings.Contains(res.ForLLM, "already has this preview") {
			t.Fatalf("%+v: %+v", c, res)
		}
	}
	f.assertNoPlan(t)
	call("b", "t4", false)
	if len(sink.sent) != 2 {
		t.Fatalf("published %d times", len(sink.sent))
	}
	if sink.sent[0].Channel != "telegram" || sink.sent[0].ChatID != "a" || sink.sent[1].ChatID != "b" {
		t.Errorf("sent to %s/%s and %s/%s", sink.sent[0].Channel, sink.sent[0].ChatID, sink.sent[1].Channel, sink.sent[1].ChatID)
	}
	if res = call("a", "t5", true); res.IsError || !strings.Contains(res.ForUser, "created successfully") || len(sink.sent) != 2 {
		t.Fatalf("confirm: %+v", res)
	}
}

// The local console shows the result itself, and nothing is published.
func TestPublishedPreview_NotOnTheConsole(t *testing.T) {
	f := newOneShotFix(t, "oneshot-console")
	f.closedAt()
	sink := &chatSink{}
	ctx := WithToolContext(WithToolOrigin(context.Background(), OriginInternal), "cli", "direct")
	res := f.publishing(sink, false).Execute(ctx, oneShotArgs("oneshot-console", 1))
	if len(sink.sent) != 0 || res.Silent || !strings.Contains(res.ForUser, "PREVIEW") || !strings.Contains(res.ForUser, "confirm=true") {
		t.Fatalf("published %d, result %+v", len(sink.sent), res)
	}
}

// The wording of every line the two goldens above do not carry.
func TestPublishedPreview_OtherLines(t *testing.T) {
	f := newOneShotFix(t, "oneshot-lines")
	f.closedAt()
	candles := f.mock.candles
	end := oneShotStart.AddDate(0, 0, 30)
	base := func() (*dca.Plan, dcaPreviewOf) {
		p := &dca.Plan{
			ID: 7, Name: "n", Provider: "oneshot-lines", Symbol: "SUI/THB", Side: "sell", AmountPerOrder: 300, AmountUnit: "quote",
			FrequencyExpr: "0 9 * * *", Timezone: "UTC", MaxTotalExec: 3, EndDate: &end,
			Trigger: &dca.Trigger{Timeframe: "15m", Expression: "close > 1"},
		}
		return p, dcaPreviewOf{plan: p, derived: true, gridKnown: true}
	}
	for _, tc := range []struct {
		name   string
		change func(*dca.Plan, *dcaPreviewOf, *config.Config)
		broken bool
		noRate bool
		en, th []string
	}{
		{name: "already true", en: []string{
			"  Right now:  ALREADY TRUE (SUI/THB candle closed 12:00 UTC: close=20.2). The order is placed at the first check after you confirm.",
		}, th: []string{
			"  ตอนนี้: เป็นจริงแล้ว (แท่งของ SUI/THB ปิดเวลา 12:00 UTC: close=20.2) คำสั่งจะถูกส่งในการตรวจครั้งแรกหลังคุณยืนยัน",
		}},
		{name: "paper", change: func(_ *dca.Plan, _ *dcaPreviewOf, c *config.Config) { c.TradingRisk.PaperTradingMode = true }, en: []string{
			"[paper] This plan places a market order without asking you again when its condition is met. Paper trading is on, so the order would only be simulated.",
		}, th: []string{
			"[paper] แผนนี้จะส่งคำสั่งตลาดเมื่อเงื่อนไขเป็นจริง โดยไม่ถามคุณอีก ตอนนี้เปิดโหมดจำลองอยู่ คำสั่งจึงเป็นเพียงการจำลอง",
		}},
		{name: "change, no trigger, done, never", change: func(p *dca.Plan, in *dcaPreviewOf, _ *config.Config) {
			p.Trigger, p.EndDate, in.done, in.change = nil, nil, 1, true
		}, en: []string{
			"PREVIEW - nothing has been changed yet.",
			"This plan places a REAL market order WITHOUT asking you again at its scheduled times.",
			"  Plan:       7, as it would be after the change",
			"  Condition:  none: it trades at every time of the schedule '0 9 * * *' (UTC)",
			"  Times:      at most 3 in all, 1 done, then the plan turns itself off",
			"  Expires:    never",
			"Reply yes to apply it, or tell me what to change.",
		}, th: []string{
			"ตัวอย่างก่อนยืนยัน - ยังไม่ได้เปลี่ยนอะไร",
			"แผนนี้จะส่งคำสั่งตลาดด้วยเงินจริงตามตารางเวลา โดยไม่ถามคุณอีก",
			"  แผน: 7 ตามที่จะเป็นหลังการเปลี่ยน",
			"  เงื่อนไข: ไม่มี ซื้อขายทุกครั้งตามตารางเวลา '0 9 * * *' (UTC)",
			"  จำนวนครั้ง: รวมไม่เกิน 3 ครั้ง ทำไปแล้ว 1 ครั้ง แล้วแผนจะปิดตัวเอง",
			"  หมดอายุ: ไม่มีวันหมดอายุ",
			"ตอบว่า ตกลง เพื่อใช้การเปลี่ยนแปลงนี้ หรือบอกสิ่งที่อยากแก้",
		}},
		{name: "limit removed", change: func(_ *dca.Plan, in *dcaPreviewOf, _ *config.Config) { in.limitRemoved = true }, en: []string{
			"  Limit:      none per period any more",
		}, th: []string{
			"  เพดานต่อช่วง: ไม่มีเพดานต่อช่วงแล้ว",
		}},
		{name: "not judged, candle times unreadable", change: func(_ *dca.Plan, in *dcaPreviewOf, _ *config.Config) {
			in.gridKnown = false
			f.mock.candles = bars15m(f.now.Add(-5 * time.Hour))
		}, en: []string{
			"  Judged:     only on closed 15m candles, on the schedule '0 9 * * *' (UTC): the exchange's candle times could not be read, so it may check later than a candle closes. A move inside an open candle does not count.",
			"  Right now:  not judged: there is no closed candle recent enough",
		}, th: []string{
			"  ตรวจเมื่อ: เฉพาะแท่ง 15m ที่ปิดแล้ว ตามตารางเวลา '0 9 * * *' (UTC) อ่านเวลาแท่งของ exchange ไม่ได้ จึงอาจตรวจช้ากว่าเวลาที่แท่งปิด การแกว่งภายในแท่งที่ยังไม่ปิดไม่นับ",
			"  ตอนนี้: ยังไม่ตัดสิน ไม่มีแท่งที่ปิดแล้วที่ใหม่พอ",
		}},
		{name: "no USD rate", noRate: true, change: func(_ *dca.Plan, _ *dcaPreviewOf, c *config.Config) {
			c.TradingRisk.MaxDCAAmountPerOrderUSD, c.TradingRisk.MaxOrderValueUSD = 5, 6
		}, en: []string{
			"WARNING: as things are now this order would be refused: cannot determine the USD conversion rate of SUI/THB on oneshot-lines to enforce max_dca_amount_per_order_usd and max_order_value_usd (broker: no USD conversion rate for quote currency) — refusing the order rather than placing it unchecked",
		}, th: []string{
			"คำเตือน: ตามสภาพตอนนี้คำสั่งนี้จะถูกปฏิเสธ: ตีมูลค่าเป็น USD ไม่ได้ จึงตรวจเพดานไม่ได้ (max_dca_amount_per_order_usd 5.00, max_order_value_usd 6.00)",
		}},
		{name: "exchange down, value unknown", broken: true, change: func(_ *dca.Plan, _ *dcaPreviewOf, c *config.Config) {
			c.TradingRisk.MaxOrderValueUSD = 6
		}, en: []string{
			"  Order:      SELL 300 THB of SUI/THB (no price available to value it)",
			"  Right now:  could not be checked: the exchange's candles could not be read",
			"WARNING: as things are now this order would be refused: cannot determine the price of SUI/THB on oneshot-lines to enforce max_order_value_usd (no price) — refusing the order rather than placing it unchecked",
		}, th: []string{
			"  คำสั่ง: ขาย 300 THB ของ SUI/THB (ตอนนี้ตีมูลค่าไม่ได้ เพราะไม่มีราคา)",
			"  ตอนนี้: ตรวจไม่ได้ อ่านแท่งเทียนจาก exchange ไม่สำเร็จ",
			"คำเตือน: ตามสภาพตอนนี้คำสั่งนี้จะถูกปฏิเสธ: ตีมูลค่าเป็น USD ไม่ได้ จึงตรวจเพดานไม่ได้ (max_order_value_usd 6.00)",
		}},
	} {
		for thai, want := range map[bool][]string{false: tc.en, true: tc.th} {
			p, in := base()
			cfg := config.DefaultConfig()
			f.mock.candles = candles
			broker.ResetUSDRateCache()
			if tc.change != nil {
				tc.change(p, &in, cfg)
			}
			var md broker.MarketDataProvider = f.mock
			if tc.broken {
				md = brokenVenue{f.mock}
			}
			if tc.noRate {
				md = noRateVenue{f.mock}
			}
			got := dcaPreviewText(context.Background(), cfg, md, in, thai, true, "")
			lines := strings.Split(got, "\n")
			for _, w := range want {
				if !slices.Contains(lines, w) {
					t.Errorf("%s (thai %v): no line %q in:\n%s", tc.name, thai, w, got)
				}
			}
			if strings.Contains(got, "secret") {
				t.Errorf("%s: the exchange's own text is in the message:\n%s", tc.name, got)
			}
		}
	}
}

// brokenVenue fails every read with text the owner must not be sent.
type brokenVenue struct{ *oneShotMock }

func (brokenVenue) FetchTicker(context.Context, string) (ccxt.Ticker, error) {
	return ccxt.Ticker{}, errors.New("secret-exchange-text")
}

func (brokenVenue) FetchOHLCV(context.Context, string, string, *int64, int) ([]ccxt.OHLCV, error) {
	return nil, errors.New("secret-exchange-text")
}

// noRateVenue prices the plan's pair and nothing else.
type noRateVenue struct{ *oneShotMock }

func (v noRateVenue) FetchTicker(ctx context.Context, symbol string) (ccxt.Ticker, error) {
	if symbol != "SUI/THB" {
		return ccxt.Ticker{}, errors.New("secret-exchange-text")
	}
	return v.oneShotMock.FetchTicker(ctx, symbol)
}

// A backtick in the model's text cannot end the block the preview travels in.
func TestPublishedPreview_BlockCannotBeClosed(t *testing.T) {
	f := newOneShotFix(t, "oneshot-fence")
	f.closedAt()
	sink := &chatSink{}
	args := oneShotArgs("oneshot-fence", 1)
	args["plan_name"] = "a```b"
	f.publishing(sink, false).Execute(chatCtx("1", "a", "t1"), args)
	if len(sink.sent) != 1 || strings.Count(sink.sent[0].Content, "`") != 6 {
		t.Fatalf("published: %+v", sink.sent)
	}
}

// Text the model chose cannot add lines to what the system says.
func TestPublishedPreview_ModelTextStaysOnItsLine(t *testing.T) {
	f := newOneShotFix(t, "oneshot-inject")
	f.closedAt()
	sink := &chatSink{}
	args := oneShotArgs("oneshot-inject", 1)
	args["plan_name"] = "x\n  Times:      never\r\u2028more"
	f.publishing(sink, false).Execute(chatCtx("1", "a", "t1"), args)
	if len(sink.sent) != 1 {
		t.Fatal("not published")
	}
	got := sink.sent[0].Content
	if strings.Contains(got, "\n  Times:      never") || strings.ContainsAny(got, "\r\u2028") {
		t.Errorf("published:\n%q", got)
	}
}

func TestPublishedPreview_Update(t *testing.T) {
	f := newOneShotFix(t, "oneshot-say-update")
	f.closedAt()
	id := f.confirmed(t, "oneshot-say-update", 1)
	for thai, want := range map[bool][]string{
		false: {"PREVIEW - nothing has been changed yet.", "as it would be after the change", "Reply yes to apply it, or tell me what to change."},
		true: {"ยังไม่ได้เปลี่ยนอะไร", "ตามที่จะเป็นหลังการเปลี่ยน", "ตอบว่า ตกลง เพื่อใช้การเปลี่ยนแปลงนี้ หรือบอกสิ่งที่อยากแก้"},
	} {
		sink := &chatSink{}
		tool := NewUpdateDCAPlanTool(f.store, f.cron).WithPreview(sink, func() bool { return thai })
		chat := "en"
		if thai {
			chat = "th"
		}
		res := tool.Execute(chatCtx("1", chat, "t1"), map[string]any{"plan_id": float64(id), "guardrails": capArg(2)})
		if len(sink.sent) != 1 || !res.Silent || !strings.Contains(res.ForLLM, NameUpdateDCAPlan) {
			t.Fatalf("published %d: %+v", len(sink.sent), res)
		}
		for _, w := range want {
			if !strings.Contains(sink.sent[0].Content, w) {
				t.Errorf("no %q in:\n%s", w, sink.sent[0].Content)
			}
		}
		if p, _ := f.store.GetPlan(context.Background(), id); p.MaxTotalExec != 1 {
			t.Fatal("changed without a confirm")
		}
	}
}

// What the preview showed about where results go and how often it may trade is
// part of what the owner agreed to.
func TestPublishedPreview_ResultsToAndLimit(t *testing.T) {
	elsewhere := func(a map[string]any) { a["notify"] = map[string]any{"chat_id": "999"} }
	limited := func(period string) func(map[string]any) {
		return func(a map[string]any) {
			a["guardrails"] = map[string]any{"max_total_executions": float64(1), "max_executions_per_period": float64(1), "period": period}
		}
	}
	for i, tc := range []struct {
		name   string
		change func(map[string]any)
		thai   bool
		want   string
	}{
		{"chat en", elsewhere, false, "WARNING: Results to: telegram chat 999 - results go to another chat, not this one."},
		{"chat th", elsewhere, true, "คำเตือน: ส่งผลไปที่: telegram แชท 999 - ผลการซื้อขายจะถูกส่งไปแชทอื่น ไม่ใช่แชทนี้"},
		{"channel en", func(a map[string]any) { a["notify"] = map[string]any{"channel": "line"} }, false,
			"WARNING: Results to: line chat a - results go to another chat, not this one."},
		{"day en", limited("day"), false, "  Limit:      at most 1 per day"},
		{"day th", limited("day"), true, "  เพดานต่อช่วง: ไม่เกิน 1 ครั้งต่อวัน"},
		{"hour th", limited("hour"), true, "  เพดานต่อช่วง: ไม่เกิน 1 ครั้งต่อชั่วโมง"},
		{"week th", limited("week"), true, "  เพดานต่อช่วง: ไม่เกิน 1 ครั้งต่อสัปดาห์"},
	} {
		provider := fmt.Sprintf("oneshot-to-%d", i)
		f := newOneShotFix(t, provider)
		f.closedAt()
		sink := &chatSink{}
		tool := f.publishing(sink, tc.thai)
		args := oneShotArgs(provider, 1)
		tool.Execute(chatCtx("1", "a", "t1"), args)
		tc.change(args)
		args["confirm"] = true
		res := tool.Execute(chatCtx("1", "a", "t2"), args)
		f.assertNoPlan(t)
		if len(sink.sent) != 2 || !strings.Contains(res.ForLLM, "confirm=true was not accepted") {
			t.Fatalf("%s: published %d: %+v", tc.name, len(sink.sent), res)
		}
		first, second := sink.sent[0].Content, sink.sent[1].Content
		if strings.Contains(first, "Results to") || strings.Contains(first, "Limit:") {
			t.Errorf("%s: an ordinary preview says:\n%s", tc.name, first)
		}
		if !slices.Contains(strings.Split(second, "\n"), tc.want) || sink.sent[1].ChatID != "a" {
			t.Errorf("%s: no line %q in:\n%s", tc.name, tc.want, second)
		}
		if res = tool.Execute(chatCtx("1", "a", "t3"), args); res.IsError || !strings.Contains(res.ForUser, "created successfully") {
			t.Fatalf("%s: %+v", tc.name, res)
		}
	}
}

func TestPublishedPreview_UpdateOnlyNotify(t *testing.T) {
	f := newOneShotFix(t, "oneshot-move")
	f.closedAt()
	create := f.publishing(&chatSink{}, false)
	args := oneShotArgs("oneshot-move", 1)
	create.Execute(chatCtx("1", "a", "t1"), args)
	args["confirm"] = true
	create.Execute(chatCtx("1", "a", "t2"), args)
	plans, _ := f.store.ListPlans(context.Background(), dca.QueryFilter{})
	if len(plans) != 1 {
		t.Fatalf("plans = %d", len(plans))
	}
	id := plans[0].ID
	target := func() (string, string) {
		p := getDCAPlan(t, f.store, id)
		return p.NotifyChatID, f.cron.GetJob(p.CronJobID).Payload.To
	}

	sink := &chatSink{}
	update := NewUpdateDCAPlanTool(f.store, f.cron).WithPreview(sink, func() bool { return false })
	move := map[string]any{"plan_id": float64(id), "notify": map[string]any{"chat_id": "999"}}
	res := update.Execute(chatCtx("1", "a", "t3"), move)
	if len(sink.sent) != 1 || !strings.Contains(sink.sent[0].Content, "Results to: telegram chat 999") || sink.sent[0].ChatID != "a" {
		t.Fatalf("published %+v: %+v", sink.sent, res)
	}
	if plan, job := target(); plan != "a" || job != "a" {
		t.Fatalf("moved without a confirm: %s, %s", plan, job)
	}
	move["confirm"] = true
	if res = update.Execute(chatCtx("1", "a", "t4"), move); res.IsError {
		t.Fatalf("confirm: %+v", res)
	}
	// The gateway sends to the job's target.
	if plan, job := target(); plan != "999" || job != "999" {
		t.Errorf("after the confirm: plan %s, job %s", plan, job)
	}
}

// askPreview is one call for a preview of key, worded by render.
func askPreview(sink *chatSink, chat, key string, render func() string) *ToolResult {
	return dcaPreviewSender{pub: sink}.ask(chatCtx("1", chat, "t1"), key, false, NameCreateDCAPlan,
		func(bool, bool, string) string { return render() })
}

// Wording a preview reads the exchange: a slow one holds up nobody else's.
func TestPublishedPreview_SlowExchangeHoldsNobodyUp(t *testing.T) {
	clear(dcaPreviews.m)
	sink := &chatSink{}
	started, release, slow := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(slow)
		askPreview(sink, "a", "slow", func() string { close(started); <-release; return "slow" })
	}()
	<-started
	other := make(chan struct{})
	go func() {
		defer close(other)
		askPreview(sink, "b", "quick", func() string { return "quick" })
	}()
	select {
	case <-other:
	case <-time.After(5 * time.Second):
		t.Error("the second preview waited for the first one's exchange")
	}
	close(release)
	<-slow
	<-other
}

func TestPublishedPreview_TwoAtOncePublishOnce(t *testing.T) {
	clear(dcaPreviews.m)
	sink := &chatSink{}
	// Both word the preview before either sends it.
	var rendering, done sync.WaitGroup
	rendering.Add(2)
	done.Add(2)
	both := make(chan struct{})
	go func() { rendering.Wait(); close(both) }()
	for range 2 {
		go func() {
			defer done.Done()
			askPreview(sink, "a", "same", func() string {
				rendering.Done()
				select {
				case <-both:
				case <-time.After(5 * time.Second):
					t.Error("the two were not worded at once")
				}
				return "same"
			})
		}()
	}
	done.Wait()
	if len(sink.sent) != 1 {
		t.Errorf("published %d times", len(sink.sent))
	}
}
