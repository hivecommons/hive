package automerge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

func readinessFixture(t *testing.T, durable bool) (*preparationAPI, *Engine, string) {
	t.Helper()
	api, srv := newPreparationAPI(t)
	dir := ""
	if durable {
		dir = filepath.Join(t.TempDir(), "preparation")
	}

	c := preparationEngine(srv.URL, NewBasePreparationStore(dir))
	c.requiredChecksForRepo = func(string) (map[string]bool, bool) { return map[string]bool{"build": true}, true }
	c.reviewGate = &ReviewGate{RequireApproval: func() bool { return true }, Verdict: func(_ string, number int, head string) ReviewGateVerdict {
		api.mu.Lock()
		defer api.mu.Unlock()
		exact := api.prs[number].GetHead().GetSHA() == head
		return ReviewGateVerdict{Loaded: true, Found: exact, Approved: exact}
	}}
	if ev, _, _, err := preparationGate(c, 1, "main", "head1"); err != nil || !ev.BranchUpdated {
		t.Fatalf("initial refresh: %+v %v", ev, err)
	}
	api.prs[1].Head.SHA = gh.Ptr("refreshed1")
	api.pending["refreshed1"] = true
	api.behind["refreshed1"] = 1
	api.baseSHA = "base2"
	api.additionalChecks["head2"] = []string{"unreported"}
	return api, c, srv.URL
}

func TestPreparationCompletedOwnerYieldsAndSurvivesRestart(t *testing.T) {
	api, c, url := readinessFixture(t, true)
	var logs bytes.Buffer
	c.logger = slog.New(slog.NewTextHandler(&logs, nil))
	if ev, reason, _, err := preparationGate(c, 2, "main", "head2"); err != nil || !ev.BranchUpdated {
		t.Fatalf("ready independent successor: %+v %q %v", ev, reason, err)
	}
	if !strings.Contains(logs.String(), "completed owner yielded") || !strings.Contains(logs.String(), "former_owner=1") {
		t.Fatalf("successful yielding lacks distinct durable observability: %s", logs.String())
	}
	st, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil || st.Owner.Number != 2 || len(st.Waiters) != 1 || st.Waiters[0].Number != 1 || !st.Waiters[0].Yielded {
		t.Fatalf("yield lost priority: %+v %v", st, err)
	}
	restarted := preparationEngine(url, NewBasePreparationStore(c.preparationStore().dir))
	restarted.requiredChecksForRepo = c.requiredChecksForRepo
	restarted.reviewGate = c.reviewGate
	for i := 0; i < 3; i++ {
		if _, reason, _, err := preparationGate(restarted, 1, "main", "refreshed1"); err != nil || reason != fixtureWaits(t, restarted, 2) {
			t.Fatalf("unresolved second refresh: %q %v", reason, err)
		}
		restarted.observeBasePreparation(stageLaneSelf, "acme", "widget", api.prs[1], "required-check-pending:build", false, nil)
	}
	if api.updates[1] != 1 || api.updates[2] != 1 {
		t.Fatalf("pending-head refresh stampede: %v", api.updates)
	}
	st, _ = restarted.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if len(st.Waiters) != 1 || !st.Waiters[0].Yielded {
		t.Fatalf("pending observation erased former owner: %+v", st)
	}
	api.prs[2].Head.SHA = gh.Ptr("refreshed2")
	api.pending["refreshed2"] = true
	api.pending["refreshed1"] = false
	if _, reason, _, err := preparationGate(restarted, 3, "main", "head3"); err != nil || reason != basePreparationSlotsInUse {
		t.Fatalf("ready former owner was overtaken: %q %v", reason, err)
	}
	// #2 still holds the slot; the former owner is first in line, ahead of #3.
	st, err = restarted.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil || st.Owner.Number != 2 || len(st.Waiters) != 2 || st.Waiters[0].Number != 1 || st.Waiters[1].Number != 3 {
		t.Fatalf("ready former owner lost its place in line: %+v %v", st, err)
	}
	if ev, reason, _, err := preparationGate(restarted, 1, "main", "refreshed1"); err != nil || !ev.BranchUpdated {
		t.Fatalf("ready former owner could not regain priority: %+v %q %v", ev, reason, err)
	}
}

