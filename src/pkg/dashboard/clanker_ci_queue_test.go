package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// CI Clanker lane tests (clankerLaneCIQueue). Each test drives the real
// registered HTTP surface through s.mux, so the pre-existing gate, the claim
// store and the snapshot reader are all exercised together.

func ciQueueRedPR(number int, created time.Time) ghpkg.PullRequest {
	repo := "myorg/repo1"
	return ghpkg.PullRequest{
		Repo:               repo,
		Number:             number,
		HeadSHA:            "head" + strconv.Itoa(number),
		Title:              "fix build " + strconv.Itoa(number),
		Author:             "bob",
		URL:                "https://github.com/" + repo + "/pull/" + strconv.Itoa(number),
		CIStatus:           clankerCIPRStatusFailure,
		FailingChecks:      []string{"build", "unit"},
		FailingCheckRunIDs: []int64{1000 + int64(number)},
		CreatedAt:          created,
	}
}

// ciQueueGreenPR is the same PR after its checks pass: CIStatus success, no
// failing checks. It must leave the lane entirely.
func ciQueueGreenPR(number int, created time.Time) ghpkg.PullRequest {
	pr := ciQueueRedPR(number, created)
	pr.CIStatus = clankerCIPRStatusSuccess
	pr.FailingChecks = nil
	pr.FailingCheckRunIDs = nil
	return pr
}

func ciQueueActionable(prs ...ghpkg.PullRequest) *ghpkg.ActionableResult {
	return &ghpkg.ActionableResult{PRs: ghpkg.PRResult{Items: prs}}
}

// ciQueueTestServer builds a server whose ci-maintainer role is enabled and
// granted to alice (trusted), with the given PRs in the actionable snapshot.
func ciQueueTestServer(t *testing.T, prs ...ghpkg.PullRequest) *Server {
	t.Helper()
	s := localClankerTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["ci-maintainer"] = config.AgentConfig{Role: "ci-maintainer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"ci-maintainer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "ci-maintainer"}}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted",
	})
	s.deps.Scheduler = metricsSchedulerStub{actionable: ciQueueActionable(prs...)}
	// The lane reads the fix dispatcher's record; point it at an empty temp
	// file so a developer's real hive state never leaks into the test.
	t.Cleanup(review.SetDispatchStatePathForTest(filepath.Join(t.TempDir(), "review-dispatch-state.json")))
	return s
}

// ciQueueWriteDispatch records the hive fix dispatcher's state the lane reads.
func ciQueueWriteDispatch(t *testing.T, state review.DispatchState) {
	t.Helper()
	if err := review.WriteDispatchState(review.ReviewDispatchStatePath, state); err != nil {
		t.Fatalf("write dispatch state: %v", err)
	}
}

func ciQueueList(t *testing.T, s *Server, user string) clankerRoleWorkResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=ci-maintainer", user)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	return resp
}

// TestCIQueueDefaultDeny pins that the new lane sits behind the SAME gate as
// every other lane: no identity, no profile, and a listed role without a grant
// each get nothing.
func TestCIQueueDefaultDeny(t *testing.T) {
	s := ciQueueTestServer(t, ciQueueRedPR(1, time.Now().Add(-time.Hour)))

	// Anonymous.
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=ci-maintainer", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", rec.Code)
	}
	// Known identity with no profile.
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=ci-maintainer", "mallory"); rec.Code != http.StatusForbidden {
		t.Fatalf("no profile = %d, want 403", rec.Code)
	}
	// Trusted identity, role listed, but no grant for this login.
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "carol", ContributorID: "c-carol", TrustTier: "trusted",
	})
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=ci-maintainer", "carol"); rec.Code != http.StatusForbidden {
		t.Fatalf("ungranted = %d, want 403", rec.Code)
	}
	// And an ungranted caller cannot claim an item either.
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "carol",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 1}); rec.Code != http.StatusForbidden {
		t.Fatalf("ungranted claim = %d, want 403", rec.Code)
	}
	// Granting alice does not leak work to anyone else.
	resp := ciQueueList(t, s, "alice")
	if resp.Lane != clankerLaneCIQueue || len(resp.Items) != 1 {
		t.Fatalf("granted lane = %+v", resp)
	}
}

