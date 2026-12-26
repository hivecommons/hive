package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// errReadFailed stands in for a daemon that cannot run the read helper.
var errReadFailed = errors.New("read helper failed")

// stagedBudgetSeam answers the two helpers one refresh pass runs: `cat` hands
// back the staged activity rows (catErr instead when set, as a daemon that
// cannot run the read helper would), `sh` succeeds. Every helper run is
// recorded in calls.
func stagedBudgetSeam(t *testing.T, activity string, catErr error, calls *[][]string) {
	t.Helper()
	prev := relayRuntimeRunCommand
	relayRuntimeRunCommand = func(ctx context.Context, env []string, stdout, stderr io.Writer, argv ...string) error {
		if len(argv) > 2 && argv[1] == "run" {
			*calls = append(*calls, append([]string(nil), argv...))
			for i, arg := range argv {
				if arg == "--entrypoint" && i+1 < len(argv) {
					switch argv[i+1] {
					case "cat":
						if catErr != nil {
							return catErr
						}
						_, _ = stdout.Write([]byte(activity))
						return nil
					case "sh":
						return nil
					}
				}
			}
		}
		return nil
	}
	t.Cleanup(func() { relayRuntimeRunCommand = prev })
}

// stagedHelperCall returns the recorded helper run with that entrypoint.
func stagedHelperCall(calls [][]string, entrypoint string) []string {
	for _, call := range calls {
		for i, arg := range call {
			if arg == "--entrypoint" && i+1 < len(call) && call[i+1] == entrypoint {
				return call
			}
		}
	}
	return nil
}

// rootlessBudgetPlan is a launch plan whose refresh pass only needs the
// helper-runner fields: rootless docker, the image, and an empty sourced env.
func rootlessBudgetPlan(stderr io.Writer) *relayLaunchPlan {
	return &relayLaunchPlan{
		runtime: "docker", rootless: true, image: "img:tag",
		env: &relayLaunchEnv{}, stderr: stderr,
	}
}

// TestRefreshStagedBudgetRewritesTheStagedCopy: one pass must read the staged
// copy's activity rows through the read helper, price them with the same rules
// as RefreshBudgetState, and hand the write helper the refreshed state by env
// with an atomic, uid-1000, 0600 replace.
func TestRefreshStagedBudgetRewritesTheStagedCopy(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	activity := strings.Join([]string{
		// This month's terminal row: priced (TestApplyAuditCost pins the model).
		`{"task_id":"a","outcome":"merged","ended_at":"` + now.AddDate(0, 0, -1).UTC().Format(time.RFC3339) + `","model":"claude-opus-4-6","usage":{"executor":{"input_tokens":10000000,"output_tokens":1000}}}`,
		// Last month's terminal row: BudgetSpend must not count it.
		`{"task_id":"b","outcome":"merged","ended_at":"` + now.AddDate(0, -1, 0).UTC().Format(time.RFC3339) + `","model":"claude-opus-4-6","usage":{"executor":{"input_tokens":90000000,"output_tokens":1000}}}`,
		// A non-terminal row and an unreadable line: skipped, never spend.
		`{"task_id":"c","event":"assigned","level":"lifecycle","ts":"` + now.UTC().Format(time.RFC3339) + `"}`,
		`not a row`,
		``,
	}, "\n")
	var calls [][]string
	stagedBudgetSeam(t, activity, nil, &calls)
	stage := t.TempDir()
	plan := rootlessBudgetPlan(io.Discard)
	budget := RelayBudget{Kind: BudgetKindPayPerUse, MonthlyCapUSD: 5}
	plan.refreshStagedBudget(context.Background(), &relayLaunchStaging{configStage: stage}, budget, now)

	read := stagedHelperCall(calls, "cat")
	if read == nil {
		t.Fatalf("no read helper ran: %v", calls)
	}
	// The read helper mounts the staged copy read-only, from container root
	// with the chown caps (the tree belongs to container uid 1000).
	for _, want := range []string{
		"-v=" + stage + ":/stage:ro",
		"/stage/" + relayActivityFileName,
		// relayHelperArgv pins --user and its value as two argv elements
		// (TestRelayHelperArgv), the form every runtime accepts.
		"--user", "0:0", "--cap-drop=ALL", "--cap-add=CHOWN", "--network=none",
	} {
		if !contains(read, want) {
			t.Fatalf("read helper argv lacks %q: %v", want, read)
		}
	}

	write := stagedHelperCall(calls, "sh")
	if write == nil {
		t.Fatalf("no write helper ran: %v", calls)
	}
	// The state travels by env, never through shell quoting in argv.
	payload := ""
	for _, arg := range write {
		if v, ok := strings.CutPrefix(arg, "-e="+budgetStateEnv+"="); ok {
			payload = v
		}
	}
	if payload == "" {
		t.Fatalf("write helper argv carries no %s: %v", budgetStateEnv, write)
	}
	var state BudgetStateV1
	if err := json.Unmarshal([]byte(payload), &state); err != nil {
		t.Fatalf("state payload %q: %v", payload, err)
	}
	if state.Month != "2026-12" || state.CapUSD != 5 {
		t.Fatalf("state = %+v, want month 2026-12 cap 5", state)
	}
	// The rows the read helper returned are the rows that were priced:
	// BudgetSpend over the same bytes (its month filter and skip rules are
	// pinned by TestBudgetSpendAndHold) must agree to the cent.
	records, _, err := parseRelayAuditStream(strings.NewReader(activity))
	if err != nil {
		t.Fatal(err)
	}
	spend, _ := BudgetSpend(records, now)
	if state.SpendUSD != spend {
		t.Fatalf("spend_usd = %v, want the read helper's rows priced to %v", state.SpendUSD, spend)
	}
	if state.SpendUSD <= 5 {
		t.Fatalf("spend_usd = %v, want this month's row priced above the cap", state.SpendUSD)
	}
	if !state.Held {
		t.Fatalf("state = %+v, want held at cap 5", state)
	}
	// The write helper mounts the staged config read-write and runs the
	// atomic uid-1000 replace.
	script := ""
	for i, arg := range write {
		if arg == "-c" && i+1 < len(write) {
			script = write[i+1]
		}
	}
	if script != budgetStageWriteScript() {
		t.Fatalf("write script = %q, want %q", script, budgetStageWriteScript())
	}
	if !contains(write, "-v="+stage+":/stage") {
		t.Fatalf("write helper must mount the staged config read-write: %v", write)
	}
}

