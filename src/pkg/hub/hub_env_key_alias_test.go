package hub

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// The dedicated spoke-side env-var names declared in hub_env_key_aliases.go are
// wire contracts with the spoke: the hub provisions these names onto spoke
// Deployments (perhive_env_reconcile.go) and the spoke reads them back, so a
// divergent spelling compiles green on both sides and breaks key agreement
// only at runtime, on live hives. #6719 caught exactly this for
// EnvTerminalKey (self_upgrade.go now aliases it); #29169 extends the same
// enforcement to the set that had been re-declared as independent literals on
// both sides (the block lives in its own file so hub_keys.go stays under the
// file-size ratchet).
//
// The spoke side also feeds the crux tmux credential strip list
// (inheritedCredentialEnvVars in the nested crux module, which cannot import
// this module), so a rename here that misses the strip list would deliver the
// per-hive signing key into every agent pane. The registry in
// internal/testutil/secret_env_contract.txt holds that cross-module half.
func TestHubEnvConstantsAliasTheSpokeDefinitions(t *testing.T) {
	// The spoke declarations are the leaf owners; read their values through
	// the package, the same way the hub side now does, so a value change on
	// either side fails here.
	spokeDefs := map[string]string{
		"EnvHeartbeatKey":     spoke.EnvHeartbeatKey,
		"EnvSessionKey":       spoke.EnvSessionKey,
		"EnvSSOPublicKey":     spoke.EnvSSOPublicKey,
		"EnvInviteKey":        spoke.EnvInviteKey,
		"EnvCustomerMatchKey": spoke.EnvCustomerMatchKey,
	}
	hubDefs := map[string]string{
		"EnvHeartbeatKey":     EnvHeartbeatKey,
		"EnvSessionKey":       EnvSessionKey,
		"EnvSSOPublicKey":     EnvSSOPublicKey,
		"EnvInviteKey":        EnvInviteKey,
		"EnvCustomerMatchKey": EnvCustomerMatchKey,
	}
	for name, want := range spokeDefs {
		if got := hubDefs[name]; got != want {
			t.Errorf("%s = %q, want spoke.%s (%q)", name, got, name, want)
		}
	}
}

// Equality alone cannot catch a regression: someone re-pasting the literal
// leaves the values equal and the test above green, which is precisely the
// state #6719 found. So assert the *link* rather than the value — these
// constants must be declared by referring to the spoke package, never by a
// literal (the TestTerminalConstantsAreDeclaredAsAliasesNotLiterals pattern
// from terminal_key_alias_6719_test.go, applied to the hub env keys).
func TestHubEnvConstantsAreDeclaredAsAliasesNotLiterals(t *testing.T) {
	const file = "hub_env_key_aliases.go"

	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}

	want := map[string]string{
		"EnvHeartbeatKey":     "spoke.EnvHeartbeatKey",
		"EnvSessionKey":       "spoke.EnvSessionKey",
		"EnvSSOPublicKey":     "spoke.EnvSSOPublicKey",
		"EnvInviteKey":        "spoke.EnvInviteKey",
		"EnvCustomerMatchKey": "spoke.EnvCustomerMatchKey",
	}
	found := map[string]bool{}

	ast.Inspect(parsed, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			wantExpr, tracked := want[name.Name]
			if !tracked || i >= len(spec.Values) {
				continue
			}
			found[name.Name] = true

			if lit, isLit := spec.Values[i].(*ast.BasicLit); isLit {
				t.Errorf("%s is declared as the literal %s — it must alias %s so the "+
					"two sides cannot drift (#6719, #29169)", name.Name, lit.Value, wantExpr)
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

	for name := range want {
		if !found[name] {
			t.Errorf("%s declares no constant named %s — if it moved, move this guard with it", file, name)
		}
	}
}