// TestCIQueueItemShape pins the detail a CI Clanker receives: the PR identity,
// the head it must branch from, the failing check names, a run id and a log
// link, the author, and unclaimed status.
func TestCIQueueItemShape(t *testing.T) {
	created := time.Now().Add(-2 * time.Hour)
	s := ciQueueTestServer(t, ciQueueRedPR(7, created))

	resp := ciQueueList(t, s, "alice")
	if resp.Lane != clankerLaneCIQueue || resp.Total != 1 || len(resp.Items) != 1 {
		t.Fatalf("lane = %+v, want one ci_queue item", resp)
	}
	it := resp.Items[0]
	if it.Repo != "myorg/repo1" || it.Number != 7 {
		t.Fatalf("identity = %s#%d", it.Repo, it.Number)
	}
	if it.HeadSHA != "head7" {
		t.Fatalf("head_sha = %q, want head7", it.HeadSHA)
	}
	if len(it.FailingChecks) != 2 || it.FailingChecks[0] != "build" || it.FailingChecks[1] != "unit" {
		t.Fatalf("failing_checks = %v", it.FailingChecks)
	}
	if len(it.FailingCheckRunIDs) != 1 || it.FailingCheckRunIDs[0] != 1007 {
		t.Fatalf("failing_check_run_ids = %v", it.FailingCheckRunIDs)
	}
	if it.ChecksURL != "https://github.com/myorg/repo1/commit/head7/checks" {
		t.Fatalf("checks_url = %q", it.ChecksURL)
	}
	if it.Author != "bob" || it.CIState != ghpkg.ReviewQueueCIRed {
		t.Fatalf("author=%q ci_state=%q", it.Author, it.CIState)
	}
	if it.ClaimedBy != "" || it.ClaimKey == "" {
		t.Fatalf("fresh item should be unclaimed with a key: %+v", it)
	}
	if resp.SnapshotStale {
		t.Fatalf("a snapshot with no stale markers must not read stale: %+v", resp.clankerLaneSnapshotMeta)
	}
}

// TestCIQueueChecksURLFollowsForge pins that checks_url is built on the PR's
// own forge host: a PR on another forge must not be linked to a same-named
// repository on github.com, and GitHub's /checks path is used only there.
func TestCIQueueChecksURLFollowsForge(t *testing.T) {
	now := time.Now()
	forge := ciQueueRedPR(2, now.Add(-time.Hour))
	forge.URL = "https://codeberg.org/myorg/repo1/pulls/2"
	s := ciQueueTestServer(t, ciQueueRedPR(1, now.Add(-2*time.Hour)), forge)

	resp := ciQueueList(t, s, "alice")
	if len(resp.Items) != 2 {
		t.Fatalf("items = %+v, want two", resp.Items)
	}
	if got := resp.Items[0].ChecksURL; got != "https://codeberg.org/myorg/repo1/pulls/2" {
		t.Fatalf("forge checks_url = %q, want the PR's own page", got)
	}
	if got := resp.Items[1].ChecksURL; got != "https://github.com/myorg/repo1/commit/head1/checks" {
		t.Fatalf("github checks_url = %q", got)
	}
	if got := clankerCIChecksURL("myorg/repo1", "", "https://github.com/myorg/repo1/pull/9", 9); got != "https://github.com/myorg/repo1/pull/9/checks" {
		t.Fatalf("no-head github checks_url = %q", got)
	}
}

// TestCIQueueSnapshotStalenessSignalled pins that a page built from a
// last-good or restored snapshot says so, so a worker knows to re-check the
// head on the forge instead of reading a possibly-green PR as red.
func TestCIQueueSnapshotStalenessSignalled(t *testing.T) {
	now := time.Now()
	s := ciQueueTestServer(t, ciQueueRedPR(1, now.Add(-time.Hour)))
	generated := now.Add(-10 * time.Minute)
	staleSince := now.Add(-time.Hour)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: generated,
		StaleRepos:  []string{"myorg/repo1"},
		StaleSince:  staleSince,
		PRs:         ghpkg.PRResult{Items: []ghpkg.PullRequest{ciQueueRedPR(1, now.Add(-time.Hour))}},
	}}
	resp := ciQueueList(t, s, "alice")
	if !resp.SnapshotStale || !resp.SnapshotGeneratedAt.Equal(generated) || !resp.SnapshotStaleSince.Equal(staleSince) {
		t.Fatalf("stale snapshot not signalled: %+v", resp.clankerLaneSnapshotMeta)
	}
	if len(resp.SnapshotStaleRepos) != 1 || resp.SnapshotStaleRepos[0] != "myorg/repo1" {
		t.Fatalf("snapshot_stale_repos = %v", resp.SnapshotStaleRepos)
	}

	restored := now.Add(-time.Minute)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: generated,
		RestoredAt:  restored,
		PRs:         ghpkg.PRResult{Items: []ghpkg.PullRequest{ciQueueRedPR(1, now.Add(-time.Hour))}},
	}}
	resp = ciQueueList(t, s, "alice")
	if !resp.SnapshotStale || !resp.SnapshotRestoredAt.Equal(restored) {
		t.Fatalf("restored snapshot not signalled: %+v", resp.clankerLaneSnapshotMeta)
	}
}

// TestCIQueueNewestFirstAndGreenDisappears pins the ordering and the core
// lifecycle property: once a PR's checks go green it is no longer offered.
func TestCIQueueNewestFirstAndGreenDisappears(t *testing.T) {
	now := time.Now()
	s := ciQueueTestServer(t,
		ciQueueRedPR(1, now.Add(-3*time.Hour)),
		ciQueueRedPR(2, now.Add(-1*time.Hour)),
		ciQueueGreenPR(3, now.Add(-30*time.Minute)),
	)

	resp := ciQueueList(t, s, "alice")
	if resp.Total != 2 || len(resp.Items) != 2 {
		t.Fatalf("items = %+v, want the two red PRs only", resp.Items)
	}
	if resp.Items[0].Number != 2 || resp.Items[1].Number != 1 {
		t.Fatalf("order = %d,%d, want newest (#2) first", resp.Items[0].Number, resp.Items[1].Number)
	}

	// #2 goes green; only #1 remains.
	s.deps.Scheduler = metricsSchedulerStub{actionable: ciQueueActionable(
		ciQueueRedPR(1, now.Add(-3*time.Hour)),
		ciQueueGreenPR(2, now.Add(-1*time.Hour)),
	)}
	resp = ciQueueList(t, s, "alice")
	if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].Number != 1 {
		t.Fatalf("after green = %+v, want only #1", resp.Items)
	}
}

