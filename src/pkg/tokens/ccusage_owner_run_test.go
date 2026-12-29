package tokens

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// ownerRunCall is one process the parallel run started.
type ownerRunCall struct {
	path string
	args []string
	env  []string
}

// ownerRunHarness is a collector with one shared and several per-agent claude
// trees, a stand-in for the owner lookup, and a recorder for every process.
type ownerRunHarness struct {
	c      *Collector
	shared string
	calls  []ownerRunCall
	// owners maps a tree to the su-exec user its owner check returns; a tree
	// without one is readable by the hive server.
	owners map[string]string
	// answer replaces the report for the tree named by CLAUDE_CONFIG_DIR.
	answer func(ctx context.Context, tree string) ([]byte, error)
	// noNetNS makes the network namespace probe fail.
	noNetNS bool
}

const emptyCCUsageReport = `{"sessions":[]}`

func oneSessionReport(id string) []byte {
	return []byte(fmt.Sprintf(`{"sessions":[{"sessionId":%q,"projectPath":"-data-agents-scanner","modelsUsed":["m"],"inputTokens":10,"outputTokens":5,"cacheReadTokens":0,"cacheCreationTokens":0,"totalTokens":15,"totalCost":0}]}`, id))
}

func newOwnerRunHarness(t *testing.T, agents ...string) *ownerRunHarness {
	t.Helper()
	h := &ownerRunHarness{owners: map[string]string{}}
	h.c = hotSwitchCollector(t)
	h.shared = h.c.claudeSessionsDir
	for i, agent := range agents {
		dir := h.tree(agent)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		h.owners[dir] = fmt.Sprintf("%d:1000", 2001+i)
	}
	previous := claudeTreeOwnerSpec
	t.Cleanup(func() { claudeTreeOwnerSpec = previous })
	claudeTreeOwnerSpec = func(dir string) (string, bool, error) {
		spec, ok := h.owners[dir]
		return spec, ok, nil
	}
	h.answer = func(_ context.Context, tree string) ([]byte, error) { return oneSessionReport(tree), nil }
	if err := h.c.SetSourceDiff(hotSwitchOn); err != nil {
		t.Fatal(err)
	}
	h.c.diff.sources[sourceClaude].(*ccusageSource).run = h.run
	return h
}

func (h *ownerRunHarness) tree(agent string) string {
	return filepath.Join(h.c.sourceDiffHome(), "agents", agent, ".claude", "projects")
}

func (h *ownerRunHarness) run(ctx context.Context, path string, args, env []string, _ int) ([]byte, error) {
	h.calls = append(h.calls, ownerRunCall{path: path, args: args, env: env})
	switch args[len(args)-1] {
	case "--version":
		return []byte(hotSwitchOn.Version), nil
	case "true":
		if h.noNetNS {
			return nil, errors.New("unshare failed: Operation not permitted")
		}
		return nil, nil
	}
	for _, kv := range env {
		if tree, ok := strings.CutPrefix(kv, "CLAUDE_CONFIG_DIR="); ok {
			return h.answer(ctx, tree)
		}
	}
	return nil, errors.New("no CLAUDE_CONFIG_DIR")
}

// diff runs one pass and returns the claude row and its tree run.
func (h *ownerRunHarness) diff(t *testing.T) (BackendSourceDiff, SourceDiffTreeRun) {
	t.Helper()
	h.c.runSourceDiff(map[string]*AggregateSummary{})
	rep := h.c.SourceDiff()
	if rep == nil || len(rep.Backends) != 1 || len(rep.TreeRuns) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	return rep.Backends[0], rep.TreeRuns[0]
}

