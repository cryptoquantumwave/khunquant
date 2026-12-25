package triggers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// Every kind of trigger is a kind of message with a setting of its own: a new one is named in
// wording.triggerKinds, or its messages would count as the system's.
func TestEveryTriggerKindHasAKindOfMessage(t *testing.T) {
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, f := range pkgs["triggers"].Files {
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, s := range g.Specs {
				v := s.(*ast.ValueSpec)
				if !strings.HasPrefix(v.Names[0].Name, "Kind") || len(v.Values) != 1 {
					continue
				}
				kind, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
				if err != nil {
					t.Fatal(err)
				}
				found++
				got := wording.OfCandidate(proactive.Candidate{TriggerID: kind + ":x"})
				if (got == wording.System) != (kind == KindExternal) {
					t.Errorf("%s (%q) is a message of kind %s", v.Names[0].Name, kind, got)
				}
			}
		}
	}
	if found < 12 {
		t.Fatalf("only %d kinds found: the scan is broken", found)
	}
}