// TestCIQueueUnstableIsOffered pins that a PR whose only failing checks are
// non-required is still CI work, labelled "unstable" rather than "red".
func TestCIQueueUnstableIsOffered(t *testing.T) {
	pr := ciQueueRedPR(4, time.Now().Add(-time.Hour))
	// Required set known, fully reported, and none of it failing: the failure
	// is an advisory job, so GitHub reports the PR unstable, not blocked.
	pr.Protection = &ghpkg.ProtectionFacts{
		RequiredChecksKnown:       true,
		RequiredChecksAllReported: true,
	}
	s := ciQueueTestServer(t, pr)

	resp := ciQueueList(t, s, "alice")
	if len(resp.Items) != 1 || resp.Items[0].CIState != clankerCIQueueUnstable {
		t.Fatalf("unstable PR = %+v, want one item labelled %q", resp.Items, clankerCIQueueUnstable)
	}
}

// TestCIQueueClaimExclusivity pins atomic claim semantics on the CI lane:
// one holder, another worker refused by name, and release frees the item.
func TestCIQueueClaimExclusivity(t *testing.T) {
	s := ciQueueTestServer(t, ciQueueRedPR(1, time.Now().Add(-time.Hour)))
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted",
	})
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "bob", Role: "ci-maintainer"})

	claim := func(user string) *httptest.ResponseRecorder {
		return roleWorkPost(t, s, "/api/contribute/role-work/claim", user,
			map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 1})
	}
	if rec := claim("alice"); rec.Code != http.StatusOK {
		t.Fatalf("alice claim = %d %s", rec.Code, rec.Body.String())
	}
	// The listing marks it held, not silently free.
	resp := ciQueueList(t, s, "bob")
	if len(resp.Items) != 1 || resp.Items[0].ClaimedBy != "alice" || resp.Items[0].ClaimExpiresAt.IsZero() {
		t.Fatalf("held item not marked: %+v", resp.Items)
	}
	// A second worker is refused by name.
	if rec := claim("bob"); rec.Code != http.StatusConflict {
		t.Fatalf("bob claim = %d %s, want 409 naming alice", rec.Code, rec.Body.String())
	} else if !strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("refusal does not name the holder: %s", rec.Body.String())
	}
	// The holder can renew and release; release frees it for bob.
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/renew", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 1}); rec.Code != http.StatusOK {
		t.Fatalf("renew = %d %s", rec.Code, rec.Body.String())
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 1}); rec.Code != http.StatusOK {
		t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
	}
	if rec := claim("bob"); rec.Code != http.StatusOK {
		t.Fatalf("bob after release = %d %s", rec.Code, rec.Body.String())
	}
}

