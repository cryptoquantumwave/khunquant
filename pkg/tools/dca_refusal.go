package tools

import "sync"

// DCARefusal is where a scheduled run of a plan leaves why it placed no order, for
// the code that tells the owner: one of pkg/dca's reasons, never an error's text.
// The zero value is ready; a nil one records nothing.
type DCARefusal struct {
	mu   sync.Mutex
	code string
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

// because records why this attempt places nothing.
func (a *dcaAttempt) because(code string) *dcaAttempt {
	s, _ := AutomationScopeFrom(a.ctx)
	s.Refusal.set(code)
	return a
}
