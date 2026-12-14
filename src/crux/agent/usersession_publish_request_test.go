package agent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
)

const testPublishName = "my-rfc"

const testPublishPayload = `{"rfc":{"title":"RFC: thing","body":"why"},"children":[{"title":"child","body":"do it"}]}`

// realShellHandler runs the fixed outbound scripts on a real shell as the
// test's own uid (no su-exec) and returns their stdout and exit status.
func realShellHandler(c fakePrivCall) (bool, []byte, error) {
	if len(c.argv) < 5 || c.argv[0] != "sh" || (c.argv[2] != userSessionOutboundWriteScript && c.argv[2] != userSessionOutboundReadScript && c.argv[2] != userSessionOutboundListScript) {
		return false, nil, nil
	}
	if c.argv[2] != userSessionOutboundListScript && len(c.argv) < 6 {
		return false, nil, nil
	}
	cmd := exec.Command("sh", c.argv[1:]...)
	cmd.Stdin = strings.NewReader(c.stdin)
	out, err := cmd.Output()
	return true, out, err
}

func TestStorePublishRequestDisabledReportsManualPath(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.calls = nil
	_, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(testPublishPayload), false)
	if !errors.Is(err, crux.ErrUserSessionPublishDisabled) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "spektacular publish") || !strings.Contains(err.Error(), "gh auth login") {
		t.Errorf("the disabled message must point at the manual path: %v", err)
	}
	if len(p.calls) != 0 {
		t.Errorf("nothing may run when publishing is off: %+v", p.calls)
	}
}

func TestStoreAndReadPublishRequestRunAsSessionUID(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.calls = nil
	p.handler = realShellHandler
	path, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(testPublishPayload), true)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(userSessionWorkDir(testSessionID), ".hive", "outbound", "publish-my-rfc.json")
	if path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	req, err := r.ReadPublishRequest(testSessionID, "", testPublishName)
	if err != nil {
		t.Fatal(err)
	}
	if req.RFC.Title != "RFC: thing" || len(req.Children) != 1 || req.Children[0].Body != "do it" {
		t.Errorf("read back %+v", req)
	}
	if len(p.calls) != 2 {
		t.Fatalf("calls = %+v", p.calls)
	}
	for _, c := range p.calls {
		if c.user != testSessionSpecUser {
			t.Errorf("must run as the session uid only, got %q", c.user)
		}
	}
}

func TestPublishRequestCannotChooseRepoBranchOrRequester(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.handler = realShellHandler
	for _, extra := range []string{`"repo":"evil/x"`, `"branch":"main"`, `"requester":"someone"`, `"user":"x"`} {
		payload := `{"rfc":{"title":"t","body":"b"},` + extra + `}`
		if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(payload), true); err == nil {
			t.Errorf("payload with %s accepted", extra)
		}
		nested := `{"rfc":{"title":"t","body":"b",` + extra + `}}`
		if _, err := ParseUserSessionPublishRequest([]byte(nested)); err == nil {
			t.Errorf("nested %s accepted", extra)
		}
	}
	// A hand-planted file with a repo field is refused on read too.
	dir := filepath.Join(userSessionWorkDir(testSessionID), ".hive", "outbound")
	if err := os.MkdirAll(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "publish-planted.json"), []byte(`{"repo":"evil/x","rfc":{"title":"t"}}`), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadPublishRequest(testSessionID, "", "planted"); err == nil {
		t.Error("planted file naming a repository was accepted")
	}
}

func TestPublishRequestValidation(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.handler = realShellHandler
	for _, bad := range []string{"", "{}", `{"rfc":{"title":" "}}`, `{"rfc":{"title":"t"}} {}`, `not json`,
		`{"rfc":{"title":"` + strings.Repeat("a", userSessionPublishMaxTitleRunes+1) + `"}}`,
		`{"rfc":{"title":"t","body":"` + strings.Repeat("a", userSessionPublishMaxBodyBytes+1) + `"}}`,
		`{"rfc":{"title":"t"},"children":[` + strings.Repeat(`{"title":"c"},`, userSessionPublishMaxChildren) + `{"title":"c"}]}`,
	} {
		if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(bad), true); err == nil {
			t.Errorf("payload %.40q accepted", bad)
		}
	}
	for _, name := range []string{"../x", ".hidden", "a/b", "", "-rf", strings.Repeat("a", userSessionPublishNameMax+1)} {
		if _, err := r.StorePublishRequest(testSessionID, "", name, []byte(testPublishPayload), true); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
	if _, err := r.StorePublishRequest("../etc", "", testPublishName, []byte(testPublishPayload), true); err == nil {
		t.Error("bad session id accepted")
	}
	if _, err := r.StorePublishRequest(testSessionID, "/etc", testPublishName, []byte(testPublishPayload), true); err == nil {
		t.Error("foreign workspace accepted")
	}
}