// TestCIQueueRedToGreenRaceRefused pins the race the task names: a PR listed
// while red, which turns green before the claim, is refused rather than handed
// out. The claim-time re-read is what makes this hold.
func TestCIQueueRedToGreenRaceRefused(t *testing.T) {
	s := ciQueueTestServer(t, ciQueueRedPR(1, time.Now().Add(-time.Hour)))

	// Listed while red.
	if resp := ciQueueList(t, s, "alice"); len(resp.Items) != 1 {
		t.Fatalf("precondition: want one listed item, got %+v", resp.Items)
	}
	// Checks go green between listing and claim.
	s.deps.Scheduler = metricsSchedulerStub{actionable: ciQueueActionable(
		ciQueueGreenPR(1, time.Now().Add(-time.Hour)),
	)}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 1})
	if rec.Code != http.StatusConflict {
		t.Fatalf("green-before-claim = %d %s, want 409 refusal", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	if body["status"] != "not_in_lane" {
		t.Fatalf("refusal status = %v, want not_in_lane", body["status"])
	}
	if reason, has := body["withheld_reason"]; has {
		t.Fatalf("a PR that left the lane is refused with withheld_reason %v, want none", reason)
	}
	// No claim was recorded: the item is green and absent, so nothing is held.
	if _, held := s.clankerLaneClaims().liveClaim("ci-maintainer", "myorg/repo1", 1); held {
		t.Fatal("a claim was recorded for a PR that had already gone green")
	}
}

// TestCIQueueTriagedRedExcluded pins, one case per predicate, that a red the
// hive has already decided cannot be fixed by a push is not handed out: still
// running, triaged external, triaged transient, deferred to a shared-ci
// incident, or red only because the base branch is. Each would otherwise
// spend a worker's session on a PR where no commit can help.
func TestCIQueueTriagedRedExcluded(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ghpkg.PullRequest)
		want   string
	}{
		{"checks still running", func(pr *ghpkg.PullRequest) { pr.CIChecksRunning = true }, clankerCIExcludedChecksRunning},
		{"external ci", func(pr *ghpkg.PullRequest) { pr.ExternalCIDeferred = true }, clankerCIExcludedExternal},
		{"transient ci", func(pr *ghpkg.PullRequest) { pr.TransientCITriaged = true }, clankerCIExcludedTransient},
		{"shared ci incident", func(pr *ghpkg.PullRequest) { pr.SharedCIIncident = 42 }, clankerCIExcludedSharedIncident},
		{"base branch red", func(pr *ghpkg.PullRequest) { pr.BaseRedChecks = []string{"build", "unit"} }, clankerCIExcludedBaseRed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			excluded := ciQueueRedPR(2, now.Add(-time.Hour))
			tc.mutate(&excluded)
			if got := clankerCIQueueExclusion(excluded); got != tc.want {
				t.Fatalf("exclusion = %q, want %q", got, tc.want)
			}
			s := ciQueueTestServer(t, ciQueueRedPR(1, now.Add(-2*time.Hour)), excluded)
			resp := ciQueueList(t, s, "alice")
			if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].Number != 1 {
				t.Fatalf("items = %+v, want only the plain red #1", resp.Items)
			}
			// The claim-time re-read refuses it too.
			rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
				map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 2})
			if rec.Code != http.StatusConflict {
				t.Fatalf("claim of excluded PR = %d %s, want 409", rec.Code, rec.Body.String())
			}
		})
	}
	// A base-red reading only partly covering the failures is still this
	// PR's red and stays on the lane.
	partial := ciQueueRedPR(3, time.Now())
	partial.BaseRedChecks = []string{"build"}
	if got := clankerCIQueueExclusion(partial); got != "" {
		t.Fatalf("partial base red excluded as %q, want offered", got)
	}
}

// TestCIQueueHiveFixerActiveSkipped pins that a PR the hive's own fix
// dispatcher holds a pending fix on is neither listed nor claimable: the claim
// store keeps two Clankers apart, but only the lane can keep a Clanker and the
// hive fixer from pushing competing fixes to one branch.
func TestCIQueueHiveFixerActiveSkipped(t *testing.T) {
	now := time.Now()
	s := ciQueueTestServer(t, ciQueueRedPR(1, now.Add(-2*time.Hour)), ciQueueRedPR(2, now.Add(-time.Hour)))
	if resp := ciQueueList(t, s, "alice"); resp.Total != 2 {
		t.Fatalf("precondition: want both PRs listed, got %+v", resp.Items)
	}
	ciQueueWriteDispatch(t, review.DispatchState{Fixes: []review.PendingFix{{
		Repo: "myorg/repo1", Number: 2, HeadSHA: "head2", Agent: "fixer-1", Attempts: 1, Dispatched: now,
	}}})
	resp := ciQueueList(t, s, "alice")
	if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].Number != 1 {
		t.Fatalf("items = %+v, want #2 withheld while the hive fixer is on it", resp.Items)
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 2})
	if rec.Code != http.StatusConflict {
		t.Fatalf("claim with hive fixer active = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if _, held := s.clankerLaneClaims().liveClaim("ci-maintainer", "myorg/repo1", 2); held {
		t.Fatal("a claim was recorded on a PR the hive fixer holds")
	}
	// A pending fix on an OLDER head does not withhold the current one: the
	// hive's fix is for a head that no longer exists.
	ciQueueWriteDispatch(t, review.DispatchState{Fixes: []review.PendingFix{{
		Repo: "myorg/repo1", Number: 2, HeadSHA: "stale-head", Agent: "fixer-1", Attempts: 1, Dispatched: now,
	}}})
	if resp := ciQueueList(t, s, "alice"); resp.Total != 2 {
		t.Fatalf("stale-head fix withheld the PR: %+v", resp.Items)
	}
}

// TestCIQueueFixerQueueStatusCarried pins that an item the hive has queued its
// own fix for, but not yet kicked, is still offered and says so, the way the
// review queue reports fixer_queue_position.
func TestCIQueueFixerQueueStatusCarried(t *testing.T) {
	now := time.Now()
	s := ciQueueTestServer(t, ciQueueRedPR(1, now.Add(-2*time.Hour)), ciQueueRedPR(2, now.Add(-time.Hour)))
	s.deps.Governor.RecordFixKickDeferred("myorg/repo1#1", now.Add(-time.Minute))
	s.deps.Governor.RecordFixKickDeferred("myorg/repo1#2", now)

	resp := ciQueueList(t, s, "alice")
	if len(resp.Items) != 2 {
		t.Fatalf("items = %+v, want both offered", resp.Items)
	}
	byNumber := map[int]clankerRoleWorkItem{}
	for _, it := range resp.Items {
		byNumber[it.Number] = it
	}
	if byNumber[1].FixerQueuePosition != 1 || byNumber[1].FixerQueueAhead == nil || *byNumber[1].FixerQueueAhead != 0 {
		t.Fatalf("#1 fixer queue = %+v, want position 1 with none ahead", byNumber[1].FixerQueueStatus)
	}
	if byNumber[2].FixerQueuePosition != 2 || byNumber[2].FixerQueueAhead == nil || *byNumber[2].FixerQueueAhead != 1 {
		t.Fatalf("#2 fixer queue = %+v, want position 2 with one ahead", byNumber[2].FixerQueueStatus)
	}
}