// dropProtectionCache drops the cached "Branch not protected" answer when a
// fixture changes its protection under it. It goes through the
// branch_protection_rule webhook path; the client must list acme/widget or the
// delivery is ignored.
func dropProtectionCache(t *testing.T, c *Engine) {
	t.Helper()
	client := hgithub.NewClientForTest("http://127.0.0.1", "acme", []string{"acme/widget"}, c.logger)
	if _, err := client.HandleWebhookEvent("branch_protection_rule", []byte(`{"repository":{"full_name":"acme/widget"}}`)); err != nil {
		t.Fatal(err)
	}
}

func TestPreparationReadinessDistinguishesObservedPendingFromMissing(t *testing.T) {
	api, c, _ := readinessFixture(t, false)
	green, reason, err := c.commitGreenForPR(context.Background(), "acme", "widget", "main", "refreshed1", 1, time.Time{}, newExpectedCheckCache())
	if err != nil || green || reason != "status-pending" {
		t.Fatalf("unprotected fixture's actual CI blocker: green=%v reason=%q err=%v", green, reason, err)
	}
	if ready, known := c.preparationReadiness(context.Background(), "acme", "widget", api.prs[1], stageLaneSelf); ready || !known {
		t.Fatalf("observed pending was mistaken for absent evidence: ready=%v known=%v", ready, known)
	}
	api.missing["refreshed1"] = true
	if ready, known := c.preparationReadiness(context.Background(), "acme", "widget", api.prs[1], stageLaneSelf); ready || known {
		t.Fatalf("absent evidence was mistaken for observed pending: ready=%v known=%v", ready, known)
	}
	api.missing["refreshed1"] = false
	api.requirementsError = true
	dropProtectionCache(t, c)
	if ready, known := c.preparationReadiness(context.Background(), "acme", "widget", api.prs[1], stageLaneSelf); ready || known {
		t.Fatalf("configuration fallback was mistaken for authoritative requirements: ready=%v known=%v", ready, known)
	}
}

func TestPreparationReadinessRequiresSupportedLaneAndReviewEvidence(t *testing.T) {
	api, c, _ := readinessFixture(t, false)
	ctx := context.Background()
	if ready, known := c.preparationReadiness(ctx, "acme", "widget", api.prs[2], stageLaneSelf); !ready || !known {
		t.Fatalf("missing positive control: ready=%v known=%v", ready, known)
	}
	if ready, known := c.preparationReadiness(ctx, "acme", "widget", api.prs[2], stageLaneContributor); ready || known {
		t.Fatalf("unsupported lane admitted: ready=%v known=%v", ready, known)
	}
	c.reviewGate.Verdict = nil
	if ready, known := c.preparationReadiness(ctx, "acme", "widget", api.prs[2], stageLaneSelf); ready || known {
		t.Fatalf("missing review provider admitted: ready=%v known=%v", ready, known)
	}
}

func TestPreparationFilesRejectsUnknownAndMissingPaths(t *testing.T) {
	for _, invalid := range []string{"unknown-count", "empty-path", "missing-files"} {
		t.Run(invalid, func(t *testing.T) {
			api, srv := newPreparationAPI(t)
			c := preparationEngine(srv.URL, NewBasePreparationStore(""))
			ctx := context.Background()
			if files, err := c.preparationFiles(ctx, "acme", "widget", api.prs[2]); err != nil || len(files) != 1 || files[0] != "file2.go" {
				t.Fatalf("missing complete-path positive control: %v %v", files, err)
			}
			switch invalid {
			case "unknown-count":
				api.prs[2].ChangedFiles = nil
			case "empty-path":
				api.files[2][0].Filename = gh.Ptr("")
			case "missing-files":
				api.files[2] = nil
			}
			if files, err := c.preparationFiles(ctx, "acme", "widget", api.prs[2]); err == nil || files != nil {
				t.Fatalf("incomplete path evidence accepted: %v %v", files, err)
			}
		})
	}
}

