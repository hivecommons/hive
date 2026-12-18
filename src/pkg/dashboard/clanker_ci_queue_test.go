package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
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
	return s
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
	// No claim was recorded: the item is green and absent, so nothing is held.
	if _, held := s.clankerLaneClaims().liveClaim("ci-maintainer", "myorg/repo1", 1); held {
		t.Fatal("a claim was recorded for a PR that had already gone green")
	}
}