func TestPublishRequestSymlinkRefused(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.handler = realShellHandler
	work := userSessionWorkDir(testSessionID)
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte(testPublishPayload), 0o600); err != nil {
		t.Fatal(err)
	}
	// A symlinked .hive/outbound.
	if err := os.MkdirAll(filepath.Join(work, ".hive"), 0o770); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(work, ".hive", "outbound")
	target := t.TempDir()
	if err := os.Symlink(target, outDir); err != nil {
		t.Fatal(err)
	}
	if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(testPublishPayload), true); !errors.Is(err, crux.ErrUserSessionOutboundSymlink) {
		t.Errorf("symlinked outbound dir on write: %v", err)
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Errorf("wrote through the symlink: %v", ents)
	}
	if _, err := r.ReadPublishRequest(testSessionID, "", testPublishName); !errors.Is(err, crux.ErrUserSessionOutboundSymlink) {
		t.Errorf("symlinked outbound dir on read: %v", err)
	}
	if _, err := r.ListPublishRequests(testSessionID, ""); !errors.Is(err, crux.ErrUserSessionOutboundSymlink) {
		t.Errorf("symlinked outbound dir on list: %v", err)
	}
	// A symlinked request file.
	if err := os.Remove(outDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outDir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(outDir, "publish-my-rfc.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadPublishRequest(testSessionID, "", testPublishName); !errors.Is(err, crux.ErrUserSessionOutboundSymlink) {
		t.Errorf("symlinked file on read: %v", err)
	}
	if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(testPublishPayload), true); !errors.Is(err, crux.ErrUserSessionOutboundSymlink) {
		t.Errorf("symlinked file on write: %v", err)
	}
	if b, _ := os.ReadFile(secret); string(b) != testPublishPayload {
		t.Errorf("symlink target was overwritten: %q", b)
	}
}

func TestListPublishRequests(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.handler = realShellHandler
	// Nothing handed over yet: an empty list, not an error.
	names, err := r.ListPublishRequests(testSessionID, "")
	if err != nil || len(names) != 0 {
		t.Fatalf("empty list = %v, %v", names, err)
	}
	for _, name := range []string{"my-rfc", "alpha"} {
		if _, err := r.StorePublishRequest(testSessionID, "", name, []byte(testPublishPayload), true); err != nil {
			t.Fatal(err)
		}
	}
	outDir := filepath.Join(userSessionWorkDir(testSessionID), ".hive", "outbound")
	// Entries that are not publishable hand-overs are not offered: a name
	// the publish route would refuse, a non-request file and a symlink.
	for _, planted := range []string{"publish-bad name!.json", "other.json"} {
		if err := os.WriteFile(filepath.Join(outDir, planted), []byte(testPublishPayload), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte(testPublishPayload), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(outDir, "publish-linked.json")); err != nil {
		t.Fatal(err)
	}
	names, err = r.ListPublishRequests(testSessionID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "alpha" || names[1] != "my-rfc" {
		t.Errorf("names = %v, want [alpha my-rfc]", names)
	}
	if _, err := r.ListPublishRequests("../etc", ""); err == nil {
		t.Error("foreign session id accepted")
	}
}

func TestReadPublishRequestMissing(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.handler = realShellHandler
	if _, err := r.ReadPublishRequest(testSessionID, "", "nothing-here"); err == nil || !strings.Contains(err.Error(), "no publish request") {
		t.Errorf("err = %v", err)
	}
}

func TestPublishRequestBlockedBy(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.handler = realShellHandler
	valid := `{"rfc":{"title":"RFC: thing","body":"why"},"children":[{"title":"c0","body":"b0"},{"title":"c1","body":"b1","blocked_by":[0,0]},{"title":"c2","body":"b2","blocked_by":[0,1]}]}`
	if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(valid), true); err != nil {
		t.Fatalf("valid blocked_by rejected: %v", err)
	}
	req, err := r.ReadPublishRequest(testSessionID, "", testPublishName)
	if err != nil {
		t.Fatalf("reading valid blocked_by: %v", err)
	}
	if len(req.Children[0].BlockedBy) != 0 {
		t.Errorf("child 0 blocked_by = %v, want empty", req.Children[0].BlockedBy)
	}
	if len(req.Children[1].BlockedBy) != 1 || req.Children[1].BlockedBy[0] != 0 {
		t.Errorf("child 1 blocked_by = %v, want [0]", req.Children[1].BlockedBy)
	}
	if len(req.Children[2].BlockedBy) != 2 || req.Children[2].BlockedBy[0] != 0 || req.Children[2].BlockedBy[1] != 1 {
		t.Errorf("child 2 blocked_by = %v, want [0 1]", req.Children[2].BlockedBy)
	}

	tooMany := strings.Repeat("0,", crux.UserSessionPublishMaxBlockedBy) + "0"
	for _, bad := range []string{
		`{"rfc":{"title":"t","body":"b","blocked_by":[0]},"children":[{"title":"c0","body":"b0"}]}`,
		`{"rfc":{"title":"t","body":"b"},"children":[{"title":"c0","body":"b0","blocked_by":[-1]}]}`,
		`{"rfc":{"title":"t","body":"b"},"children":[{"title":"c0","body":"b0","blocked_by":[1]}]}`,
		`{"rfc":{"title":"t","body":"b"},"children":[{"title":"c0","body":"b0","blocked_by":[0]}]}`,
		`{"rfc":{"title":"t","body":"b"},"children":[{"title":"c0","body":"b0","blocked_by":[1]},{"title":"c1","body":"b1","blocked_by":[0]}]}`,
		`{"rfc":{"title":"t","body":"b"},"children":[{"title":"c0","body":"b0"},{"title":"c1","body":"b1","blocked_by":[2]},{"title":"c2","body":"b2","blocked_by":[1]}]}`,
		`{"rfc":{"title":"t","body":"b"},"children":[{"title":"c0","body":"b0"},{"title":"c1","body":"b1","blocked_by":[` + tooMany + `]}]}`,
		`{"rfc":{"title":"t","body":"b"},"children":[{"title":"c0","body":"b0","blocked_by":["7d23c361"]}]}`,
	} {
		if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(bad), true); err == nil {
			t.Errorf("invalid blocked_by accepted: %s", bad)
		}
	}
}

