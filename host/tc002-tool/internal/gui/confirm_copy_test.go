package gui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"

	"tc002-tool/internal/installer"
)

// engineConfirmKinds parses the installer's events.go for ConfirmKind constants.
func engineConfirmKinds(t *testing.T) []installer.ConfirmKind {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "installer", "events.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []installer.ConfirmKind
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			if ident, ok := value.Type.(*ast.Ident); !ok || ident.Name != "ConfirmKind" {
				continue
			}
			for _, v := range value.Values {
				lit, ok := v.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("ConfirmKind constant %s is not a string literal", value.Names[0].Name)
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				kinds = append(kinds, installer.ConfirmKind(s))
			}
		}
	}
	return kinds
}

func TestEveryConfirmKindHasModalCopy(t *testing.T) {
	kinds := engineConfirmKinds(t)
	if len(kinds) < 3 {
		t.Fatalf("found only %v in events.go; the parser no longer matches its layout", kinds)
	}
	kinds = append(kinds, ConfirmSwitcherPassword, ConfirmStageUSB, ConfirmStage1Upgrade, ConfirmToolboxInstall, ConfirmToolboxRemove)
	for _, kind := range kinds {
		c := copyFor(kind)
		if c == nil {
			t.Errorf("ConfirmKind %q has no modal copy in confirm_copy.go", kind)
			continue
		}
		if c.Level != levelDanger && c.Level != levelWarning {
			t.Errorf("%s: level %q", kind, c.Level)
		}
		if c.Title == "" || c.Risk == "" || c.BackedUp == "" || c.Recovery == "" || c.Action == "" || c.Checks == nil {
			t.Errorf("%s: incomplete copy %+v", kind, c)
		}
		switch c.Mode {
		case modeHold:
		case modeTypeWord:
			if c.Word == "" {
				t.Errorf("%s: typed confirmation without a word", kind)
			}
		default:
			t.Errorf("%s: mode %q is neither type-word nor hold", kind, c.Mode)
		}
	}
	if len(confirmCopy) != len(kinds) {
		t.Errorf("confirm_copy.go has %d entries for %d known kinds", len(confirmCopy), len(kinds))
	}
}
