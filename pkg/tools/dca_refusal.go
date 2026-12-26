package tools

import (
	"sync"

	"github.com/cryptoquantumwave/khunquant/pkg/dca"
)

// DCARefusal is where a scheduled run of a plan leaves what the code that tells the
// owner cannot read from the store: why it placed no order (one of pkg/dca's reasons,
// never an error's text), and an order of a run without a claim that has no row. The
// zero value is ready; a nil one records nothing.
type DCARefusal struct {
	mu   sync.Mutex
	code string
	// ordered stays true once an order was, or may have been, placed or simulated.
	ordered bool
	// unrecorded has the receipt of each such attempt until its row holds it.
	unrecorded map[*dcaAttempt]dca.Receipt
}

func (r *DCARefusal) set(code string) {
	if r == nil || code == "" {
		return
	}
	r.mu.Lock()
	r.code = code
	r.mu.Unlock()
}

// Code is the last reason recorded, "" for none.
func (r *DCARefusal) Code() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.code
}

// Ordered reports whether the run placed, simulated or may have placed an order. A
// claimed run that did not finish is known by its open claim, not by this.
func (r *DCARefusal) Ordered() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ordered || len(r.unrecorded) > 0
}

// Unrecorded returns the receipts of orders that no execution row holds.
func (r *DCARefusal) Unrecorded() []dca.Receipt {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []dca.Receipt
	for _, rec := range r.unrecorded {
		out = append(out, rec)
	}
	return out
}

func (r *DCARefusal) hold(a *dcaAttempt, rec dca.Receipt) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unrecorded == nil {
		r.unrecorded = map[*dcaAttempt]dca.Receipt{}
	}
	r.unrecorded[a] = rec
}

// settle ends what hold began: recorded when a row holds the receipt, else because
// there certainly is no order.
func (r *DCARefusal) settle(a *dcaAttempt, recorded bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.unrecorded, a)
	r.ordered = r.ordered || recorded
}

// because records why this attempt places nothing.
func (a *dcaAttempt) because(code string) *dcaAttempt {
	a.outcome().set(code)
	return a
}

func (a *dcaAttempt) outcome() *DCARefusal {
	s, _ := AutomationScopeFrom(a.ctx)
	return s.Refusal
}
