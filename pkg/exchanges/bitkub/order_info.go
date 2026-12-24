package bitkub

// order_info.go reads GET /api/v3/market/order-info, whose fields are not those of
// the other order endpoints, and remembers which side to ask it for.

import (
	"math"
	"strconv"
	"strings"
	"sync"

	ccxt "github.com/ccxt/ccxt/go/v4"
)

// bitkubOrderInfo is the documented order-info result. On a buy, amount, filled,
// remaining and each fill's amount are THB; on a sell they are crypto. The
// documentation says so of amount; for the rest it shows it in its buy example,
// whose fill of 98.15 at a rate of 291000 can only be THB.
type bitkubOrderInfo struct {
	ID            numericString `json:"id"`
	ClientID      string        `json:"client_id"`
	Amount        numericString `json:"amount"`
	Rate          numericString `json:"rate"`
	Fee           numericString `json:"fee"`
	Credit        numericString `json:"credit"` // the part of fee paid with fee credit
	Filled        numericString `json:"filled"`
	Status        string        `json:"status"` // "filled" | "unfilled" | "cancelled"
	PartialFilled bool          `json:"partial_filled"`
	Remaining     numericString `json:"remaining"`
	History       []bitkubFill  `json:"history"`
}

// feeGap is how far a buy's fills may fall short of what it says filled and still
// be taken as all of them: a fee's worth.
const feeGap = 0.005

