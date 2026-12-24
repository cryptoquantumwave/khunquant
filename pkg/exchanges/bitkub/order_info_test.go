package bitkub

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
)

// orderVenue is a fake Bitkub. info answers order-info by the side asked, in the
// documented shape; a side with no answer gets an error code.
type orderVenue struct {
	mu    sync.Mutex
	info  map[string]string
	place string
	asked []string // "info buy", "cancel sell"
}

func (v *orderVenue) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		defer v.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/order-info"):
			sd := r.URL.Query().Get("sd")
			v.asked = append(v.asked, "info "+sd)
			if body, ok := v.info[sd]; ok {
				_, _ = io.WriteString(w, body)
				return
			}
			_, _ = io.WriteString(w, `{"error":21}`)
		case strings.HasSuffix(r.URL.Path, "/cancel-order"):
			var body struct{ Sd string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			v.asked = append(v.asked, "cancel "+body.Sd)
			if _, ok := v.info[body.Sd]; !ok {
				_, _ = io.WriteString(w, `{"error":21}`)
				return
			}
			_, _ = io.WriteString(w, `{"error":0}`)
		default:
			_, _ = io.WriteString(w, v.place)
		}
	}))
	t.Cleanup(srv.Close)
	sandbox.SetGlobalState(true, srv.URL)
	t.Cleanup(func() { sandbox.SetGlobalState(false, "") })
}

// adapter is a new adapter, as the registered factories make one for every use.
func adapter(t *testing.T, key string) *BitkubBrokerAdapter {
	t.Helper()
	creds := config.ExchangeAccount{}
	creds.APIKey = *config.NewSecureString(key)
	creds.Secret = *config.NewSecureString("test-secret")
	ex, err := NewBitkubExchange(creds)
	if err != nil {
		t.Fatal(err)
	}
	return &BitkubBrokerAdapter{BitkubExchange: ex}
}

// orderInfo is the documented order-info answer with these fields changed.
func orderInfo(fields string) string {
	m := map[string]any{}
	doc := `{"id":"289","first":"289","parent":"0","last":"316","client_id":"","post_only":false,"amount":"12.5","rate":0,"fee":0.75,
		"credit":0.75,"filled":0,"total":12.5,"status":"unfilled","partial_filled":false,"remaining":12.5,"history":[]}`
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		panic(err)
	}
	if err := json.Unmarshal([]byte("{"+fields+"}"), &m); err != nil {
		panic(err)
	}
	b, _ := json.Marshal(map[string]any{"error": 0, "result": m})
	return string(b)
}

func num(p *float64) float64 {
	if p == nil {
		return -1 // not reported
	}
	return *p
}

func near(a, b float64) bool { return math.Abs(a-b) <= 1e-9*math.Max(1, math.Abs(b)) }

func check(t *testing.T, name string, o ccxt.Order, status string, amount, filled, avg float64) {
	t.Helper()
	got := ""
	if o.Status != nil {
		got = *o.Status
	}
	if got != status || !near(num(o.Amount), amount) || !near(num(o.Filled), filled) || !near(num(o.Average), avg) {
		t.Errorf("%s: status %q amount %v filled %v average %v, want %q %v %v %v",
			name, got, num(o.Amount), num(o.Filled), num(o.Average), status, amount, filled, avg)
	}
}

const twoFills = `"history":[{"amount":10,"rate":24,"fee":0.6,"credit":0.6,"id":"289","timestamp":1702466375000,"txn_id":"A"},
	{"amount":2.5,"rate":23,"fee":0.15,"credit":0.15,"id":"289","timestamp":1702466376000,"txn_id":"B"}]`