func TestPreparationAndBootUseTheSameDestinationDirectory(t *testing.T) {
	if got := destinationDirectory(New(nil, Options{})); got != DefaultDestinationMergeDirectory() {
		t.Fatalf("default sweep=%q boot/relay=%q", got, DefaultDestinationMergeDirectory())
	}
	for _, dir := range []string{"", filepath.Join(t.TempDir(), "preparation")} {
		c := New(nil, Options{BasePreparation: NewBasePreparationStore(dir)})
		if got, want := destinationDirectory(c), hgithub.DestinationMergeDirectoryForPreparation(dir); got != want {
			t.Fatalf("configured sweep=%q shared derivation=%q", got, want)
		}
	}
}

func TestPreparationCannotYieldOnUnsafeOrMissingEvidence(t *testing.T) {
	for _, blocker := range []string{"unresolved", "repair", "legacy-attempt", "dependency", "missing-dependency", "unreadable-dependency", "late-dependency", "shared-claim", "reference", "stack", "pagination", "incomplete-count", "rename", "head-moved", "base-moved", "candidate-ci", "candidate-review", "owner-ci-missing", "candidate-ci-missing", "owner-ci-stale", "required-ci-missing"} {
		t.Run(blocker, func(t *testing.T) {
			api, c, _ := readinessFixture(t, false)
			if !c.preparationMayPass(context.Background(), "acme", "widget", "main", api.prs[2], api.prs[1], stageLaneSelf, stageLaneSelf) {
				t.Fatal("negative test lacks a working independent-ready positive control")
			}
			var logs bytes.Buffer
			c.logger = slog.New(slog.NewTextHandler(&logs, nil))
			switch blocker {
			case "unresolved":
				api.prs[1].Head.SHA = gh.Ptr("head1")
			case "repair", "legacy-attempt":
				_ = c.preparationStore().change(preparationKey("acme", "widget", "main"), func(st *basePreparation) error {
					if blocker == "repair" {
						st.Owner.Repair = true
					} else {
						attempt := st.Attempts[1]
						attempt.AuthoritativeBase = false
						st.Attempts[1] = attempt
					}

					return nil
				})
			case "dependency":
				api.dependencyBlocked = true
			case "missing-dependency":
				api.dependencyMissing = true
			case "unreadable-dependency":
				api.dependencyError = true
			case "late-dependency":
				api.onFiles = func(a *preparationAPI, _ int) { a.dependencyBlocked = true }
			case "shared-claim":
				api.prs[2].Body = api.prs[1].Body
			case "reference":
				api.prs[2].Body = gh.Ptr("Closes #102\nDepends on #1")
			case "stack":
				api.stacked = true
			case "pagination":
				api.truncated = true
			case "incomplete-count":
				api.prs[2].ChangedFiles = gh.Ptr(2)
			case "rename":
				api.files[2][0].PreviousFilename = gh.Ptr("file1.go")
			case "head-moved":
				api.onFiles = func(a *preparationAPI, n int) {
					if n == 2 {
						a.prs[2].Head.SHA = gh.Ptr("unexpected")
					}
				}

			case "base-moved":
				api.onFiles = func(a *preparationAPI, _ int) { a.baseSHA = "base3" }
			case "candidate-ci":
				api.pending["head2"] = true
			case "candidate-review":
				c.reviewGate.Verdict = func(string, int, string) ReviewGateVerdict { return ReviewGateVerdict{} }
			case "owner-ci-missing":
				api.missing["refreshed1"] = true
			case "candidate-ci-missing":
				api.missing["head2"] = true
			case "owner-ci-stale":
				api.stale["refreshed1"] = true
			case "required-ci-missing":
				api.requiredContexts = []string{"build", "unreported"}
				dropProtectionCache(t, c)
				if ready, known := c.preparationReadiness(context.Background(), "acme", "widget", api.prs[2], stageLaneSelf); !ready || !known {
					t.Fatalf("missing-owner-evidence test blocked the candidate instead: ready=%v known=%v", ready, known)
				}
				if ready, known := c.preparationReadiness(context.Background(), "acme", "widget", api.prs[1], stageLaneSelf); ready || known {
					t.Fatalf("owner's missing required context remained known: ready=%v known=%v", ready, known)
				}
			}
			if ev, _, _, err := preparationGate(c, 2, "main", api.prs[2].GetHead().GetSHA()); err != nil || ev.BranchUpdated || api.updates[2] != 0 {
				t.Fatalf("unsafe %s advanced: %+v %v %v", blocker, ev, err, api.updates)
			}
			if strings.Contains(logs.String(), "completed owner yielded") {
				t.Fatalf("blocked admission emitted a successful yield: %s", logs.String())
			}
		})
	}
}

