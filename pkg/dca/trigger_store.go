package dca

import (
	"encoding/json"
	"errors"
	"fmt"
)

// unreadableExpression stands where the expression of a condition would be when
// the reader must not judge it. No version can compile it, so a plan that carries
// it never trades.
const unreadableExpression = "condition_needs_a_newer_version"

var errUnreadable = errors.New("this version cannot read the plan's condition, so the plan does not trade; set the condition again")

// Unreadable reports whether the stored condition could not be read.
func (t *Trigger) Unreadable() bool { return t != nil && t.Expression == unreadableExpression }

// storedTrigger is a trigger as the database holds it. One on another market than
// the plan's keeps its market and expression under Market: a version that does not
// know the key would judge the expression on the plan's own symbol, so all it is
// given is unreadableExpression.
type storedTrigger struct {
	Trigger
	Market *storedMarket `json:"market,omitempty"`
}

type storedMarket struct {
	Symbol     string `json:"symbol"`
	Expression string `json:"expression"`
}

func encodeTrigger(p *Plan) (*string, error) {
	if p.Trigger == nil {
		return nil, nil
	}
	st := storedTrigger{Trigger: *p.Trigger}
	st.Symbol = ""
	if on := p.ConditionSymbol(); on != p.Symbol {
		st.Market = &storedMarket{Symbol: on, Expression: st.Expression}
		st.Expression = unreadableExpression
	}
	b, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("dca: marshal trigger: %w", err)
	}
	s := string(b)
	return &s, nil
}

// decodeTrigger never returns nil: a plan whose condition was lost would trade
// without one.
func decodeTrigger(raw string) *Trigger {
	var st storedTrigger
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return &Trigger{Expression: unreadableExpression}
	}
	t := st.Trigger
	if st.Market != nil {
		t.Symbol, t.Expression = st.Market.Symbol, st.Market.Expression
		if t.Symbol == "" || t.Expression == "" {
			t.Expression = unreadableExpression
		}
	}
	return &t
}