func TestFetchOrder_DocumentedSell(t *testing.T) {
	for _, tc := range []struct {
		name, fields        string
		status              string
		amount, filled, avg float64 // -1: not reported
	}{
		{"filled", `"status":"filled","filled":12.5,"remaining":0,` + twoFills, "closed", 12.5, 12.5, 23.8},
		{"partial", `"partial_filled":true,"filled":5,"remaining":7.5,"history":[{"amount":5,"rate":24}]`, "open", 12.5, 5, 24},
		{"cancelled after a partial", `"status":"cancelled","partial_filled":true,"filled":5,"remaining":7.5,"history":[{"amount":5,"rate":24}]`, "canceled", 12.5, 5, 24},
		{"cancelled with nothing", `"status":"cancelled"`, "canceled", 12.5, 0, -1},
		{"limit with no history", `"status":"filled","filled":12.5,"remaining":0,"rate":24`, "closed", 12.5, 12.5, 24},
		{"market, rate 0, no history", `"status":"filled","filled":12.5,"remaining":0`, "closed", 12.5, 12.5, -1},
		{"unknown status", `"status":"expired_soon","filled":5,"history":[{"amount":5,"rate":24}]`, "expired_soon", 12.5, 5, 24},
		{"filled is not a number", `"status":"cancelled","filled":"NaN"`, "canceled", 12.5, -1, -1},
		{"filled is infinite", `"status":"filled","filled":"Inf"`, "closed", 12.5, -1, -1},
		{"filled is null", `"status":"cancelled","filled":null`, "canceled", 12.5, -1, -1},
		{"zero that says partial", `"status":"cancelled","partial_filled":true,"filled":0`, "canceled", 12.5, -1, -1},
		{"more filled than ordered", `"status":"filled","filled":300`, "closed", 12.5, -1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &orderVenue{info: map[string]string{"sell": orderInfo(tc.fields)}}
			v.start(t)
			o, err := adapter(t, "sell-"+tc.name).FetchOrder(context.Background(), "289", "SUI/THB")
			if err != nil {
				t.Fatal(err)
			}
			check(t, tc.name, o, tc.status, tc.amount, tc.filled, tc.avg)
			if o.Side == nil || *o.Side != "sell" || o.Symbol == nil || *o.Symbol != "SUI/THB" || o.Id == nil || *o.Id != "289" {
				t.Errorf("side/symbol/id: %v %v %v", o.Side, o.Symbol, o.Id)
			}
			if o.Fee.Cost == nil || *o.Fee.Cost != 0.75 || o.Fee.Currency == nil || *o.Fee.Currency != "THB" {
				t.Errorf("fee: %+v", o.Fee)
			}
		})
	}
}

// A buy's amounts are THB; the base quantity comes from the fills' own rates.
func TestFetchOrder_DocumentedBuy(t *testing.T) {
	const bought = `"amount":"4000","total":4000,"fee":10,"credit":10,`
	for _, tc := range []struct {
		name, fields        string
		status              string
		amount, filled, avg float64
	}{
		{
			"filled", bought + `"status":"filled","rate":291000,"filled":4000,"remaining":0,"history":[{"amount":1000,"rate":250000},{"amount":3000,"rate":300000}]`,
			"closed", 4000.0 / 291000, 1000.0/250000 + 3000.0/300000, 4000 / (1000.0/250000 + 3000.0/300000),
		},
		{ // the doc's own example: its one fill is a small part of what filled
			"history covers part", bought + `"status":"filled","rate":291000,"filled":3999.97,"remaining":0,"history":[{"amount":98.14848,"rate":291000}]`,
			"closed", 4000.0 / 291000, 3999.97 / 291000, 291000,
		},
		{
			"fee not covered by credit", `"amount":"4000","fee":10,"credit":0,"status":"filled","filled":4000,"remaining":0,"history":[{"amount":4000,"rate":250000}]`,
			"closed", 3990.0 / 250000, 3990.0 / 250000, 250000,
		},
		{
			"market, full history", bought + `"status":"filled","filled":4000,"remaining":0,"history":[{"amount":4000,"rate":250000}]`,
			"closed", 0.016, 0.016, 250000,
		},
		{"market, rate 0, no history", bought + `"status":"filled","filled":4000,"remaining":0`, "closed", -1, -1, -1},
		{"market, history covers part", bought + `"status":"filled","filled":4000,"remaining":0,"history":[{"amount":100,"rate":250000}]`, "closed", -1, -1, 250000},
		{"cancelled with nothing", bought + `"status":"cancelled","rate":250000`, "canceled", 0.016, 0, 250000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &orderVenue{info: map[string]string{"buy": orderInfo(tc.fields)}}
			v.start(t)
			o, err := adapter(t, "buy-"+tc.name).FetchOrder(context.Background(), "289", "BTC/THB")
			if err != nil {
				t.Fatal(err)
			}
			check(t, tc.name, o, tc.status, tc.amount, tc.filled, tc.avg)
			if o.Side == nil || *o.Side != "buy" {
				t.Errorf("side: %v", o.Side)
			}
		})
	}
}

func TestFetchOrder_WhichSide(t *testing.T) {
	sold := orderInfo(`"status":"filled","filled":12.5`)
	for name, wrong := range map[string]string{
		"an error code":   `{"error":21}`,
		"an empty result": `{"error":0,"result":{}}`,
		"another order":   orderInfo(`"id":"999","status":"filled","filled":1`),
	} {
		v := &orderVenue{info: map[string]string{"buy": wrong, "sell": sold}}
		v.start(t)
		o, err := adapter(t, "unknown-"+name).FetchOrder(context.Background(), "289", "SUI/THB")
		if err != nil || o.Side == nil || *o.Side != "sell" || !slices.Equal(v.asked, []string{"info buy", "info sell"}) {
			t.Errorf("%s: asked %v, %v, %v", name, v.asked, o.Side, err)
		}
	}
}