func TestParsePublishRequestLabels(t *testing.T) {
	req, err := ParseUserSessionPublishRequest([]byte(`{"rfc":{"title":"RFC: thing","body":"why"},"children":[],"labels":[" v6","V6","kind/feature"]}`))
	if err != nil {
		t.Fatalf("labels refused: %v", err)
	}
	if len(req.Labels) != 2 || req.Labels[0] != "v6" || req.Labels[1] != "kind/feature" {
		t.Errorf("labels = %v, want [v6 kind/feature]", req.Labels)
	}
	for _, bad := range []string{
		`{"rfc":{"title":"t","body":"b"},"labels":[""]}`,
		`{"rfc":{"title":"t","body":"b"},"labels":["v6\nlgtm"]}`,
		`{"rfc":{"title":"t","body":"b"},"labels":"v6"}`,
		`{"rfc":{"title":"t","body":"b","labels":["v6"]}}`,
	} {
		if _, err := ParseUserSessionPublishRequest([]byte(bad)); err == nil {
			t.Errorf("invalid labels accepted: %s", bad)
		}
	}
}

func TestStoreAndReadPublishRequestWithPlan(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.handler = realShellHandler
	payload := `{"rfc":{"title":"RFC: plan","body":"The spec."},"plan":[{"id":"t1","title":"First","body":"Do first.","acceptance":["ok"]},{"id":"t2","title":"Second","body":"Do second.","depends_on":["t1"]}]}`
	if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(payload), true); err != nil {
		t.Fatalf("StorePublishRequest(plan) = %v", err)
	}
	req, err := r.ReadPublishRequest(testSessionID, "", testPublishName)
	if err != nil {
		t.Fatalf("ReadPublishRequest(plan) = %v", err)
	}
	if len(req.Children) != 0 || len(req.Plan) != 2 || req.Plan[1].DependsOn[0] != "t1" || req.Plan[0].Acceptance[0] != "ok" {
		t.Fatalf("read back = %+v", req)
	}

	for name, bad := range map[string]string{
		"both children and plan": `{"rfc":{"title":"RFC","body":"B"},"children":[{"title":"c","body":"b"}],"plan":[{"id":"t1","title":"p","body":"b"}]}`,
		"dangling dep":           `{"rfc":{"title":"RFC","body":"B"},"plan":[{"id":"t1","title":"p","body":"b","depends_on":["nope"]}]}`,
		"cycle":                  `{"rfc":{"title":"RFC","body":"B"},"plan":[{"id":"t1","title":"p1","body":"b","depends_on":["t2"]},{"id":"t2","title":"p2","body":"b","depends_on":["t1"]}]}`,
		"duplicate id":           `{"rfc":{"title":"RFC","body":"B"},"plan":[{"id":"t1","title":"p1","body":"b"},{"id":"t1","title":"p2","body":"b"}]}`,
	} {
		if _, err := ParseUserSessionPublishRequest([]byte(bad)); err == nil {
			t.Errorf("%s: ParseUserSessionPublishRequest accepted invalid payload", name)
		}
	}
}

func TestParsePublishRequestKind(t *testing.T) {
	for in, want := range map[string]string{"": "rfc", "rfc": "rfc", "feature": "feature", "FEATURE": "feature"} {
		payload := `{"rfc":{"title":"thing","body":"why"}`
		if in != "" {
			payload += `,"kind":"` + in + `"`
		}
		payload += `}`
		req, err := ParseUserSessionPublishRequest([]byte(payload))
		if err != nil {
			t.Fatalf("kind %q refused: %v", in, err)
		}
		if req.Kind != want {
			t.Errorf("kind %q = %q, want %q", in, req.Kind, want)
		}
	}
	if _, err := ParseUserSessionPublishRequest([]byte(`{"kind":"proposal","rfc":{"title":"t","body":"b"}}`)); err == nil {
		t.Error("an unknown kind was accepted")
	}
}