// TestCIQueueHeldPRsOffered pins that the HIVE'S OWN red PR on the snapshot's
// held list is on the lane and marked held: the hold removed it from Items
// before CI was enriched, but Held keeps the full PR so its red can still be
// repaired (hivecommons/hive#7438). A held PR a person opened is the person's
// and stays off the lane (hivecommons/hive#29094), so the offered held PR here
// is App-authored.
func TestCIQueueHeldPRsOffered(t *testing.T) {
	now := time.Now()
	heldHive := ciQueueRedPR(2, now.Add(-time.Hour))
	heldHive.AppAuthored = true
	heldPerson := ciQueueRedPR(4, now.Add(-30*time.Minute))
	s := ciQueueTestServer(t, ciQueueRedPR(1, now.Add(-2*time.Hour)))
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{PRs: ghpkg.PRResult{
		Items: []ghpkg.PullRequest{ciQueueRedPR(1, now.Add(-2*time.Hour))},
		Held:  []ghpkg.PullRequest{heldHive, ciQueueGreenPR(3, now), heldPerson},
	}}}

	resp := ciQueueList(t, s, "alice")
	if resp.Total != 2 || len(resp.Items) != 2 {
		t.Fatalf("items = %+v, want the red item and the hive's red held PR", resp.Items)
	}
	if resp.Items[0].Number != 2 || !resp.Items[0].Held {
		t.Fatalf("newest = %+v, want held #2 marked held", resp.Items[0])
	}
	if resp.Items[1].Number != 1 || resp.Items[1].Held {
		t.Fatalf("second = %+v, want unheld #1", resp.Items[1])
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 2})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim of held PR = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

// TestCIQueueSettledItemHiddenUntilHeadMoves pins that a PR a worker released
// after a push is not advertised while the claim handler would refuse it, and
// that a moved head clears the settlement so the re-red PR is offered again.
func TestCIQueueSettledItemHiddenUntilHeadMoves(t *testing.T) {
	now := time.Now()
	s := ciQueueTestServer(t,
		ciQueueRedPR(1, now.Add(-2*time.Hour)),
		ciQueueRedPR(2, now.Add(-1*time.Hour)),
	)
	claims := s.clankerLaneClaims()
	if _, status, _ := claims.Claim("ci-maintainer", "myorg/repo1", 1, string(clankerLaneCIQueue), "alice"); status != "claimed" {
		t.Fatalf("claim status = %q", status)
	}
	if status, _, settled := claims.ReleaseWithOutcome("ci-maintainer", "myorg/repo1", 1, "alice",
		"pushed", clankerLaneReleaseHeadPushed, "head1"); status != "released" || !settled {
		t.Fatalf("release = %q settled=%v", status, settled)
	}

	resp := ciQueueList(t, s, "alice")
	if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].Number != 2 {
		t.Fatalf("settled #1 still listed: total=%d items=%+v", resp.Total, resp.Items)
	}

	// The PR goes red again on a new head: the settlement clears.
	moved := ciQueueRedPR(1, now.Add(-2*time.Hour))
	moved.HeadSHA = "head1-new"
	s.deps.Scheduler = metricsSchedulerStub{actionable: ciQueueActionable(moved, ciQueueRedPR(2, now.Add(-1*time.Hour)))}
	resp = ciQueueList(t, s, "alice")
	if resp.Total != 2 || len(resp.Items) != 2 {
		t.Fatalf("moved head not offered again: total=%d items=%+v", resp.Total, resp.Items)
	}
}

