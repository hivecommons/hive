package testutil

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The secret env-var contract registry (hivecommons/hive#29169).
//
// The names of the hive process's secret environment variables are a wire
// contract between the two Go modules under src/: the root module declares
// them (the spoke leaf, terminalassert, the dashboard's session gate), and
// the nested crux module — which deliberately never requires the root module
// (src/go.work), so it cannot import a single one of those declarations —
// hand-copies them into inheritedCredentialEnvVars, the tmux credential
// strip list that keeps hive-process secrets out of every agent pane.
// Nothing else held the two sides together: the wire-contract ratchet's
// literal classes are X-Hive-* headers and /data, /tmp/.hive-* and
// /var/run/hive* paths, and env-var names match no class. A root-side rename
// compiled green in both modules (crux cannot even see the root constant)
// and left the strip list stripping a name nothing sets, delivering the
// renamed per-hive signing key into the tmux global environment of every
// agent pane. The same shape was already live inside the root module:
// EnvHeartbeatKey was an independent literal in both pkg/hub and pkg/hub/spoke.
//
// The registry is secret_env_contract.txt beside this test. Each line is a
// name plus the leaf declarations that own it (file:ConstName, relative to
// src/). This test, the root-side half, requires each named declaration to
// exist and to hold the registry name as its literal value, and requires a
// name with no owning declaration to still appear as a quoted literal in a
// root-module source file. The crux-side half
// (crux/agent/manager_tmux_env_contract_test.go) requires the strip list to
// cover every registry name. Together: a rename fails here until the
// registry follows, then fails in crux until the strip list follows.
//
// The registry only tightens in coverage: removing a name is a deliberate
// retirement (the root-side checks fail until the line goes, and the crux
// coverage test stops requiring it), and a new hub-injected secret fails the
// crux side the moment it is listed — the strip list must follow in the same
// PR.

// secretEnvContractFile is the registry, beside this test.
const secretEnvContractFile = "secret_env_contract.txt"

// secretEnvNameRE is the shape every registry entry must have: an
// upper-snake-case environment variable name.
var secretEnvNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// secretEnvRoot is the src/ module root, relative to this package's
// directory. Owner paths in the registry are relative to it.
var secretEnvRoot = filepath.Join("..", "..")

// secretEnvEntry is one registry line: a name and the leaf declarations
// (file + constant) that own it in the root module.
type secretEnvEntry struct {
	name   string
	owners []secretEnvOwner
}

type secretEnvOwner struct {
	file string // relative to src/
	name string // the declared constant's name
}

// readSecretEnvContract loads the registry. Every entry must be a valid
// env-var name and every owner reference a .go file, so a typo cannot
// silently widen or narrow the gate.
func readSecretEnvContract(t *testing.T) []secretEnvEntry {
	t.Helper()

	data, err := os.ReadFile(secretEnvContractFile)
	if err != nil {
		t.Fatalf("reading %s: %v", secretEnvContractFile, err)
	}
	var entries []secretEnvEntry
	for i, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		for _, marker := range []string{"#", "//"} {
			if idx := strings.Index(line, marker); idx >= 0 {
				line = strings.TrimSpace(line[:idx])
			}
		}
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		name := fields[0]
		if !secretEnvNameRE.MatchString(name) {
			t.Fatalf("%s:%d: registry entry %q is not an env-var name", secretEnvContractFile, i+1, name)
		}
		entry := secretEnvEntry{name: name}
		for _, ref := range fields[1:] {
			file, decl, ok := strings.Cut(ref, ":")
			if !ok || !strings.HasSuffix(file, ".go") || decl == "" {
				t.Fatalf("%s:%d: owner reference %q must be <file.go>:<ConstName>", secretEnvContractFile, i+1, ref)
			}
			entry.owners = append(entry.owners, secretEnvOwner{file: filepath.ToSlash(file), name: decl})
		}
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		t.Fatalf("%s contains no entries", secretEnvContractFile)
	}
	return entries
}

// secretEnvOwnerValue resolves the string value a leaf declaration holds, by
// parsing the owning file. It fails when the declaration does not exist or
// is not a string literal: an owner must be the leaf that spells the name,
// never an alias of another package's declaration (pkg/hub's copies alias
// the spoke leaf by design — list the spoke side, not the hub side).
func secretEnvOwnerValue(t *testing.T, owner secretEnvOwner) (string, error) {
	t.Helper()

	path := filepath.Join(secretEnvRoot, filepath.FromSlash(owner.file))
	src, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("owner file: %w", err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", owner.file, err)
	}
	var value string
	found := false
	notLiteral := false
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if name.Name != owner.name || i >= len(spec.Values) {
				continue
			}
			found = true
			lit, isLit := spec.Values[i].(*ast.BasicLit)
			if !isLit || lit.Kind != token.STRING {
				notLiteral = true
				return true
			}
			unquoted, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			value = unquoted
		}
		return true
	})
	if !found {
		return "", fmt.Errorf("%s declares no constant named %s — if it moved or was renamed, move the registry line with it", owner.file, owner.name)
	}
	if notLiteral || value == "" {
		return "", fmt.Errorf("%s:%s is not declared as a string literal — an owner must be the leaf that spells the name, never an alias of another package's declaration", owner.file, owner.name)
	}
	return value, nil
}

// secretEnvQuotedInRootModule reports whether the quoted literal
// "NAME" appears in any non-test Go file of the root module (everything
// under src/ except the nested crux module, which is the other side of this
// contract, not an owner of it). This is the liveness check for registry
// entries that have no owning declaration.
func secretEnvQuotedInRootModule(t *testing.T, name string) bool {
	t.Helper()

	quoted := strconv.Quote(name)
	cruxRoot := filepath.Join(secretEnvRoot, "crux")
	found := false
	err := filepath.WalkDir(secretEnvRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == cruxRoot {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), quoted) {
			rel, relErr := filepath.Rel(secretEnvRoot, path)
			if relErr != nil {
				rel = path
			}
			t.Logf("%s still appears in %s", quoted, filepath.ToSlash(rel))
			found = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", secretEnvRoot, err)
	}
	return found
}

// TestSecretEnvContractRegistry is the root-side half of the gate: every
// registry entry's leaf owners exist and hold the registered name, and an
// ownerless entry is still live in the root module.
func TestSecretEnvContractRegistry(t *testing.T) {
	for _, entry := range readSecretEnvContract(t) {
		t.Run(entry.name, func(t *testing.T) {
			for _, owner := range entry.owners {
				value, err := secretEnvOwnerValue(t, owner)
				if err != nil {
					t.Fatalf("%s: %v", entry.name, err)
				}
				if value != entry.name {
					t.Errorf("%s is declared as %q in %s — either the declaration or the registry line is stale; update both sides of the contract (the crux strip list follows the registry) in the same PR",
						owner.name, value, owner.file)
				}
			}
			if len(entry.owners) == 0 && !secretEnvQuotedInRootModule(t, entry.name) {
				t.Errorf("%s has no owning declaration and no longer appears as a quoted literal in the root module — retire the registry line, or point it at the declaration that replaced it", entry.name)
			}
		})
	}
}
