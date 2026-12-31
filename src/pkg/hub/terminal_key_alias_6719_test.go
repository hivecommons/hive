package hub

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/terminalassert"
)

// The hub provisions the terminal signing key and the spoke self-derives it.
// Both sides feed the SAME domain-separation label into the same HMAC, so if
// the two labels ever differ the keys stop agreeing and every terminal
// assertion fails to verify — at runtime, on a live hive, not here.
//
// #6719: the hub side had been re-declared as a string literal. The values
// still matched, so nothing was broken; the invariant was simply no longer
// enforced by anything but coincidence. These tests enforce it.
//
// #29168: the single owner of the terminal-assertion key material is now the
// pkg/terminalassert leaf, and BOTH the hub constants and the spoke package
// must alias it — not each other, and not a hand-kept second copy. The spoke
// copy once drifted exactly this way (it lacked the leaf's lane-3 fallback),
// which left the log scrubber resolving "" where the mint path resolved a live
// key.
func TestHubAndSpokeTerminalConstantsAliasTheLeafDefinitions(t *testing.T) {
	if infoTerminalKey != terminalassert.InfoKey {
		t.Errorf("hub infoTerminalKey = %q, want terminalassert.InfoKey (%q)", infoTerminalKey, terminalassert.InfoKey)
	}
	if EnvTerminalKey != terminalassert.EnvTerminalKey {
		t.Errorf("hub EnvTerminalKey = %q, want terminalassert.EnvTerminalKey (%q)", EnvTerminalKey, terminalassert.EnvTerminalKey)
	}
	if spoke.InfoTerminalKey != terminalassert.InfoKey {
		t.Errorf("spoke.InfoTerminalKey = %q, want terminalassert.InfoKey (%q)", spoke.InfoTerminalKey, terminalassert.InfoKey)
	}
	if spoke.EnvTerminalKey != terminalassert.EnvTerminalKey {
		t.Errorf("spoke.EnvTerminalKey = %q, want terminalassert.EnvTerminalKey (%q)", spoke.EnvTerminalKey, terminalassert.EnvTerminalKey)
	}
}

// Equality alone cannot catch a regression: someone re-pasting the literal
// leaves the values equal and the test above green, which is precisely the
// state #6719 found. So assert the *link* rather than the value — the hub and
// spoke constants must be declared by referring to the terminalassert leaf,
// never by a literal.
func TestTerminalConstantsAreDeclaredAsAliasesNotLiterals(t *testing.T) {
	cases := []struct {
		file string
		want map[string]string
	}{
		{"self_upgrade.go", map[string]string{
			"infoTerminalKey": "terminalassert.InfoKey",
			"EnvTerminalKey":  "terminalassert.EnvTerminalKey",
		}},
		{"../spoke/terminal_assertion.go", map[string]string{
			"InfoTerminalKey": "terminalassert.InfoKey",
			"EnvTerminalKey":  "terminalassert.EnvTerminalKey",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			fset := token.NewFileSet()
			parsed, err := parser.ParseFile(fset, tc.file, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", tc.file, err)
			}

			found := map[string]bool{}
			ast.Inspect(parsed, func(n ast.Node) bool {
				spec, ok := n.(*ast.ValueSpec)
				if !ok {
					return true
				}
				for i, name := range spec.Names {
					wantExpr, tracked := tc.want[name.Name]
					if !tracked || i >= len(spec.Values) {
						continue
					}
					found[name.Name] = true

					if lit, isLit := spec.Values[i].(*ast.BasicLit); isLit {
						t.Errorf("%s is declared as the literal %s — it must alias %s so the "+
							"two sides cannot drift (#6719)", name.Name, lit.Value, wantExpr)
						continue
					}

					var got strings.Builder
					if sel, isSel := spec.Values[i].(*ast.SelectorExpr); isSel {
						if pkg, isIdent := sel.X.(*ast.Ident); isIdent {
							got.WriteString(pkg.Name + "." + sel.Sel.Name)
						}
					}
					if got.String() != wantExpr {
						t.Errorf("%s is declared as %q, want %q", name.Name, got.String(), wantExpr)
					}
				}
				return true
			})

			for name := range tc.want {
				if !found[name] {
					t.Errorf("%s declares no constant named %s — if it moved, move this guard with it", tc.file, name)
				}
			}
		})
	}
}