// Every tree is read once, by its own owner, pointed at that tree alone. The
// tree the hive server can read is read by the hive server.
func TestOwnerRunUsesEachTreesOwner(t *testing.T) {
	h := newOwnerRunHarness(t, "guide", "scanner")
	row, run := h.diff(t)
	if row.Error != "" || row.CCUsage.Sessions != 3 || row.CCUsage.Total != 45 {
		t.Fatalf("row = %+v", row)
	}
	want := SourceDiffTreeRun{Backend: sourceClaude, Trees: 3, TreesScanned: 3, RunsAsOwner: 2, RunsNetworkIsolated: 2, Complete: true}
	if !reflect.DeepEqual(run, want) {
		t.Fatalf("tree run = %+v, want %+v", run, want)
	}
	got := map[string]string{}
	for _, call := range h.calls {
		last := call.args[len(call.args)-1]
		if last == "--version" || last == "true" {
			continue
		}
		user := ""
		if call.path == suExecBinary {
			user = call.args[0]
		} else if call.path != hotSwitchOn.Path {
			t.Fatalf("unexpected program %q", call.path)
		}
		for _, kv := range call.env {
			if tree, ok := strings.CutPrefix(kv, "CLAUDE_CONFIG_DIR="); ok {
				got[tree] = user
			}
		}
	}
	wantUsers := map[string]string{h.shared: "", h.tree("guide"): "2001:1000", h.tree("scanner"): "2002:1000"}
	if !reflect.DeepEqual(got, wantUsers) {
		t.Fatalf("users per tree = %v, want %v", got, wantUsers)
	}
}

// The child gets exactly the listed variables, both on the su-exec process
// and in the arguments env applies after su-exec resets HOME.
func TestOwnerRunEnvironmentIsExplicit(t *testing.T) {
	const fakeSecret = "not-a-real-value"
	for _, name := range []string{"HIVE_FAKE_GITHUB_TOKEN", "HIVE_FAKE_API_KEY", "HIVE_FAKE_PROXY"} {
		t.Setenv(name, fakeSecret)
	}
	h := newOwnerRunHarness(t, "scanner")
	h.owners[h.shared] = "2009:1000"
	h.diff(t)
	home := h.c.sourceDiffHome()
	for _, call := range h.calls {
		for _, s := range append(append([]string{}, call.args...), call.env...) {
			if strings.Contains(s, fakeSecret) || strings.Contains(s, "HIVE_FAKE") {
				t.Fatalf("server environment reached %s %v", call.path, call.args)
			}
		}
	}
	last := h.calls[len(h.calls)-1]
	wantEnv := []string{"HOME=" + home, "NO_COLOR=1", "CLAUDE_CONFIG_DIR=" + h.tree("scanner"), "PATH=/usr/local/bin:" + ccusageSystemPath}
	if !reflect.DeepEqual(last.env, wantEnv) {
		t.Fatalf("env = %v, want %v", last.env, wantEnv)
	}
	wantArgs := append([]string{"2001:1000", "env", "-i"}, wantEnv...)
	wantArgs = append(wantArgs, "unshare", "--user", "--map-current-user", "--net", "--",
		hotSwitchOn.Path, "claude", "session", "--json", "--offline", "--since")
	if got := last.args[:len(last.args)-1]; last.path != suExecBinary || !reflect.DeepEqual(got, wantArgs) {
		t.Fatalf("command = %s %v, want %v", last.path, got, wantArgs)
	}
}

func TestOwnerRunWithoutNetworkNamespaces(t *testing.T) {
	h := newOwnerRunHarness(t, "guide", "scanner")
	h.noNetNS = true
	row, run := h.diff(t)
	if row.Error != "" || run.RunsAsOwner != 2 || run.RunsNetworkIsolated != 0 {
		t.Fatalf("row = %+v, run = %+v", row, run)
	}
	probes := 0
	for _, call := range h.calls {
		if call.args[len(call.args)-1] == "true" {
			probes++
		} else if strings.Contains(strings.Join(call.args, " "), "unshare") {
			t.Fatalf("isolation used after a failed probe: %v", call.args)
		}
	}
	if probes != 1 {
		t.Fatalf("probed %d times, want once per pass", probes)
	}
}

// Every way a tree can go unread is a named failure, makes the comparison
// incomplete, and leaves the other trees read.
func TestOwnerRunTreeFailures(t *testing.T) {
	exitErr := exec.Command("/bin/sh", "-c", "exit 3").Run()
	for reason, answer := range map[string]func(ctx context.Context) ([]byte, error){
		treeFailExit: func(context.Context) ([]byte, error) { return nil, exitErr },
		treeFailTimeout: func(context.Context) ([]byte, error) {
			return nil, fmt.Errorf("timed out: %w", context.DeadlineExceeded)
		},
		treeFailOutputLimit: func(context.Context) ([]byte, error) { return nil, fmt.Errorf("%w 5 bytes", errCCUsageOutputLimit) },
		treeFailUnparseable: func(context.Context) ([]byte, error) { return []byte("not json"), nil },
		treeFailStart:       func(context.Context) ([]byte, error) { return nil, exec.ErrNotFound },
		treeFailMismatch:    func(context.Context) ([]byte, error) { return []byte(emptyCCUsageReport), nil },
	} {
		t.Run(reason, func(t *testing.T) {
			h := newOwnerRunHarness(t, "guide", "scanner")
			h.c.diff.treeSessions = map[string]int{h.tree("guide"): 7}
			h.answer = func(ctx context.Context, tree string) ([]byte, error) {
				if tree == h.tree("guide") {
					return answer(ctx)
				}
				return oneSessionReport(tree), nil
			}
			row, run := h.diff(t)
			assertOneTreeFailed(t, row, run, reason)
			if reason == treeFailMismatch && !strings.Contains(row.Error, "ccusage saw nothing the hive saw") {
				t.Fatalf("error = %q", row.Error)
			}
		})
	}
}