// TestCIQueueNoWorkOutcomeWithheld pins that a CI worker's nothing-to-push
// report is honoured on the CI lane itself: the head is withheld from the
// listing (named, with the worker's own reason) and a claim of it is refused,
// so a grantee without push rights is not handed the same red pull request
// every cycle — the gap this lane's role doc used to carry, now closed by the
// lane worker's release carrying the head it was handed
// (hivecommons/hive#26319 step 3).
func TestCIQueueNoWorkOutcomeWithheld(t *testing.T) {
	s := ciQueueTestServer(t,
		ciQueueRedPR(1, time.Now().Add(-2*time.Hour)),
		ciQueueRedPR(2, time.Now().Add(-1*time.Hour)),
	)

	// Alice claims #1 and reports she cannot push to its head, naming the
	// head she was handed exactly as the lane worker's release does.
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 1}); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 1,
			"outcome": "not_writable", "reason": "this identity cannot push to the protected head", "head_sha": "head1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode release: %v", err)
	}
	noWork, ok := body["no_work"].(map[string]any)
	if !ok || noWork["withheld"] != true {
		t.Fatalf("release answer does not report the head withheld: %v", body["no_work"])
	}

	// The listing names the withheld head instead of offering it again; #2,
	// never reported on, stays on offer.
	resp := ciQueueList(t, s, "alice")
	if len(resp.Items) != 1 || resp.Items[0].Number != 2 {
		t.Fatalf("the reported head is still on offer: items=%+v", resp.Items)
	}
	if len(resp.Withheld) != 1 || resp.Withheld[0].Number != 1 {
		t.Fatalf("the reported head is not named as withheld: %+v", resp.Withheld)
	}
	if resp.Withheld[0].Reason != withheldReasonPRNoWorkNeeded ||
		!strings.Contains(resp.Withheld[0].Detail, "this identity cannot push to the protected head") {
		t.Fatalf("the withheld row does not carry the worker's reason: %+v", resp.Withheld[0])
	}
	if resp.OfferableTotal != 1 || resp.LaneTotal != 2 || resp.Total != 2 {
		t.Fatalf("offerable=%d lane_total=%d total=%d, want 1/2/2", resp.OfferableTotal, resp.LaneTotal, resp.Total)
	}

	// A claim of the withheld head is refused: the listing names it, so the
	// claim must not hand it out.
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 1}); rec.Code != http.StatusConflict {
		t.Fatalf("claim on a withheld head = %d %s, want 409", rec.Code, rec.Body.String())
	} else {
		var refusal map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("decode refusal: %v", err)
		}
		if refusal["status"] != "not_in_lane" {
			t.Fatalf("refusal status = %v, want not_in_lane", refusal["status"])
		}
		// It says why with the code the listing's withheld row carries, not
		// that the checks may have gone green.
		if refusal["withheld_reason"] != withheldReasonPRNoWorkNeeded {
			t.Fatalf("refusal withheld_reason = %v, want %q", refusal["withheld_reason"], withheldReasonPRNoWorkNeeded)
		}
		if reason, _ := refusal["reason"].(string); !strings.Contains(reason, "withheld from the ci-maintainer lane") {
			t.Fatalf("refusal reason = %q, want it to say the item is withheld", reason)
		}
	}

	// A head that moves is offered again: the report was about head1, and
	// head1-new is new work.
	moved := ciQueueRedPR(1, time.Now().Add(-2*time.Hour))
	moved.HeadSHA = "head1-new"
	s.deps.Scheduler = metricsSchedulerStub{actionable: ciQueueActionable(
		moved, ciQueueRedPR(2, time.Now().Add(-1*time.Hour)),
	)}
	resp = ciQueueList(t, s, "alice")
	if len(resp.Items) != 2 {
		t.Fatalf("a moved head is not offered again: items=%+v", resp.Items)
	}
}

// ciQueueClaimRelease claims repo#number as alice and releases it with body's
// extra fields, returning the decoded release answer.
func ciQueueClaimRelease(t *testing.T, s *Server, number int, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": number}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", body); rec.Code != http.StatusOK {
		t.Fatalf("claim #%d = %d %s", number, rec.Code, rec.Body.String())
	}
	for k, v := range extra {
		body[k] = v
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("release #%d = %d %s", number, rec.Code, rec.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode release answer: %v (%s)", err, rec.Body.String())
	}
	return answer
}

// TestCIQueueNoWorkReleaseNeverSettles pins the other half of the CI turn
// contract: a release that reports a head without a push — no_work_needed
// here, and a superseded report the forge check refuses — must NOT settle the
// item. A settlement drops the row from the lane silently for the settle
// window; the nothing-to-push record is the mechanism that acts on these
// words, and it withholds the head NAMED, with the worker's reason
// (hivecommons/hive#27002 review: the release now carries head_sha on these
// outcomes to key the record, and that must not turn them into settlements).
func TestCIQueueNoWorkReleaseNeverSettles(t *testing.T) {
	s := ciQueueTestServer(t,
		ciQueueRedPR(1, time.Now().Add(-2*time.Hour)),
		ciQueueRedPR(2, time.Now().Add(-1*time.Hour)),
	)

	answer := ciQueueClaimRelease(t, s, 1, map[string]any{
		"outcome": "no_work_needed", "reason": "the failure is the base branch's own", "head_sha": "head1"})
	if answer["settled"] != false {
		t.Fatalf("a no_work_needed release settled the item: %v", answer["settled"])
	}
	noWork, ok := answer["no_work"].(map[string]any)
	if !ok || noWork["withheld"] != true {
		t.Fatalf("release answer does not report the head withheld: %v", answer["no_work"])
	}

	// The row is named as withheld — not silently dropped by a settlement —
	// and #2, never reported on, stays on offer.
	resp := ciQueueList(t, s, "alice")
	if len(resp.Items) != 1 || resp.Items[0].Number != 2 {
		t.Fatalf("the reported head is still on offer: items=%+v", resp.Items)
	}
	if len(resp.Withheld) != 1 || resp.Withheld[0].Number != 1 {
		t.Fatalf("the reported head is not named as withheld: %+v", resp.Withheld)
	}

	// A superseded report the forge check refuses leaves the pull request on
	// offer: it neither settles nor records anything.
	stubSupersededResolver(t, ghpkg.FixerSupersededClaim{}, fmt.Errorf("forge unreadable"))
	answer = ciQueueClaimRelease(t, s, 2, map[string]any{
		"outcome": "superseded", "superseded_by": "myorg/repo1#40", "head_sha": "head2"})
	if answer["settled"] != false {
		t.Fatalf("an unverified superseded release settled the item: %v", answer["settled"])
	}
	if noWork, ok := answer["no_work"].(map[string]any); !ok || noWork["withheld"] != false {
		t.Fatalf("a refused superseded report was recorded: %v", answer["no_work"])
	}
	resp = ciQueueList(t, s, "alice")
	if len(resp.Items) != 1 || resp.Items[0].Number != 2 {
		t.Fatalf("an unverified superseded report is not on offer: items=%+v", resp.Items)
	}
}

