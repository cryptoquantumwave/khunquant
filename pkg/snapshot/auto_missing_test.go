package snapshot

import (
	"slices"
	"testing"
)

func TestAutoNote_MissingAndUnpriced(t *testing.T) {
	missing, unpriced := []string{"okx/OKX Main", "?/?"}, []string{"bitkub/1:ZZZ"}
	for note, want := range map[string][2][]string{
		AutoNote:                        {nil, nil},
		AutoNoteWith(unpriced):          {nil, unpriced},
		AutoNoteFor(nil, missing):       {{"?/?", "okx/OKX Main"}, nil},
		AutoNoteFor(unpriced, missing):  {{"?/?", "okx/OKX Main"}, unpriced},
		AutoNote + "; unpriced=a/b:C,d": {nil, {"a/b:C", "d"}},
	} {
		if !IsAutoNote(note) || !slices.Equal(MissingFromNote(note), want[0]) || !slices.Equal(UnpricedFromNote(note), want[1]) {
			t.Errorf("%q: missing %q unpriced %q", note, MissingFromNote(note), UnpricedFromNote(note))
		}
	}
	if IsAutoNote(AutoNote+"; other") || MissingFromNote("x; missing=a") != nil {
		t.Error("another shape counts as automatic")
	}
}

func TestCollectResult_UnreadAccounts(t *testing.T) {
	r := &CollectResult{}
	r.addError("a/unpriced", "could not price: Z")
	r.addUnpriced("a/unpriced", []string{"Z"})
	r.addError("b/both", "could not price: Z")
	r.addUnpriced("b/both", []string{"Z"})
	r.addError("b/both", "no USDT conversion rate for THB")
	r.addError("c/down", "refused")
	r.addWalletError("d/wallet", "funding wallet: refused")
	got, ok := r.UnreadAccounts()
	if !ok || !slices.Equal(got, []string{"b/both", "c/down", "d/wallet"}) {
		t.Fatalf("unread = %q, %v", got, ok)
	}
	r.Errors = append(r.Errors, "something else failed")
	if _, ok := r.UnreadAccounts(); ok {
		t.Fatal("an error tied to no account was attributed")
	}
}
