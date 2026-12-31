package testutil

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The wire-mirror parity gate (hivecommons/hive#28740).
//
// The wire-contract ratchet pins string literals. A third contract shape is
// whole struct sets hand-mirrored across packages — the hub and spoke
// heartbeat types, the dashboard's REST rows and the TUI client's copies —
// kept in sync only by prose comments. json.Unmarshal drops unknown fields
// and zeroes missing ones, so drift is silent (the hub echo once reset every
// spoke's project.ai_author because the mirrored HeartbeatProjectConfig
// lacked AIAuthor).
//
// This gate walks an explicit registry of mirror pairs, parses both struct
// declarations from source (so unexported types and import cycles are no
// obstacle) and asserts the json field-name sets are equal in both
// directions. Deliberate one-sided fields live in
// wire_mirror_parity_allowlist.txt, which only tightens: stale entries fail.
//
// The registry covers three families beyond the heartbeat and dashboard-row
// pairs: the contribute-registration request (hivectl encodes it, the hub
// decodes it), the relay-status.json decoders (RelayStatus is the declared
// schema owner; the lenient projection and image-update snapshots are
// deliberate subsets, held by the baseline), and the crux/api sidecar
// mirrors whose originals carry json tags. crux/api mirrors whose originals
// have no json tags (in-memory types, wire shape only on the api side) stay
// in crux/api/mirror_parity_test.go, which checks Go field-name parity.

const wireMirrorAllowlistFile = "wire_mirror_parity_allowlist.txt"

type wireMirrorSide struct {
	file string // relative to the src module root
	typ  string
}

type wireMirrorPair struct {
	name        string
	left, right wireMirrorSide
}

var wireMirrorPairs = []wireMirrorPair{
	{"heartbeat-payload",
		wireMirrorSide{"pkg/hub/heartbeat.go", "HeartbeatPayload"},
		wireMirrorSide{"pkg/hub/spoke/heartbeat.go", "HeartbeatPayload"}},
	{"heartbeat-project-config",
		wireMirrorSide{"pkg/hub/heartbeat.go", "HeartbeatProjectConfig"},
		wireMirrorSide{"pkg/hub/spoke/heartbeat.go", "HeartbeatProjectConfig"}},
	{"heartbeat-response",
		wireMirrorSide{"pkg/hub/heartbeat.go", "HeartbeatResponse"},
		wireMirrorSide{"pkg/hub/spoke/heartbeat.go", "HeartbeatResponse"}},
	{"heartbeat-protocol-offer",
		wireMirrorSide{"pkg/hub/heartbeat_protocol.go", "HeartbeatProtocol"},
		wireMirrorSide{"pkg/hub/spoke/heartbeat.go", "HeartbeatProtocol"}},
	{"heartbeat-protocol-ack",
		wireMirrorSide{"pkg/hub/heartbeat_protocol.go", "HeartbeatProtocolAck"},
		wireMirrorSide{"pkg/hub/spoke/heartbeat.go", "HeartbeatProtocolAck"}},
	{"tui-agent",
		wireMirrorSide{"pkg/tui/client/agents.go", "Agent"},
		wireMirrorSide{"pkg/dashboard/api_agents.go", "agentListEntry"}},
	{"tui-approval-row",
		wireMirrorSide{"pkg/tui/client/approvals.go", "ApprovalRow"},
		wireMirrorSide{"pkg/dashboard/api_approvals.go", "ApprovalRow"}},
	{"contribute-registration",
		wireMirrorSide{"pkg/hivectl/contribute.go", "registrationRequest"},
		wireMirrorSide{"pkg/dashboard/api_contribute.go", "contributeRegisterRequest"}},
	// relay-status.json decoders: RelayStatus (relay_status.go) is the
	// declared schema owner. The v1 projection snapshot and the image-update
	// watcher snapshot are deliberate subsets; the baseline holds their
	// one-sided fields so a new field on any side must be mirrored or
	// consciously allowlisted.
	{"relay-status-snapshot",
		wireMirrorSide{"pkg/hivectl/relay_status.go", "RelayStatus"},
		wireMirrorSide{"pkg/hivectl/relay_lifecycle.go", "relayStatusSnapshot"}},
	{"relay-image-update-snapshot",
		wireMirrorSide{"pkg/hivectl/relay_status.go", "RelayStatus"},
		wireMirrorSide{"pkg/hivectl/relay_image_update.go", "relayImageUpdateSnapshot"}},
	// crux/api sidecar mirrors whose originals carry json tags. The
	// tag-less originals (PauseCausation, ResumeHandle,
	// StartFailureSnapshot, PauseTransition) are gated by Go field-name
	// parity in crux/api/mirror_parity_test.go instead. Both sides of
	// these pairs live in the in-tree src/crux module; TestWireMirrorParity
	// skips them on the v7 line, where that module is retired.
	{"crux-kick-dispatch",
		wireMirrorSide{"crux/kick.go", "KickDispatch"},
		wireMirrorSide{"crux/api/runtime.go", "KickDispatch"}},
	{"crux-kick-log-info",
		wireMirrorSide{"crux/kick.go", "KickLogInfo"},
		wireMirrorSide{"crux/api/runtime.go", "KickLogInfo"}},
	{"crux-restart-event",
		wireMirrorSide{"crux/process_types.go", "RestartEvent"},
		wireMirrorSide{"crux/api/runtime.go", "RestartEvent"}},
	{"crux-kick-record",
		wireMirrorSide{"crux/process_types.go", "KickRecord"},
		wireMirrorSide{"crux/api/runtime.go", "KickRecord"}},
	{"crux-condition",
		wireMirrorSide{"crux/watchdog_conditions.go", "Condition"},
		wireMirrorSide{"crux/api/runtime.go", "Condition"}},
	{"crux-kick-outcome",
		wireMirrorSide{"crux/kick.go", "KickOutcome"},
		wireMirrorSide{"crux/api/runtime.go", "KickOutcome"}},
	// terminal-assertion-claims: pkg/terminalassert owns the terminal grant's
	// wire shape. Its claims were extracted from the SSO handoff claims and
	// keep the same v/u/r/h/iat/exp core, so the two shapes must not drift
	// apart field-by-field; the SSO-only GitHub-link fields are held by the
	// baseline (#29168).
	{"terminal-assertion-claims",
		wireMirrorSide{"pkg/terminalassert/terminal_assertion.go", "claims"},
		wireMirrorSide{"pkg/hub/spoke/sso.go", "ssoClaims"}},
}

// wireMirrorJSONFields returns the set of json field names encoding/json
// would use for the top-level fields of the named struct in src.
func wireMirrorJSONFields(filename, src, typ string) (map[string]bool, error) {
	f, err := parser.ParseFile(token.NewFileSet(), filename, src, 0)
	if err != nil {
		return nil, err
	}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts := spec.(*ast.TypeSpec)
			if ts.Name.Name != typ {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return nil, fmt.Errorf("%s: %s is not a struct", filename, typ)
			}
			out := map[string]bool{}
			for _, field := range st.Fields.List {
				tag := ""
				if field.Tag != nil {
					raw, _ := strconv.Unquote(field.Tag.Value)
					tag = reflect.StructTag(raw).Get("json")
				}
				name, _, _ := strings.Cut(tag, ",")
				if name == "-" {
					continue
				}
				if len(field.Names) == 0 { // embedded: not mirrored by name
					if name != "" {
						out[name] = true
					}
					continue
				}
				for _, n := range field.Names {
					if !n.IsExported() {
						continue
					}
					if name != "" {
						out[name] = true
					} else {
						out[n.Name] = true
					}
				}
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("%s: struct %s not found", filename, typ)
}

// wireMirrorDiff returns the sorted "<pair> left-only|right-only <field>"
// entries for one pair.
func wireMirrorDiff(name string, left, right map[string]bool) []string {
	var out []string
	for k := range left {
		if !right[k] {
			out = append(out, name+" left-only "+k)
		}
	}
	for k := range right {
		if !left[k] {
			out = append(out, name+" right-only "+k)
		}
	}
	sort.Strings(out)
	return out
}

func readWireMirrorAllowlist(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	out := map[string]bool{}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(strings.Fields(line)) != 3 {
			t.Fatalf("%s:%d: entry %q must be '<pair> <left-only|right-only> <json-name>'", path, i+1, line)
		}
		line = strings.Join(strings.Fields(line), " ")
		if out[line] {
			t.Fatalf("%s:%d: duplicate entry %q", path, i+1, line)
		}
		out[line] = true
	}
	return out
}

// checkWireMirror compares diffs against the allowlist, returning violations
// (unlisted drift) and stale (listed but no longer drifting).
func checkWireMirror(diffs []string, allow map[string]bool) (violations, stale []string) {
	seen := map[string]bool{}
	for _, d := range diffs {
		seen[d] = true
		if !allow[d] {
			violations = append(violations, d)
		}
	}
	for e := range allow {
		if !seen[e] {
			stale = append(stale, e)
		}
	}
	sort.Strings(violations)
	sort.Strings(stale)
	return violations, stale
}

// wireMirrorInCrux reports whether a mirror side is declared inside the
// in-tree Crux module (any path under src/crux).
func wireMirrorInCrux(s wireMirrorSide) bool {
	return s.file == "crux" || strings.HasPrefix(s.file, "crux/")
}

func TestWireMirrorParity(t *testing.T) {
	allow := readWireMirrorAllowlist(t, wireMirrorAllowlistFile)
	// The crux/* sides in the registry name the in-tree Crux module,
	// src/crux, which the v7 line retires in favour of the external
	// module github.com/hivecommons/crux (#22792). Without it those pairs
	// have no file to read on that line; their parity is enforced here on
	// the v6 line and by the published module's own crux/api tests, so
	// skip them and their allowlist entries instead of failing on the
	// missing files. TestWireContractRatchet carries the same tolerance
	// for the external-module line.
	cruxDir := filepath.Join(wireContractRoot, "crux")
	_, statErr := os.Stat(cruxDir)
	skipCrux := os.IsNotExist(statErr)
	if !skipCrux && statErr != nil {
		t.Fatalf("stat %s: %v", cruxDir, statErr)
	}
	skipped := map[string]bool{}
	var diffs []string
	for _, p := range wireMirrorPairs {
		if skipCrux && (wireMirrorInCrux(p.left) || wireMirrorInCrux(p.right)) {
			skipped[p.name] = true
			continue
		}
		sides := [2]map[string]bool{}
		for i, s := range []wireMirrorSide{p.left, p.right} {
			path := filepath.Join(wireContractRoot, filepath.FromSlash(s.file))
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%s: read %s: %v", p.name, path, err)
			}
			fields, err := wireMirrorJSONFields(path, string(src), s.typ)
			if err != nil {
				t.Fatalf("%s: %v", p.name, err)
			}
			sides[i] = fields
		}
		diffs = append(diffs, wireMirrorDiff(p.name, sides[0], sides[1])...)
	}
	if skipCrux {
		t.Logf("no src/crux on this line; skipped %d crux-side pair(s) judged only on the v6 line", len(skipped))
		// Allowlist entries are "<pair> <left-only|right-only> <json-name>"
		// (readWireMirrorAllowlist pins the shape), so the pair is the
		// first field. Entries for skipped pairs are data for the v6 line
		// and must not read as stale here.
		for e := range allow {
			if pair := strings.Fields(e)[0]; skipped[pair] {
				delete(allow, e)
			}
		}
	}
	violations, stale := checkWireMirror(diffs, allow)
	if len(violations) > 0 {
		t.Errorf("hand-mirrored wire structs drifted (add the field to the other side, or justify it in internal/testutil/%s):\n  %s",
			wireMirrorAllowlistFile, strings.Join(violations, "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("internal/testutil/%s has stale entries; delete them:\n  %s",
			wireMirrorAllowlistFile, strings.Join(stale, "\n  "))
	}
}

const wireMirrorFixture = `package x
type A struct {
	One   int    ` + "`json:\"one\"`" + `
	Two   string ` + "`json:\"two,omitempty\"`" + `
	Skip  string ` + "`json:\"-\"`" + `
	Plain bool
	priv  bool
}
`

func TestWireMirrorJSONFields(t *testing.T) {
	got, err := wireMirrorJSONFields("x.go", wireMirrorFixture, "A")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"one": true, "two": true, "Plain": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fields = %v, want %v", got, want)
	}
	if _, err := wireMirrorJSONFields("x.go", wireMirrorFixture, "Missing"); err == nil {
		t.Fatal("missing type: want error")
	}
}

func TestWireMirrorDiffAndAllowlist(t *testing.T) {
	l := map[string]bool{"a": true, "b": true}
	r := map[string]bool{"b": true, "c": true}
	diffs := wireMirrorDiff("p", l, r)
	want := []string{"p left-only a", "p right-only c"}
	if !reflect.DeepEqual(diffs, want) {
		t.Fatalf("diffs = %v, want %v", diffs, want)
	}
	v, s := checkWireMirror(diffs, map[string]bool{"p left-only a": true, "p left-only gone": true})
	if !reflect.DeepEqual(v, []string{"p right-only c"}) {
		t.Fatalf("violations = %v", v)
	}
	if !reflect.DeepEqual(s, []string{"p left-only gone"}) {
		t.Fatalf("stale = %v", s)
	}
}