// TestRefreshStagedBudgetKeepsTheLastStateWhenTheRowsCannotBeRead: a pass
// whose read helper fails must not rewrite the staged state — resetting the
// spend to zero would lift a cap hold for one tick.
func TestRefreshStagedBudgetKeepsTheLastStateWhenTheRowsCannotBeRead(t *testing.T) {
	var calls [][]string
	stagedBudgetSeam(t, "", errReadFailed, &calls)
	plan := rootlessBudgetPlan(io.Discard)
	plan.refreshStagedBudget(context.Background(), &relayLaunchStaging{configStage: t.TempDir()},
		RelayBudget{Kind: BudgetKindPayPerUse, MonthlyCapUSD: 5}, time.Now())
	if stagedHelperCall(calls, "sh") != nil {
		t.Fatalf("write helper ran on a failed read: %v", calls)
	}
}

// TestRefreshStagedBudgetSkipsWithoutACap: no cap, no helpers — the relay's
// budgetCapReached never holds without one.
func TestRefreshStagedBudgetSkipsWithoutACap(t *testing.T) {
	var calls [][]string
	stagedBudgetSeam(t, "", nil, &calls)
	plan := rootlessBudgetPlan(io.Discard)
	plan.refreshStagedBudget(context.Background(), &relayLaunchStaging{configStage: t.TempDir()},
		RelayBudget{Kind: BudgetKindPayPerUse}, time.Now())
	if len(calls) != 0 {
		t.Fatalf("helper calls = %d, want none without a cap", len(calls))
	}
}

// TestBudgetStageWriteScript pins the write helper's shell: an atomic
// tmp+mv replace of the staged file, owned by container uid 1000, mode 0600 —
// the shape RefreshBudgetState writes on the host.
func TestBudgetStageWriteScript(t *testing.T) {
	got := budgetStageWriteScript()
	file := "/stage/" + budgetStateFileName
	for _, want := range []string{
		"printf %s \"$" + budgetStateEnv + "\"",
		"> " + file + ".tmp",
		"chown 1000:1000 " + file + ".tmp",
		"chmod 600 " + file + ".tmp",
		"mv " + file + ".tmp " + file,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("write script %q lacks %q", got, want)
		}
	}
	if !strings.HasSuffix(got, "mv "+file+".tmp "+file) {
		t.Fatalf("write script %q must end with the atomic replace", got)
	}
}

// TestLaunchRelayContainerRefreshesTheStagedBudgetUnderRootlessDocker: a
// rootless launch with a capped budget refreshes the instance dir's state
// before staging it (the copy is the relay's only view) and starts the timer
// that keeps the copy fresh while the container runs.
func TestLaunchRelayContainerRefreshesTheStagedBudgetUnderRootlessDocker(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	if err := h.store.Save(&ProfileSet{
		Version: ProfilesVersion,
		Active:  "acme",
		Profiles: []Profile{{
			Name: "acme", Hub: "wss://acme.example/contribute",
			ContributorID: "c1", RegistrationToken: "tok-acme",
			Relays: []Relay{{Name: "acme-relay", Backend: "codex", Model: "m-codex", Effort: "high",
				Budget: RelayBudget{Kind: BudgetKindPayPerUse, MonthlyCapUSD: 5}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIVE_CONTAINER_RUNTIME", "docker")
	prevGrace := relayStartupGrace
	relayStartupGrace = time.Millisecond
	t.Cleanup(func() { relayStartupGrace = prevGrace })
	// The harness's fake answers everything but docker's rootless probe.
	prev := relayRuntimeRunCommand
	relayRuntimeRunCommand = func(ctx context.Context, env []string, stdout, stderr io.Writer, argv ...string) error {
		if len(argv) > 1 && argv[1] == "info" {
			_, _ = stdout.Write([]byte("[name=rootless]"))
			return nil
		}
		return prev(ctx, env, stdout, stderr, argv...)
	}
	t.Cleanup(func() { relayRuntimeRunCommand = prev })

	instance := h.store.InstanceStore("acme-relay")
	if err := LaunchRelayContainer(context.Background(), RelayLaunchConfig{
		Name: "acme-relay", Root: h.store, Instance: instance,
		Stdout: io.Discard, Stderr: h.stderr,
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.stderr.String(), "Budget: the staged spend state is refreshed every 60s") {
		t.Fatalf("launch log lacks the budget refresh line:\n%s", h.stderr.String())
	}
	// The launch-time refresh landed in the instance dir before the copy was
	// staged from it; without it a rootless relay starts from whatever a
	// previous status run last recorded.
	data, err := os.ReadFile(filepath.Join(instance.dir, budgetStateFileName))
	if err != nil {
		t.Fatalf("instance budget state after launch: %v", err)
	}
	if !strings.Contains(string(data), `"cap_usd":5`) {
		t.Fatalf("instance budget state = %q, want cap 5", data)
	}
}
