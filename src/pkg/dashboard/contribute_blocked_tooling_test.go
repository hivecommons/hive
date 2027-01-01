package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#11775 / #11776: a contributor's agent could not push to its
// fork (task token without the `workflow` scope), printed a blocked verdict
// for it, and the relay labelled both issues `blocked`. The hub booked the
// full with-PR cooldown and the fleet-wide workflow gate parked the issues
// with no PR and nothing coming to release them. The hub now reclassifies a
// blocked verdict whose reason is the contributor's own tooling as idle and
// lifts the label.

const toolingBlockedReason = "the push to my fork is rejected because the token lacks workflow scope, and syncing the fork's v5 is blocked by the gh wrapper; the commit is ready in"

func TestBlockedVerdictToolingFailure_Classifier(t *testing.T) {
	tooling := []string{
		toolingBlockedReason,
		"push to my fork was rejected: refusing to allow a GitHub App to create or update workflow",
		"Fix is ready locally but the push to my fork is rejected: the token lacks the `workflow` scope",
		"git push failed with HTTP 403",
		"permission denied when pushing the branch",
		"cannot push: authentication failed for https://github.com/x/y",
		"the fork's v6 is behind upstream and the gh wrapper refuses to sync it",
		"GH_TOKEN does not have the repo scope needed to open the PR",
	}
	for _, reason := range tooling {
		if !isBlockedVerdictToolingFailure(reason) {
			t.Errorf("reason must classify as a contributor tooling failure: %q", reason)
		}
		if v, ok := reclassifyToolingBlockedVerdict(completionVerdictBlocked, reason, ""); !ok || v != completionVerdictIdle {
			t.Errorf("blocked + tooling reason must demote to idle, got (%q, %v) for %q", v, ok, reason)
		}
	}
	external := []string{
		blockedReason,
		"waiting on projectbluefin/utah-packages to publish a factory image with the recipes",
		"the upstream library has not released the API this needs",
		"depends on hivecommons/hub#42 landing first",
	}
	for _, reason := range external {
		if isBlockedVerdictToolingFailure(reason) {
			t.Errorf("genuine external-dependency reason must NOT classify as tooling: %q", reason)
		}
		if v, ok := reclassifyToolingBlockedVerdict(completionVerdictBlocked, reason, ""); ok || v != completionVerdictBlocked {
			t.Errorf("blocked + external reason must pass through, got (%q, %v) for %q", v, ok, reason)
		}
	}
	// Only a blocked verdict is subject to reclassification: a no_work_needed
	// or shipped completion with tooling words in its reason is left alone.
	for _, verdict := range []string{completionVerdictNoWorkNeeded, completionVerdictShipped, completionVerdictIdle, completionVerdictNeedsDecision} {
		if v, ok := reclassifyToolingBlockedVerdict(verdict, toolingBlockedReason, ""); ok || v != verdict {
			t.Errorf("verdict %q must pass through unchanged, got (%q, %v)", verdict, v, ok)
		}
	}
}

func TestBlockedVerdictToolingFailure_ReleaseCommentIsMarkedAndBounded(t *testing.T) {
	long := "push rejected: " + strings.Repeat("§", noWorkReasonMaxLen*2)
	body := toolingBlockedReleaseComment("mrbobbytables", long)
	if !strings.HasPrefix(body, toolingBlockedReleaseMarker) {
		t.Fatalf("release comment must start with the marker, got %q", body[:80])
	}
	if !strings.Contains(body, "@mrbobbytables") || !strings.Contains(body, "`"+blockedWorkflowLabel+"`") {
		t.Fatalf("release comment must name the reporter and the label: %q", body)
	}
	if n := strings.Count(body, "§"); n == 0 || n > noWorkReasonMaxLen {
		t.Fatalf("release comment must carry the reason capped at %d bytes, got %d marks", noWorkReasonMaxLen, n)
	}
	anon := toolingBlockedReleaseComment("", "")
	if strings.Contains(anon, "@") || strings.Contains(anon, "Reported reason") {
		t.Fatalf("anonymous, reasonless comment must omit the handle and the reason tail: %q", anon)
	}
}