// The side of an order this adapter placed is asked first, whichever adapter asks.
func TestFetchOrder_RemembersThePlacedSide(t *testing.T) {
	v := &orderVenue{
		place: `{"error":0,"result":{"id":"289","typ":"market","amt":12.5,"rat":0,"rec":300,"ts":"1533834844"}}`,
		info:  map[string]string{"sell": orderInfo(`"status":"filled","filled":12.5`), "buy": orderInfo(`"status":"filled","filled":1`)},
	}
	v.start(t)
	if _, err := adapter(t, "memory").CreateOrder(context.Background(), "SUI/THB", "market", "sell", 12.5, nil, nil); err != nil {
		t.Fatal(err)
	}
	o, err := adapter(t, "memory").FetchOrder(context.Background(), "289", "SUI/THB")
	if err != nil || o.Side == nil || *o.Side != "sell" {
		t.Fatalf("%v %v", o.Side, err)
	}
	if _, err := adapter(t, "memory").CancelOrder(context.Background(), "289", "SUI/THB"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"info sell", "cancel sell", "info sell"}; !slices.Equal(v.asked, want) {
		t.Errorf("asked %v, want %v", v.asked, want)
	}

	// A remembered order is never read from the other side's answer.
	delete(v.info, "sell")
	v.asked = nil
	if o, err := adapter(t, "memory").FetchOrder(context.Background(), "289", "SUI/THB"); err == nil || !slices.Equal(v.asked, []string{"info sell"}) {
		t.Errorf("asked %v: %+v, %v", v.asked, o.Side, err)
	}
}

func TestCancelOrder_KeepsThePartialFill(t *testing.T) {
	v := &orderVenue{info: map[string]string{"sell": orderInfo(`"partial_filled":true,"filled":5,"history":[{"amount":5,"rate":24}]`)}}
	v.start(t)
	o, err := adapter(t, "cancel").CancelOrder(context.Background(), "289", "SUI/THB")
	if err != nil {
		t.Fatal(err)
	}
	check(t, "cancel", o, "canceled", 12.5, 5, 24)
}

// The place answer's "rec" is what will be received, not a fill.
func TestCreateOrder_AnswerIsAnAcknowledgement(t *testing.T) {
	price := 24.0
	for _, tc := range []struct {
		name, side, typ string
		price           *float64
		ack             string
		amount          float64
	}{
		{"market sell", "sell", "market", nil, `"amt":12.5,"rat":0,"rec":300`, 12.5},
		{"limit sell", "sell", "limit", &price, `"amt":12.5,"rat":24,"rec":300`, 12.5},
		{"limit buy", "buy", "limit", &price, `"amt":300,"rat":24,"rec":12.5`, 12.5},
		{"market buy", "buy", "market", nil, `"amt":300,"rat":0,"rec":12.5`, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &orderVenue{place: `{"error":0,"result":{"id":"7","typ":"` + tc.typ + `","fee":0.75,"cre":0.75,"ts":"1533834844",` + tc.ack + `}}`}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/ticker") {
					_, _ = io.WriteString(w, `[{"symbol":"SUI_THB","last":"24"}]`)
					return
				}
				_, _ = io.WriteString(w, v.place)
			}))
			t.Cleanup(srv.Close)
			sandbox.SetGlobalState(true, srv.URL)
			t.Cleanup(func() { sandbox.SetGlobalState(false, "") })
			o, err := adapter(t, "ack-"+tc.name).CreateOrder(context.Background(), "SUI/THB", tc.typ, tc.side, 12.5, tc.price, nil)
			if err != nil {
				t.Fatal(err)
			}
			check(t, tc.name, o, "open", tc.amount, 0, -1)
			if o.Id == nil || *o.Id != "7" || o.Side == nil || *o.Side != tc.side || o.Fee.Cost != nil {
				t.Errorf("id %v side %v fee %v", o.Id, o.Side, o.Fee.Cost)
			}
			if (tc.price == nil) != (o.Price == nil) {
				t.Errorf("price: %v", num(o.Price))
			}
			if o.Timestamp == nil || *o.Timestamp != 1533834844000 {
				t.Errorf("timestamp: %v", o.Timestamp)
			}
		})
	}
}