// setPreparationChangedFiles pins the changed paths the fixture's files API
// returns for one PR, keeping its ChangedFiles count consistent so
// preparationFiles accepts the list as complete.
func setPreparationChangedFiles(api *preparationAPI, number int, paths ...string) {
	api.files[number] = make([]*gh.CommitFile, 0, len(paths))
	for _, path := range paths {
		api.files[number] = append(api.files[number], &gh.CommitFile{Filename: gh.Ptr(path)})
	}
	api.prs[number].ChangedFiles = gh.Ptr(len(paths))
}

// TestDocsOnlyPathClassification pins which paths count as documentary. The
// list must stay narrow: anything a build, lint, or test can read is not
// documentary, even when it looks like prose.
func TestDocsOnlyPathClassification(t *testing.T) {
	for _, path := range []string{
		"src/docs/contributor-relay.md",
		"docs/README.md",
		"changelog.d/25500.md",
		"README.md",
		"CHANGELOG.md",
		"ADOPTERS.md",
		"ROADMAP.md",
		"RELEASES.md",
	} {
		if !isDocsOnlyPath(path) {
			t.Errorf("isDocsOnlyPath(%q) = false, want true", path)
		}
	}
	for _, path := range []string{
		"",
		"docs",
		"src/docs/",
		"docs/../secrets.md",
		"src/pkg/docs.go",
		"src/pkg/github/automerge/automerge.go",
		"Justfile",
		"Makefile",
		".github/workflows/ci.yml",
		"scripts/release.sh",
		"cmd/README.md",
		"go.mod",
		"config/hive.yaml",
		"src/docsx/notes.md",
	} {
		if isDocsOnlyPath(path) {
			t.Errorf("isDocsOnlyPath(%q) = true, want false", path)
		}
	}
}