func assertOneTreeFailed(t *testing.T, row BackendSourceDiff, run SourceDiffTreeRun, reason string) {
	t.Helper()
	if row.Error == "" || row.CCUsage.Total != 0 || row.DeltaTotal != 0 {
		t.Fatalf("a failed tree was compared: %+v", row)
	}
	if run.Complete || run.IncompleteReason != incompleteTrees || run.Trees != 3 || run.TreesScanned != 2 || run.TreesFailed != 1 || run.TreesNotFinished != 0 {
		t.Fatalf("tree run = %+v", run)
	}
	if len(run.Failures) != 1 || run.Failures[0].Tree != "guide" || run.Failures[0].Reason != reason || run.Failures[0].Detail == "" {
		t.Fatalf("failures = %+v, want guide: %s", run.Failures, reason)
	}
}

// A tree whose owner cannot be used is an error and starts no process for it.
func TestOwnerRunUnreadableTreeIsAnError(t *testing.T) {
	h := newOwnerRunHarness(t, "guide", "scanner")
	lookup := claudeTreeOwnerSpec
	claudeTreeOwnerSpec = func(dir string) (string, bool, error) {
		if dir == h.tree("guide") {
			return "", false, fs.ErrPermission
		}
		return lookup(dir)
	}
	row, run := h.diff(t)
	assertOneTreeFailed(t, row, run, treeFailUnreadable)
	for _, call := range h.calls {
		if strings.Contains(strings.Join(call.env, " "), h.tree("guide")) {
			t.Fatalf("a process was started for the unreadable tree: %v", call.args)
		}
	}
}

// An idle tree (nothing found by either side) is read, not failed.
func TestOwnerRunIdleTreeIsComplete(t *testing.T) {
	h := newOwnerRunHarness(t, "guide")
	h.answer = func(context.Context, string) ([]byte, error) { return []byte(emptyCCUsageReport), nil }
	if row, run := h.diff(t); row.Error != "" || !run.Complete {
		t.Fatalf("row = %+v, run = %+v", row, run)
	}
}

// The pass ends at its budget however many trees are left, and says so.
func TestOwnerRunStopsWithinBudget(t *testing.T) {
	const budget = 100 * time.Millisecond
	h := newOwnerRunHarness(t, "a", "b", "c", "d")
	h.c.diff.passBudget = budget
	h.answer = func(ctx context.Context, tree string) ([]byte, error) {
		if tree == h.shared {
			return oneSessionReport(tree), nil
		}
		<-ctx.Done()
		return nil, fmt.Errorf("timed out: %w", ctx.Err())
	}
	start := time.Now()
	row, run := h.diff(t)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("pass took %s", elapsed)
	}
	if row.Error == "" || run.Complete || run.IncompleteReason != incompleteBudget || run.TreesScanned != 1 || run.TreesFailed != 0 || run.TreesNotFinished != 4 {
		t.Fatalf("row = %+v, run = %+v", row, run)
	}
	if h.c.diff.running {
		t.Fatal("the pass did not finish")
	}
	if got := sourceDiffPassBudget(time.Second); got != sourceDiffInterval {
		t.Fatalf("budget = %s", got)
	}
	if got := sourceDiffPassBudget(time.Hour); got != time.Hour {
		t.Fatalf("budget = %s", got)
	}
}