// projectbluefin/utah#1002 was labelled `blocked` 30 seconds after a relay
// comment that was only the footer. A blocked verdict that says nothing is
// booked idle and its label released, like a tooling failure.
func TestBlockedVerdictReasonlessIsReleased(t *testing.T) {
	for _, reason := range []string{
		"",
		"   \n\t",
		"---\n🐝 **Hive Agent**: `contributor` | **SHA:** `aa24e6f`",
		"<!-- hive:verdict -->\n---",
		"…",
	} {
		if !isBlockedVerdictReasonless(reason) {
			t.Errorf("isBlockedVerdictReasonless(%q) = false, want true", reason)
		}
		if v, ok := reclassifyToolingBlockedVerdict(completionVerdictBlocked, reason, ""); !ok || v != completionVerdictIdle {
			t.Errorf("reasonless blocked verdict %q: got (%q, %v), want idle", reason, v, ok)
		}
		if got := blockedReleaseMarker(reason); got != reasonlessBlockedReleaseMarker {
			t.Errorf("marker for %q = %q", reason, got)
		}
	}
	// A step request marker is an ask in comment form (#27719), not the
	// footer-and-punctuation noise this ground refuses: the reason it carries
	// must reach the blocked booking the relay kept for it.
	for _, reason := range []string{"waiting on #450", "#450", "---\nblocked until the factory publishes\n🐝 **Hive Agent**", "<!-- hive:request step=redispatch -->"} {
		if isBlockedVerdictReasonless(reason) {
			t.Errorf("isBlockedVerdictReasonless(%q) = true, want false", reason)
		}
	}
	body := toolingBlockedReleaseComment("kylerankin", "---\n🐝 **Hive Agent**")
	if !strings.HasPrefix(body, reasonlessBlockedReleaseMarker) || !strings.Contains(body, "gave no reason") || !strings.Contains(body, "@kylerankin") || strings.Contains(body, "Reported reason") {
		t.Fatalf("reasonless release comment = %q", body)
	}
	if blockedReleaseMarker(toolingBlockedReason) != toolingBlockedReleaseMarker {
		t.Fatal("a tooling reason keeps the tooling marker")
	}
}

// toolingReleaseFixture records what the hub asked the forge to do.
type toolingReleaseFixture struct {
	mu       sync.Mutex
	calls    []string
	err      error
	released chan struct{}
}

func newToolingReleaseFixture() *toolingReleaseFixture {
	return &toolingReleaseFixture{released: make(chan struct{}, 8)}
}

func (f *toolingReleaseFixture) release(_ context.Context, repo string, number int, reporter, reason string) error {
	f.mu.Lock()
	f.calls = append(f.calls, fmt.Sprintf("%s#%d by %s: %s", repo, number, reporter, reason))
	f.mu.Unlock()
	f.released <- struct{}{}
	return f.err
}

func TestBlockedVerdictToolingFailure_ReleaseSkipsNonIssueTasks(t *testing.T) {
	hub, _ := covK2Hub(t)
	fx := newToolingReleaseFixture()
	hub.toolingBlockedReleaser = fx.release

	hub.releaseToolingBlockedIssue(nil, "u", "r")
	hub.releaseToolingBlockedIssue(&WSTaskAssign{Kind: "pr", Repo: "o/r", Number: 5}, "u", "r")
	hub.releaseToolingBlockedIssue(&WSTaskAssign{Kind: "issue", Repo: "", Number: 5}, "u", "r")
	hub.releaseToolingBlockedIssue(&WSTaskAssign{Kind: "issue", Repo: "o/r", Number: 0}, "u", "r")
	hub.releaseToolingBlockedIssue(&WSTaskAssign{Kind: "issue", Repo: "o/r", Number: 5, ExternalID: "LIN-1"}, "u", "r")
	if len(fx.calls) != 0 {
		t.Fatalf("only GitHub-backed issue tasks may be released, got %v", fx.calls)
	}

	hub.releaseToolingBlockedIssue(&WSTaskAssign{Kind: "issue", Repo: "o/r", Number: 5}, "u", "r")
	if len(fx.calls) != 1 || fx.calls[0] != "o/r#5 by u: r" {
		t.Fatalf("issue task must be released through the seam, got %v", fx.calls)
	}

	// An API error is logged, not fatal: the verdict is already booked idle.
	fx.err = errors.New("boom")
	hub.releaseToolingBlockedIssue(&WSTaskAssign{Kind: "issue", Repo: "o/r", Number: 6}, "u", "r")
	if len(fx.calls) != 2 {
		t.Fatalf("release must still be attempted when the forge errors, got %v", fx.calls)
	}
}