// TestPreparationIndependenceIgnoresSharedDocumentaryPaths pins the bypass:
// a ready successor that overlaps a known-not-ready front only on
// documentation paths is independent and may pass, while any overlap on a
// path that can affect a build or test still holds it. Disjoint PRs behave as
// before.
func TestPreparationIndependenceIgnoresSharedDocumentaryPaths(t *testing.T) {
	cases := []struct {
		name      string
		front     []string
		successor []string
		wantPass  bool
	}{
		{
			name:      "successor sharing only src/docs page passes",
			front:     []string{"src/docs/contributor-relay.md", "file1.go"},
			successor: []string{"src/docs/contributor-relay.md", "file2.go"},
			wantPass:  true,
		},
		{
			name:      "successor sharing only root docs passes",
			front:     []string{"README.md", "changelog.d/25500.md", "file1.go"},
			successor: []string{"README.md", "changelog.d/25500.md", "file2.go"},
			wantPass:  true,
		},
		{
			name:      "shared go file still holds",
			front:     []string{"src/docs/contributor-relay.md", "file1.go"},
			successor: []string{"src/docs/contributor-relay.md", "file1.go"},
			wantPass:  false,
		},
		{
			name:      "shared Justfile still holds",
			front:     []string{"Justfile"},
			successor: []string{"Justfile"},
			wantPass:  false,
		},
		{
			name:      "shared workflow still holds",
			front:     []string{".github/workflows/ci.yml"},
			successor: []string{".github/workflows/ci.yml"},
			wantPass:  false,
		},
		{
			name:      "disjoint paths behave as before",
			front:     []string{"file1.go"},
			successor: []string{"file2.go"},
			wantPass:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, c, _ := readinessFixture(t, false)
			setPreparationChangedFiles(api, 1, tc.front...)
			setPreparationChangedFiles(api, 2, tc.successor...)
			got := c.preparationMayPass(context.Background(), "acme", "widget", "main", api.prs[2], api.prs[1], stageLaneSelf, stageLaneSelf)
			if got != tc.wantPass {
				t.Fatalf("preparationMayPass = %v, want %v", got, tc.wantPass)
			}
		})
	}
}

// TestPreparationSharedDocsDoNotReleaseReadyOwner pins that a documentary
// overlap is not a merge train: a successor that shares only prose with a
// green, reviewed owner is outside its train and merges on its own
// evaluation (hivecommons/hive#26258), one that shares a build-affecting
// file is held, and in neither case is the single owner replaced.
func TestPreparationSharedDocsDoNotReleaseReadyOwner(t *testing.T) {
	api, c, _ := readinessFixture(t, false)
	setPreparationChangedFiles(api, 1, "src/docs/contributor-relay.md", "file1.go")
	setPreparationChangedFiles(api, 2, "src/docs/contributor-relay.md", "file2.go")
	api.pending["refreshed1"] = false // the owner is green and reviewed
	api.behind["head2"] = 0           // the successor is already current
	ev, reason, stop, err := preparationGate(c, 2, "main", "head2")
	if err != nil {
		t.Fatal(err)
	}
	if stop || reason != "" || ev.BranchUpdated {
		t.Fatalf("a prose-only overlap held a current successor: %+v %q stop=%v", ev, reason, stop)
	}
	setPreparationChangedFiles(api, 2, "src/docs/contributor-relay.md", "file1.go")
	api.prs[2].Head.SHA = gh.Ptr("head2b") // a new head: the file list is read again
	ev, reason, stop, err = preparationGate(c, 2, "main", "head2b")
	if err != nil {
		t.Fatal(err)
	}
	if !stop || reason != preparationQueued(1) || ev.BranchUpdated {
		t.Fatalf("a shared build-affecting file did not hold the successor: %+v %q stop=%v", ev, reason, stop)
	}
	if api.updates[2] != 0 || api.merges[2] != 0 {
		t.Fatalf("gate mutated the held successor: updates=%v merges=%v", api.updates, api.merges)
	}
	st, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil || st.Owner.Number != 1 {
		t.Fatalf("owner replaced by a documentation overlap: %+v %v", st, err)
	}
}

func TestPreparationSweepAndRelayShareDestinationGuard(t *testing.T) {
	api, c, url := readinessFixture(t, false)
	_, release, err := hgithub.AcquireDestinationMerge(context.Background(), "", "acme/widget", "main")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, _, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 2, true); !errors.Is(err, hgithub.ErrDestinationMergeBusy) {
		t.Fatalf("sweep escaped destination guard: %v", err)
	}
	client := hgithub.NewClientForTest(url, "acme", nil, c.logger)
	if _, err := client.MergePR(context.Background(), "acme/widget", 2, "squash", "head2"); !errors.Is(err, hgithub.ErrDestinationMergeBusy) {
		t.Fatalf("relay merge escaped same destination guard: %v", err)
	}
	if api.merges[2] != 0 || api.updates[2] != 0 {
		t.Fatalf("guard allowed mutation: merges=%v updates=%v", api.merges, api.updates)
	}
}