// TestCIQueueBlockedOutcomeWithheld pins the CI lane's `blocked` report: the
// worker's sentence names the item the head waits on, and the hive withholds
// the head with that sentence as the reason — the record the role doc's
// outcome table promises — until the head moves. Without it the same red pull
// would come back to the next worker every cycle (hivecommons/hive#27002
// review: the doc promised a recording the lane did not make).
func TestCIQueueBlockedOutcomeWithheld(t *testing.T) {
	s := ciQueueTestServer(t, ciQueueRedPR(3, time.Now().Add(-2*time.Hour)))

	answer := ciQueueClaimRelease(t, s, 3, map[string]any{
		"outcome": "blocked", "reason": "myorg/repo1#9 the runner image is broken upstream", "head_sha": "head3"})
	if answer["settled"] != false {
		t.Fatalf("a blocked release settled the item: %v", answer["settled"])
	}
	noWork, ok := answer["no_work"].(map[string]any)
	if !ok || noWork["withheld"] != true || noWork["outcome"] != "blocked" {
		t.Fatalf("release answer does not report the blocked head withheld: %v", answer["no_work"])
	}

	// The listing names the blocked head with the item it waits on.
	resp := ciQueueList(t, s, "alice")
	if len(resp.Items) != 0 {
		t.Fatalf("the blocked head is still on offer: items=%+v", resp.Items)
	}
	if len(resp.Withheld) != 1 || resp.Withheld[0].Number != 3 {
		t.Fatalf("the blocked head is not named as withheld: %+v", resp.Withheld)
	}
	if !strings.Contains(resp.Withheld[0].Detail, "myorg/repo1#9") || !strings.Contains(resp.Withheld[0].Detail, "blocked") {
		t.Fatalf("the withheld row does not name the blocker: %+v", resp.Withheld[0])
	}

	// A claim of the blocked head is refused, exactly as for any withheld row.
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 3}); rec.Code != http.StatusConflict {
		t.Fatalf("claim on a blocked head = %d %s, want 409", rec.Code, rec.Body.String())
	}

	// A head that moves is offered again: the block was reported on head3.
	moved := ciQueueRedPR(3, time.Now().Add(-2*time.Hour))
	moved.HeadSHA = "head3-new"
	s.deps.Scheduler = metricsSchedulerStub{actionable: ciQueueActionable(moved)}
	resp = ciQueueList(t, s, "alice")
	if len(resp.Items) != 1 || resp.Items[0].Number != 3 {
		t.Fatalf("a moved head is not offered again: items=%+v", resp.Items)
	}
}

// TestCIQueueSkipsForwardMergeSyncBranch pins that a red PR whose head branch
// is a forward-merge sync branch (sync/v5-to-v6, a namespaced variant,
// topup/…) is neither listed nor claimable: its workflow and a maintainer
// carry it, and a worker's repair push would sign off other people's commits
// (hivecommons/hive#29094).
func TestCIQueueSkipsForwardMergeSyncBranch(t *testing.T) {
	for _, head := range []string{"sync/v5-to-v6", "scanner/sync-v5-to-v6-9919", "topup/v6-into-v7"} {
		t.Run(head, func(t *testing.T) {
			now := time.Now()
			sync := ciQueueRedPR(2, now.Add(-time.Hour))
			sync.HeadRef = head
			s := ciQueueTestServer(t, ciQueueRedPR(1, now.Add(-2*time.Hour)), sync)

			resp := ciQueueList(t, s, "alice")
			if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].Number != 1 {
				t.Fatalf("items = %+v, want only the ordinary red #1", resp.Items)
			}
			if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
				map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 2}); rec.Code != http.StatusConflict {
				t.Fatalf("claim of a sync-branch PR = %d %s, want 409", rec.Code, rec.Body.String())
			}
		})
	}
}