// A settings change stops the pass before the next tree.
func TestOwnerRunStopsWhenSwitchedOff(t *testing.T) {
	h := newOwnerRunHarness(t, "a", "b")
	reports := 0
	h.answer = func(_ context.Context, tree string) ([]byte, error) {
		reports++
		if err := h.c.SetSourceDiff(SourceDiffSettings{Mode: "current"}); err != nil {
			t.Error(err)
		}
		return oneSessionReport(tree), nil
	}
	h.c.runSourceDiff(nil)
	if reports != 1 || h.c.SourceDiff() != nil {
		t.Fatalf("reports = %d, stored = %+v", reports, h.c.SourceDiff())
	}
}

// The scan records what Hive's own scanners found under the same keys the
// per-tree runs look up, for each backend with per-agent trees.
func TestScanRecordsTreeSessions(t *testing.T) {
	c := hotSwitchCollector(t)
	home := c.sourceDiffHome()
	claude := filepath.Join(home, "agents", "scanner", ".claude", "projects")
	writeClaudeTranscript(t, filepath.Join(claude, "-data-agents-scanner", "s1.jsonl"), "m", 10, 5)
	codexHome := filepath.Join(home, ".codex-guide")
	if err := os.MkdirAll(filepath.Join(codexHome, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.SetCodexHomesRoot(home)
	c.scan()
	if got := c.diff.treeSessions[claude]; got != 1 {
		t.Fatalf("claude tree sessions = %d in %v", got, c.diff.treeSessions)
	}
	found := map[string]int{}
	c.recordTreeSessions(found, diffTestAgg(SessionSummary{SessionID: "codex-guide-rollout-1", Agent: "guide", Backend: BackendCodex, TotalTokens: 1}))
	trees, err := c.ccusageTrees(sourceCodex)
	if err != nil || len(trees) != 1 || found[trees[0].dir] != 1 {
		t.Fatalf("codex trees = %+v, found = %v, err = %v", trees, found, err)
	}
}

func TestTreeRunJSON(t *testing.T) {
	h := newOwnerRunHarness(t, "guide")
	h.diff(t)
	data, err := json.Marshal(h.c.SourceDiff())
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"tree_runs":[{"backend":"claude","trees":2,"trees_scanned":2,"trees_failed":0,"trees_not_finished":0`, `"complete":true`} {
		if !bytes.Contains(data, []byte(field)) {
			t.Fatalf("%s lacks %s", data, field)
		}
	}
}

// groupKillLimit is well under the WaitDelay a run needs when a child it
// started survives and keeps the output pipe open.
const groupKillLimit = 4 * time.Second

// sleepingChild is a launcher that waits for a child holding its stdout.
const sleepingChild = "sleep 30 & wait"

// The real exec path: stopping a run ends the whole group, so the parser the
// launcher started does not outlive it.
func TestRunCCUsageKillsTheGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := runCCUsage(ctx, "/bin/sh", []string{"-c", sleepingChild}, []string{"PATH=/usr/bin:/bin"}, 64)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > groupKillLimit {
		t.Fatalf("err = %v after %s: a child of the stopped run kept going", err, time.Since(start))
	}
}

// The su-exec command line as a real process, with a stand-in su-exec that
// records the user and replaces HOME the way su-exec does: the program still
// gets exactly env, and stopping the run is delegated to the same user.
func TestOwnerRunCommandLine(t *testing.T) {
	bin := t.TempDir()
	users := filepath.Join(bin, "users")
	script := "#!/bin/sh\necho \"$1 $2\" >> '" + users + "'\nshift\nHOME=/replaced exec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, suExecBinary), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HIVE_FAKE_GITHUB_TOKEN", "not-a-real-value")
	const spec = "2001:1000"
	env := []string{"HOME=/shared", "PATH=/usr/bin:/bin"}
	run := func(ctx context.Context, script string) ([]byte, error) {
		return runCCUsage(ctx, suExecBinary, ownerArgs(spec, env, []string{"/bin/sh", "-c", script}), env, 256)
	}
	out, err := run(context.Background(), `printf '%s %s' "$HOME" "${HIVE_FAKE_GITHUB_TOKEN-unset}"`)
	if err != nil || string(out) != "/shared unset" {
		t.Fatalf("child saw %q, %v", out, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := run(ctx, sleepingChild); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > groupKillLimit {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
	got, err := os.ReadFile(users)
	if want := spec + " env\n" + spec + " env\n" + spec + " sh\n"; err != nil || string(got) != want {
		t.Fatalf("su-exec calls = %q, want %q (%v)", got, want, err)
	}
}