// TestBlockedVerdictToolingFailure_WireShape drives the real task_complete
// handler with the exact completion the relay sent for #11776 and checks the
// hub booked an idle completion (no blocked ledger row, short cooldown),
// released the label through the seam, and that the issue is offered again
// once its short cooldown lapses.
func TestBlockedVerdictToolingFailure_WireShape(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	body := `{"github_username":"mrbobbytables"}`
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var reg map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil {
		t.Fatalf("register response: %v", err)
	}

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: reg["registration_token"], CLIBackend: "copilot"})
	readMsg(t, conn) // auth_ok

	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{{
			Name: "hive",
			Full: "hivecommons/hive",
			ActionableIssues: []any{
				noWorkIssue(11776, "[v6] Re-running kubectl apply -k wipes the keys in hive-secrets", time.Now().Add(-24*time.Hour)),
			},
		}},
	}
	s.statusMu.Unlock()

	hub := s.contributeHub
	fx := newToolingReleaseFixture()
	hub.toolingBlockedReleaser = fx.release

	conn.WriteJSON(WSMessage{Type: "ready", Seq: 2})
	assign := readMsg(t, conn)
	if assign.Type != "task_assign" || assign.Number != 11776 {
		t.Fatalf("expected task_assign for #11776, got %+v", assign)
	}
	conn.WriteJSON(WSMessage{
		Type: "task_complete", TaskID: assign.TaskID, Result: "completed",
		CompletionSignal: completionSignalVerdict,
		Verdict:          "no_work_needed", VerdictBlocked: true,
		VerdictReason: toolingBlockedReason,
	})
	// The reason says the push to the contributor's fork was rejected, so the
	// hub also holds the repository back from this contributor and says so
	// (contribute_repo_push_hold.go).
	if notice := readMsg(t, conn); notice.Type != "notice" || !strings.Contains(notice.Message, assign.Repo) {
		t.Fatalf("a fork push failure must be answered with the push hold notice, got %+v", notice)
	}
	// The booking is synchronous in the read loop; the reply to a later
	// `ready` is the happens-before edge (see TestBlockedVerdict_WireShape).
	conn.WriteJSON(WSMessage{Type: "ready", Seq: 3})
	next := readMsg(t, conn)
	if next.Type != "task_unavailable" {
		t.Fatalf("the issue is inside its short cooldown right after completion, got %+v", next)
	}

	select {
	case <-fx.released:
	case <-time.After(5 * time.Second):
		t.Fatal("the hub must release the blocked label through the seam")
	}
	fx.mu.Lock()
	calls := append([]string(nil), fx.calls...)
	fx.mu.Unlock()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "hivecommons/hive#11776 by mrbobbytables: ") {
		t.Fatalf("release must target the completed issue for the reporting contributor, got %v", calls)
	}

	key := noPRKey("hivecommons/hive", 11776)
	hub.completedMu.Lock()
	_, blockedRow := hub.noWorkVerdicts[key]
	hub.completedMu.Unlock()
	if blockedRow {
		t.Fatal("a tooling-failure verdict must not leave a blocked/no-work ledger row")
	}
	// The report booked a push hold, so the issue is released rather than
	// completed: the ten-minute release cooldown, no completion cooldown and
	// no step toward quarantine (contribute_repo_push_hold.go).
	if hub.isTaskInCooldown("hivecommons/hive", 11776) {
		t.Fatalf("a report that books a push hold must release the issue, not book the completion cooldown (%v)", hub.cooldownExpiryKey(key))
	}
	if !hub.isTaskInFailureCooldown("hivecommons/hive", 11776) {
		t.Fatal("the released issue must carry the ten-minute release cooldown")
	}
	if n := hub.recentFailureCount("hivecommons/hive", 11776); n != 0 {
		t.Fatalf("a release must not count toward the issue's quarantine, got %d", n)
	}

	// Once that short cooldown lapses the issue is offered again — the whole
	// point: another contributor with working tooling can take it. The
	// contributor whose push failed is not handed the repository back while
	// their push hold stands.
	ageReleaseCooldown(hub, "hivecommons/hive", 11776)
	conn.WriteJSON(WSMessage{Type: "ready", Seq: 4})
	if same := readMsg(t, conn); same.Type != "task_unavailable" || same.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("the contributor who could not push must not be handed the repository again, got %+v", same)
	}
	other := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "working-tooling", ContributorID: "c-working-tooling", TrustTier: "newcomer"},
		lastPong: time.Now(),
	}
	again := hub.selectTask(other)
	if again == nil || again.Type != "task_assign" || again.Number != 11776 {
		t.Fatalf("issue must be re-offered to another contributor after the short cooldown, got %+v", again)
	}
}