func TestPreparationConcurrentYieldAdmitsOnlyOneMutation(t *testing.T) {
	api, c, _ := readinessFixture(t, false)
	var wg sync.WaitGroup
	for _, number := range []int{2, 3} {
		wg.Add(1)
		go func(number int) {
			defer wg.Done()
			_, _, _, err := preparationGate(c, number, "main", api.prs[number].GetHead().GetSHA())
			if err != nil {
				t.Error(err)
			}
		}(number)
	}
	wg.Wait()
	if api.updates[1] != 1 || api.updates[2]+api.updates[3] != 1 {
		t.Fatalf("completed owner yielded to concurrent mutations: %v", api.updates)
	}
}

func TestPreparationReadyFirstWithoutActiveOwner(t *testing.T) {
	api, c, _ := readinessFixture(t, false)
	_ = c.preparationStore().change(preparationKey("acme", "widget", "main"), func(st *basePreparation) error {
		ticket := st.Owner
		ticket.Head = "refreshed1"
		st.Waiting = []preparationCandidate{ticket}
		st.Owner = preparationCandidate{}
		return nil
	})
	if ev, _, _, err := preparationGate(c, 2, "main", "head2"); err != nil || !ev.BranchUpdated {
		t.Fatalf("blocked oldest waiting entry: %+v %v", ev, err)
	}
	if api.updates[1] != 1 || api.updates[2] != 1 {
		t.Fatalf("unexpected refreshes: %v", api.updates)
	}
}

func TestPreparationClaimUsesLiveBaseNotPRBasePayload(t *testing.T) {
	api, c, _ := readinessFixture(t, false)
	api.baseSHA = "base2"
	api.prs[1].Base.SHA = gh.Ptr("stale-base")
	api.prs[1].Head.SHA = gh.Ptr("refreshed1")
	if err := c.claimBasePreparationUpdate(context.Background(), "acme", "widget", 1, "refreshed1"); err != nil {
		t.Fatal(err)
	}
	st, _ := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if st.Attempt.Base != "base2" || !st.Attempt.AuthoritativeBase {
		t.Fatalf("stale PR base used as authoritative: %+v", st)
	}
}

// TestPreparationRefreshCoalescesWhileCIPending pins refresh coalescing: an
// owner whose last bot refresh still has CI in flight is not refreshed again
// for a base move that misses its files, so that CI is not cancelled and
// paid for twice. The refresh goes ahead once that CI finishes green or red,
// when the base delta touches the PR's files or cannot be read, and once
// preparationRefreshCoalesceMaxWait has passed since the last refresh.
func TestPreparationRefreshCoalescesWhileCIPending(t *testing.T) {
	cases := []struct {
		name        string
		mutate      func(api *preparationAPI, c *Engine)
		wantRefresh bool
	}{
		{name: "ci pending defers the refresh"},
		{name: "ci not reported yet defers the refresh", mutate: func(api *preparationAPI, _ *Engine) {
			api.pending["refreshed1"] = false
			api.missing["refreshed1"] = true
		}},
		{name: "ci finished green refreshes", mutate: func(api *preparationAPI, _ *Engine) { api.pending["refreshed1"] = false }, wantRefresh: true},
		{name: "ci failed refreshes", mutate: func(api *preparationAPI, _ *Engine) {
			api.pending["refreshed1"] = false
			api.failing["refreshed1"] = true
		}, wantRefresh: true},
		{name: "base delta touching the PR's files refreshes", mutate: func(api *preparationAPI, _ *Engine) {
			api.baseDelta["base1...base2"] = []*gh.CommitFile{{Filename: gh.Ptr("file1.go")}}
		}, wantRefresh: true},
		{name: "unreadable base delta refreshes", mutate: func(api *preparationAPI, _ *Engine) { delete(api.baseDelta, "base1...base2") }, wantRefresh: true},
		{name: "max wait elapsed refreshes", mutate: func(_ *preparationAPI, c *Engine) {
			later := time.Now().Add(preparationRefreshCoalesceMaxWait)
			c.now = func() time.Time { return later }
		}, wantRefresh: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, c, _ := readinessFixture(t, false)
			api.baseDelta["base1...base2"] = []*gh.CommitFile{{Filename: gh.Ptr("CHANGELOG.md")}, {Filename: gh.Ptr("other.go")}}
			if tc.mutate != nil {
				tc.mutate(api, c)
			}
			ev, reason, stop, err := preparationGate(c, 1, "main", "refreshed1")
			if err != nil || !stop {
				t.Fatalf("owner gate: %+v %q stop=%v err=%v", ev, reason, stop, err)
			}
			if tc.wantRefresh {
				if !ev.BranchUpdated || api.updates[1] != 2 {
					t.Fatalf("refresh withheld: %+v %q updates=%v", ev, reason, api.updates)
				}
				return
			}
			if ev.BranchUpdated || reason != basePreparationCoalescing || api.updates[1] != 1 {
				t.Fatalf("re-refreshed while CI on the last refresh runs: %+v %q updates=%v", ev, reason, api.updates)
			}
			st, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
			if err != nil || st.Owner.Number != 1 || st.Attempt.Head != "head1" {
				t.Fatalf("coalescing lost the owner or its attempt: %+v %v", st, err)
			}
		})
	}
}