// quantity reads a number from an order. Absent, unreadable, negative and
// non-finite are all "not said", never zero.
func quantity(n numericString) (float64, bool) {
	v, err := strconv.ParseFloat(n.String(), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

// orderInfoToCCXT converts an order-info result. symbol is the one asked about and
// side the one whose query answered: the result carries neither. Amounts are in
// base currency; what cannot be computed from the answer is left nil.
func orderInfoToCCXT(o bitkubOrderInfo, symbol, side string) ccxt.Order {
	sym := strings.ReplaceAll(strings.ToUpper(symbol), "_", "/")
	_, quote, _ := strings.Cut(sym, "/")
	id := o.ID.String()

	status := o.Status
	switch status {
	case "filled":
		status = "closed"
	case "cancelled":
		status = "canceled"
	case "unfilled":
		status = "open"
	}

	rate, _ := quantity(o.Rate)
	ordered, hasOrdered := quantity(o.Amount)
	filled, hasFilled := quantity(o.Filled)
	remaining, hasRemaining := quantity(o.Remaining)
	// More filled than ordered means the two are not in the same unit; nothing
	// filled beside a partial fill or a list of fills is no proof of nothing.
	if hasFilled && (hasOrdered && filled > ordered*(1+1e-6) || filled == 0 && (o.PartialFilled || len(o.History) > 0)) {
		hasFilled = false
	}

	// What the fills add up to: their amounts, and those at each fill's own rate.
	var sum, atRate float64
	for _, f := range o.History {
		a, okA := quantity(f.Amount)
		r, okR := quantity(f.Rate)
		if !okA || !okR || a == 0 || r == 0 {
			continue
		}
		sum += a
		if side == "buy" {
			atRate += a / r
		} else {
			atRate += a * r
		}
	}

	out := ccxt.Order{Id: &id, Symbol: &sym, Side: &side, Status: &status, Info: map[string]interface{}{
		"id": id, "client_id": o.ClientID, "status": o.Status, "amount": o.Amount, "rate": o.Rate,
		"filled": o.Filled, "remaining": o.Remaining, "fee": o.Fee, "credit": o.Credit,
	}}
	if rate > 0 {
		price, avg := rate, rate
		out.Price, out.Average = &price, &avg
	}
	if sum > 0 && atRate > 0 {
		avg := atRate / sum
		if side == "buy" {
			avg = sum / atRate
		}
		out.Average = &avg
	}
	fee, hasFee := quantity(o.Fee)
	if hasFee {
		cost, cur := fee, quote
		out.Fee = ccxt.Fee{Cost: &cost, Currency: &cur}
	}
	if len(o.History) > 0 && o.History[0].Timestamp > 0 {
		ts := int64(o.History[0].Timestamp)
		out.Timestamp = &ts
	}

	if side != "buy" {
		if hasOrdered {
			out.Amount = &ordered
		}
		if hasFilled {
			out.Filled = &filled
		}
		if hasRemaining {
			out.Remaining = &remaining
		}
		return out
	}

	if hasFilled {
		base, known := 0.0, filled == 0
		if !known {
			switch gap := filled - sum; {
			case sum > filled:
				base, known = atRate*filled/sum, true
			case gap <= filled*feeGap:
				base, known = atRate, true
			case rate > 0: // the rest filled at the order's rate or better
				base, known = atRate+gap/rate, true
			}
			// THB taken as a fee bought nothing.
			if credit, _ := quantity(o.Credit); fee > credit {
				base *= math.Max(filled-(fee-credit), 0) / filled
			}
		}
		if known {
			out.Filled = &base
		}
	}
	switch {
	case rate > 0 && hasOrdered:
		amount := ordered / rate
		out.Amount = &amount
	case status == "closed" && out.Filled != nil:
		amount := *out.Filled
		out.Amount = &amount
	}
	switch {
	case rate > 0 && hasRemaining:
		left := remaining / rate
		out.Remaining = &left
	case status == "closed":
		left := 0.0
		out.Remaining = &left
	}
	return out
}

// placedToCCXT converts the answer to a place order. It acknowledges the order: its
// "rec" is what is to be received, not what has been. amount is the base quantity
// ordered, nil when it is not known (a market buy spends THB).
func placedToCCXT(o bitkubOrder, amount *float64) ccxt.Order {
	id, typ, side, status := o.ID, o.Typ, o.Sd, "open"
	sym := strings.ReplaceAll(strings.ToUpper(o.Sym), "_", "/")
	filled := 0.0
	out := ccxt.Order{Id: &id, Symbol: &sym, Type: &typ, Side: &side, Status: &status, Filled: &filled, Info: map[string]interface{}{
		"id": o.ID, "sym": o.Sym, "sd": o.Sd, "typ": o.Typ, "rat": o.Rat, "amt": o.Amt, "rec": o.Rec, "fee": o.Fee,
		"ts": o.Ts, "ci": o.Ci,
	}}
	if amount != nil {
		a, left := *amount, *amount
		out.Amount, out.Remaining = &a, &left
	}
	if rat, ok := quantity(o.Rat); ok && rat > 0 {
		out.Price = &rat
	}
	if ts := int64(o.Ts); ts > 0 {
		if ts < 1e11 { // the documented answer counts seconds
			ts *= 1000
		}
		out.Timestamp = &ts
	}
	return out
}

// sideMemorySize bounds the orders whose side is remembered.
const sideMemorySize = 256

// placedSides are the sides of the orders this process placed. It is not the
// adapter's: a new adapter is made for every use.
var placedSides = struct {
	sync.Mutex
	m     map[string]string
	order []string
}{m: map[string]string{}}

func (b *BitkubExchange) orderKey(sym, id string) string {
	return b.apiKey + "\x00" + strings.ToLower(sym) + "\x00" + id
}

func (b *BitkubExchange) rememberSide(sym, id, side string) {
	if id == "" {
		return
	}
	key := b.orderKey(sym, id)
	placedSides.Lock()
	defer placedSides.Unlock()
	if _, ok := placedSides.m[key]; !ok {
		placedSides.order = append(placedSides.order, key)
		if len(placedSides.order) > sideMemorySize {
			delete(placedSides.m, placedSides.order[0])
			placedSides.order = placedSides.order[1:]
		}
	}
	placedSides.m[key] = side
}

// sidesFor is the sides to try for an order: the one it was placed with, and only
// that one, or else both.
func (b *BitkubExchange) sidesFor(sym, id string) []string {
	placedSides.Lock()
	defer placedSides.Unlock()
	if side, ok := placedSides.m[b.orderKey(sym, id)]; ok {
		return []string{side}
	}
	return []string{"buy", "sell"}
}