// TestBlockedVerdictToolingFailure_GenuineBlockedUntouched: the control — a
// real external-dependency reason over the same wire still books blocked and
// never reaches the release seam.
func TestBlockedVerdictToolingFailure_GenuineBlockedUntouched(t *testing.T) {
	hub, _ := covK2Hub(t)
	fx := newToolingReleaseFixture()
	hub.toolingBlockedReleaser = fx.release

	verdict := normalizeCompletionVerdict("no_work_needed", true, false, "")
	if v, ok := reclassifyToolingBlockedVerdict(verdict, blockedReason, ""); ok || v != completionVerdictBlocked {
		t.Fatalf("genuine blocked must survive reclassification, got (%q, %v)", v, ok)
	}
	if len(fx.calls) != 0 {
		t.Fatalf("no release may happen for a genuine blocked verdict, got %v", fx.calls)
	}
}

// A human-applied `blocked` must survive a tooling-failure verdict; only the
// label the hive applied itself is released.
func TestReleaseToolingBlockedLabel_OnlyHiveAppliedLabel(t *testing.T) {
	cases := []struct {
		name       string
		timeline   string
		wantDelete bool
	}{
		{"hive bot applied", `[{"event":"labeled","created_at":"2026-10-20T10:00:00Z","label":{"name":"blocked"},"actor":{"login":"hive-app[bot]","type":"Bot"}}]`, true},
		{"human applied", `[{"event":"labeled","created_at":"2026-10-20T10:00:00Z","label":{"name":"blocked"},"actor":{"login":"maintainer","type":"User"}}]`, false},
		{"human re-applied after bot", `[{"event":"labeled","created_at":"2026-10-20T10:00:00Z","label":{"name":"blocked"},"actor":{"login":"hive-app[bot]","type":"Bot"}},{"event":"labeled","created_at":"2026-10-20T11:00:00Z","label":{"name":"blocked"},"actor":{"login":"maintainer","type":"User"}}]`, false},
		{"no labeled event", `[]`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var calls []string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				mu.Lock()
				calls = append(calls, r.Method+" "+r.URL.Path)
				mu.Unlock()
				switch {
				case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/5/timeline":
					_, _ = fmt.Fprint(w, tc.timeline)
				case r.Method == "GET":
					_, _ = fmt.Fprint(w, `[]`)
				default:
					_, _ = fmt.Fprint(w, `{}`)
				}
			}))
			defer ts.Close()

			hub, s := covK2Hub(t)
			client := ghpkg.NewClientForTest(ts.URL, "o", []string{"r"}, covBLogger())
			client.SetAppBotLogin("hive-app[bot]")
			s.deps.GHClient = client

			if err := hub.releaseToolingBlockedLabel(context.Background(), "o/r", 5, "u", "r"); err != nil {
				t.Fatalf("release: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			deleted := false
			for _, c := range calls {
				if strings.HasPrefix(c, "DELETE ") || strings.HasPrefix(c, "POST ") {
					deleted = true
				}
			}
			if deleted != tc.wantDelete {
				t.Fatalf("mutating calls = %v, want label removal %v", calls, tc.wantDelete)
			}
		})
	}
}