// TestPreparationGreenReviewedOwnerNotOvertaken pins the successor hold: once
// the preparation owner is green and reviewed on its completed refresh, a
// current successor that is otherwise ready waits behind it instead of
// merging first and making the owner stale again. A pending or unreviewed
// owner still lets a ready successor pass (readiness first), and the hold
// ends after preparationRefreshCoalesceMaxWait.
func TestPreparationGreenReviewedOwnerNotOvertaken(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(api *preparationAPI, c *Engine)
		wantHold bool
	}{
		{name: "green reviewed owner holds the successor", wantHold: true},
		{name: "pending owner does not hold", mutate: func(api *preparationAPI, _ *Engine) { api.pending["refreshed1"] = true }},
		{name: "unreviewed owner does not hold", mutate: func(_ *preparationAPI, c *Engine) {
			c.reviewGate.Verdict = func(_ string, number int, _ string) ReviewGateVerdict {
				return ReviewGateVerdict{Loaded: true, Found: true, Approved: number != 1}
			}
		}},
		{name: "unrefreshed owner does not hold", mutate: func(api *preparationAPI, _ *Engine) { api.prs[1].Head.SHA = gh.Ptr("head1") }},
		{name: "max wait elapsed does not hold", mutate: func(_ *preparationAPI, c *Engine) {
			later := time.Now().Add(preparationRefreshCoalesceMaxWait)
			c.now = func() time.Time { return later }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, c, _ := readinessFixture(t, false)
			api.pending["refreshed1"] = false
			api.behind["head2"] = 0 // the successor is already current
			// It is in the owner's merge train: only a train's own members
			// keep their order behind a green front (hivecommons/hive#26258).
			setPreparationChangedFiles(api, 2, "file1.go")
			if tc.mutate != nil {
				tc.mutate(api, c)
			}
			ev, reason, stop, err := preparationGate(c, 2, "main", "head2")
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantHold {
				if !stop || reason != preparationQueued(1) || ev.BranchUpdated {
					t.Fatalf("successor overtook a green reviewed owner: %+v %q stop=%v", ev, reason, stop)
				}
			} else if stop || reason != "" {
				t.Fatalf("current successor held without cause: %q stop=%v", reason, stop)
			}
			if api.updates[2] != 0 || api.merges[2] != 0 {
				t.Fatalf("gate mutated the successor: updates=%v merges=%v", api.updates, api.merges)
			}
		})
	}
}