// TestCIQueueSkipsHeldPersonAuthoredPR pins the held half of the same
// exclusion: a held PR a person opened is the person's, so the lane leaves it
// (hivecommons/hive#29094), while the hive's own held PRs stay offered — a
// hold-gated PR keeps its CI enrichment on Held precisely so a red held PR
// can still be repaired (hivecommons/hive#7438) — and an unheld person PR
// keeps its ordinary offer.
func TestCIQueueSkipsHeldPersonAuthoredPR(t *testing.T) {
	now := time.Now()
	heldPerson := ciQueueRedPR(2, now.Add(-time.Hour))
	heldPerson.Author = "carol"
	heldApp := ciQueueRedPR(3, now.Add(-90*time.Minute))
	heldApp.AppAuthored = true
	openPerson := ciQueueRedPR(4, now.Add(-2*time.Hour))
	openPerson.Author = "carol"
	s := ciQueueTestServer(t, openPerson)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{openPerson}, Held: []ghpkg.PullRequest{heldPerson, heldApp}},
	}}

	resp := ciQueueList(t, s, "alice")
	numbers := map[int]bool{}
	for _, item := range resp.Items {
		numbers[item.Number] = true
	}
	if numbers[2] {
		t.Fatalf("a held person PR is offered: %+v", resp.Items)
	}
	if !numbers[3] || !numbers[4] {
		t.Fatalf("want the held hive PR #3 and the open person PR #4 offered, got %+v", resp.Items)
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": 2}); rec.Code != http.StatusConflict {
		t.Fatalf("claim of a held person PR = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

// A held PR whose only hive marker is the PR-body attribution trailer is the
// person's: the trailer is unverified input the PR's author can write, the
// ci-failing.json PersonAuthored stamp the lane mirrors stopped trusting it
// (hivecommons/hive#29437), and a lane that still read it would treat a
// person's held PR as the hive's (#29094).
func TestCIQueueSkipsHeldTrailerAttributedPR(t *testing.T) {
	now := time.Now()
	heldTrailer := ciQueueRedPR(29437, now.Add(-time.Hour))
	heldTrailer.Author = "carol"
	heldTrailer.HiveAttributed = true
	heldTrailer.HiveAgent = "scanner-1"
	s := ciQueueTestServer(t)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		PRs: ghpkg.PRResult{Held: []ghpkg.PullRequest{heldTrailer}},
	}}

	resp := ciQueueList(t, s, "alice")
	for _, item := range resp.Items {
		if item.Number == heldTrailer.Number {
			t.Fatalf("a held PR only the body trailer attributes is offered: %+v", resp.Items)
		}
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "ci-maintainer", "repo": "myorg/repo1", "number": heldTrailer.Number}); rec.Code != http.StatusConflict {
		t.Fatalf("claim of a trailer-only held PR = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

// A held PR the relay opened on a person's credentials is the hive's to
// repair: the relay's own record (the audit trail's agent_pr_created rows,
// the same verified source the ci-failing.json stamp reads) recognises it
// past the trailer, so the CI lane keeps offering it (hivecommons/hive#29437).
func TestCIQueueOffersHeldRelayOpenedPersonPR(t *testing.T) {
	now := time.Now()
	held := ciQueueRedPR(29438, now.Add(-time.Hour))
	held.Author = "carol"
	s := ciQueueTestServer(t)
	// The client the lane reads the relay record through; the lookup answers
	// from a stub, as the installed reviewThreadOwners lookup would from the
	// audit trail.
	ts := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(ts.Close)
	client := ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, s.logger)
	client.SetRelayOpenedPRLookup(func(repo string, number int) bool { return number == held.Number })
	s.deps.GHClient = client
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		PRs: ghpkg.PRResult{Held: []ghpkg.PullRequest{held}},
	}}

	resp := ciQueueList(t, s, "alice")
	for _, item := range resp.Items {
		if item.Number == held.Number {
			return
		}
	}
	t.Fatalf("held relay-opened person PR not offered: %+v", resp.Items)
}

// A held red contributor PR the hive adopted in place (stage 074) is the hive's
// fix lane's branch, so the CI lane keeps offering it, as the ci-failing.json
// PersonAuthored stamp does (hivecommons/hive#29094).
func TestCIQueueOffersHeldAdoptedPersonPR(t *testing.T) {
	now := time.Now()
	adopted := ciQueueRedPR(29099, now.Add(-time.Hour))
	adopted.Author = "carol"
	// The adoption mark only lands on a record the store has already
	// observed — the stage engine observes a PR before the contributor
	// lane adopts it, and MarkAdoptedInPlace is a no-op on an unseen key —
	// so observe the PR first, and drop the record afterwards so the
	// process-wide shared store stays as this test found it.
	key := stagelabels.Key("myorg/repo1", adopted.Number)
	store := stagelabels.Shared()
	store.ObserveHead(key, adopted.HeadSHA, stagelabels.AdoptedByHive, "test")
	store.MarkAdoptedInPlace(key, adopted.HeadSHA, "test", now)
	t.Cleanup(func() { store.Observe(key, stagelabels.None, "test") })
	s := ciQueueTestServer(t, adopted)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		PRs: ghpkg.PRResult{Held: []ghpkg.PullRequest{adopted}},
	}}
	resp := ciQueueList(t, s, "alice")
	for _, item := range resp.Items {
		if item.Number == adopted.Number {
			return
		}
	}
	t.Fatalf("held adopted person PR not offered: %+v", resp.Items)
}