// hivecommons/hive#29179, rule 3: a blocked report that names nothing the hive
// can check is refused. Booked as blocked it parked an issue behind an
// owner-action marker nothing can lift; the hub books it idle and lifts the
// label a relay older than the relay-side refusal applied.
func TestBlockedVerdictNothingCheckable_Classifier(t *testing.T) {
	nothing := []string{
		"cannot proceed: the module structure is too tangled to follow",
		"too complex for one turn",
		"out of scope for this repository",
		"I could not figure out how the pieces fit together",
		"this is broken",
	}
	for _, reason := range nothing {
		if !isBlockedVerdictNothingCheckable(reason) {
			t.Errorf("reason must classify as nothing checkable: %q", reason)
		}
		if v, ok := reclassifyToolingBlockedVerdict(completionVerdictBlocked, reason, ""); !ok || v != completionVerdictIdle {
			t.Errorf("blocked + nothing-checkable reason must demote to idle, got (%q, %v) for %q", v, ok, reason)
		}
		if got := blockedReleaseMarker(reason); got != nothingCheckableBlockedReleaseMarker {
			t.Errorf("marker for %q = %q", reason, got)
		}
	}
	named := []string{
		blockedReason,
		"waiting on the first outside usage report",
		"depends on hivecommons/hub#42 landing first",
		"#12 must merge first",
		"needs foo/bar settings change",
		"grant the app contents:write on foo/bar",
		"a maintainer must approve the OWNERS change",
		"blocked until 2027-06-15",
		"re-triage after the release at the end of the month",
		"CI is red on the base branch",
		"please re-run the failed CI jobs",
		"waiting on an external vendor to renew the certificate",
		// A hive-step ask names a step the hive's blocked sweep takes itself
		// (hivecommons/hive#27719): checkable, so not refused — the JS copy's
		// isHiveStepBlockedReason, here as blocker.HiveStepFor. Without the
		// check, "please update the branch with its base" matches no
		// checkable regex and the hub would refuse a report the relay kept.
		"please update the branch with its base",
		"<!-- hive:request step=redispatch -->",
	}
	for _, reason := range named {
		if isBlockedVerdictNothingCheckable(reason) {
			t.Errorf("a reason that names something must NOT be refused: %q", reason)
		}
		if v, ok := reclassifyToolingBlockedVerdict(completionVerdictBlocked, reason, ""); ok || v != completionVerdictBlocked {
			t.Errorf("blocked + named reason must pass through, got (%q, %v) for %q", v, ok, reason)
		}
	}
	// A tooling-failure reason names checkable things (a push, a token, a
	// fork), so the nothing-checkable ground does not refuse it — but
	// reclassify still demotes it on the tooling ground (hivecommons/hive
	// #11775), which is a demotion, not a refusal.
	if isBlockedVerdictNothingCheckable(toolingBlockedReason) {
		t.Errorf("a tooling-failure reason names something checkable: %q", toolingBlockedReason)
	}
	if v, ok := reclassifyToolingBlockedVerdict(completionVerdictBlocked, toolingBlockedReason, ""); !ok || v != completionVerdictIdle {
		t.Errorf("blocked + tooling-failure reason must demote on the tooling ground, got (%q, %v)", v, ok)
	}
	// A tooling reason whose vocabulary matches NO checkable regex ("HTTP
	// 403") is still the tooling ground, never the nothing-checkable one: the
	// release marker and comment must not mislabel a push refusal as a report
	// that named nothing (the relay's detectHiveVerdicts guards
	// nothingCheckable with !toolingFailure the same way).
	if got := blockedReleaseMarker("HTTP 403"); got != toolingBlockedReleaseMarker {
		t.Errorf("marker for a tooling reason that matches no checkable regex = %q, want the tooling marker", got)
	}
	if body := toolingBlockedReleaseComment("mrbobbytables", "HTTP 403"); !strings.HasPrefix(body, toolingBlockedReleaseMarker) || !strings.Contains(body, "contributor's own tooling") {
		t.Errorf("release comment for a tooling reason that matches no checkable regex must keep the tooling wording, got %q", body)
	}
	// A report that carries a pull request beside it names that pull request
	// (hivecommons/hive#27874, #27909): the refusal does not fire, and the
	// hub's beside-PR booking decides what the report becomes.
	for _, reason := range nothing {
		if v, ok := reclassifyToolingBlockedVerdict(completionVerdictBlocked, reason, "https://github.com/myorg/repo1/pull/77"); ok || v != completionVerdictBlocked {
			t.Errorf("blocked + nothing-checkable reason beside a pull request must pass through, got (%q, %v) for %q", v, ok, reason)
		}
	}
	// Empty is the reasonless ground, which keeps its own marker and note.
	if isBlockedVerdictNothingCheckable("") {
		t.Error("empty reason belongs to isBlockedVerdictReasonless, not the nothing-checkable ground")
	}
}

func TestBlockedVerdictNothingCheckable_ReleaseComment(t *testing.T) {
	body := toolingBlockedReleaseComment("mrbobbytables", "cannot proceed: too tangled")
	if !strings.HasPrefix(body, nothingCheckableBlockedReleaseMarker) {
		t.Fatalf("release comment must start with the nothing-checkable marker, got %q", body)
	}
	if !strings.Contains(body, "@mrbobbytables") || !strings.Contains(body, "`"+blockedWorkflowLabel+"`") {
		t.Fatalf("release comment must name the reporter and the label: %q", body)
	}
	if !strings.Contains(body, "names nothing the hive can check") || !strings.Contains(body, "stays actionable") {
		t.Fatalf("release comment must say the report was refused and the issue stays actionable: %q", body)
	}
	if !strings.Contains(body, "cannot proceed") {
		t.Fatalf("release comment must carry the reported reason: %q", body)
	}
	anon := toolingBlockedReleaseComment("", "too complex")
	if strings.Contains(anon, "@") {
		t.Fatalf("anonymous comment must omit the handle: %q", anon)
	}
}
