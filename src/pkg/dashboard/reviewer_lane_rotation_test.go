package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#26271: claims on the reviewer lane are shared in turn
// across reviewer contributors, as claims on the issue lanes are (#26265).

// reviewerRotationSecond is a second reviewer login beside the admission
// fixture's admissionReviewer ("rev").
const reviewerRotationSecond = "rev2"

// reviewerRotationRepo is the fixture's first repository, fully named.
const reviewerRotationRepo = "myorg/repo1"

// reviewerRotationHead is one green, unreviewed head. repo is the short name
// ("repo1"), as the enumeration carries it.
func reviewerRotationHead(repo string, number int, author string) ghpkg.PullRequest {
	return ghpkg.PullRequest{
		Repo: repo, Number: number, Title: fmt.Sprintf("fix: head %d", number), Author: author,
		HeadSHA: fmt.Sprintf("head%d", number), CIStatus: "success", CreatedAt: time.Now().Add(-3 * time.Hour),
	}
}

// reviewerRotationServer is the reviewer admission fixture with a second
// granted reviewer, rev2, whose verdict grant covers secondRepos, and a board
// of exactly the given heads. The fixture's own reviewer, rev, keeps its
// grant for myorg/repo1 only.
func reviewerRotationServer(t *testing.T, secondRepos []string, heads ...ghpkg.PullRequest) *Server {
	t.Helper()
	old := rotationStatePathOverride.Load()
	path := filepath.Join(t.TempDir(), rotationStateFileName)
	rotationStatePathOverride.Store(&path)
	t.Cleanup(func() { rotationStatePathOverride.Store(old) })
	origDispatch := review.ReviewDispatchStatePath
	review.ReviewDispatchStatePath = filepath.Join(t.TempDir(), "review-dispatch-state.json")
	t.Cleanup(func() { review.ReviewDispatchStatePath = origDispatch })
	s := reviewerLaneAdmissionTestServer(t)
	cfg := s.deps.Config
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: reviewerRotationSecond, Role: "reviewer"})
	cfg.Review.ExternalVerdicts.Grants = append(cfg.Review.ExternalVerdicts.Grants,
		config.ExternalVerdictGrant{Login: reviewerRotationSecond, Role: "reviewer", Repos: secondRepos})
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: reviewerRotationSecond, ContributorID: "c-rev2", TrustTier: "trusted",
	})
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: time.Now().Add(-3 * time.Hour),
		PRs:         ghpkg.PRResult{Items: heads},
	}}
	return s
}

// reviewerRotationAsk lists the reviewer lane as one idle worker of login and
// requires that the listing registered that worker as waiting.
func reviewerRotationAsk(t *testing.T, s *Server, login, instance string) {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=reviewer&instance="+instance, login)
	if rec.Code != http.StatusOK {
		t.Fatalf("reviewer lane listing for %s = %d %s", login, rec.Code, rec.Body.String())
	}
	var page clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode reviewer lane: %v", err)
	}
	if page.Rotation == nil || !page.Rotation.Enabled || !page.Rotation.Waiting {
		t.Fatalf("reviewer lane page rotation = %+v, want enabled and waiting", page.Rotation)
	}
}

func reviewerRotationClaim(t *testing.T, s *Server, login, instance, repo string, number int) (int, map[string]any) {
	t.Helper()
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", login,
		map[string]any{"role": "reviewer", "repo": repo, "number": number, "instance": instance})
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim answer: %v (body %s)", err, rec.Body.String())
	}
	return rec.Code, body
}

// Two reviewer logins with unequal fleets alternate: rev asks first every
// time with three workers, rev2 has one, and the second head is still kept
// for rev2. Once rev2's one worker has its head, rev takes the rest.
func TestReviewerLaneRoundRobinAlternatesAcrossUnequalFleets(t *testing.T) {
	s := reviewerRotationServer(t, []string{reviewerRotationRepo},
		reviewerRotationHead("repo1", 1001, "alice"), reviewerRotationHead("repo1", 1002, "alice"),
		reviewerRotationHead("repo1", 1003, "alice"), reviewerRotationHead("repo1", 1004, "alice"))
	reviewerRotationAsk(t, s, reviewerRotationSecond, "w1")
	for _, instance := range []string{"w1", "w2", "w3"} {
		reviewerRotationAsk(t, s, admissionReviewer, instance)
	}

	// Nobody has been served yet, so the first to ask takes the first head.
	if code, body := reviewerRotationClaim(t, s, admissionReviewer, "w1", reviewerRotationRepo, 1001); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("rev's first claim = %d %v, want claimed", code, body)
	}
	// The next head is rev2's turn: rev is refused and the head is reserved.
	code, body := reviewerRotationClaim(t, s, admissionReviewer, "w2", reviewerRotationRepo, 1002)
	if code != http.StatusConflict || body["status"] != laneClaimStatusWithheld || body["withheld_reason"] != rotationWithheldTurn || body["turn"] != reviewerRotationSecond {
		t.Fatalf("rev's second claim = %d %v, want 409 withheld, contributor_turn, turn %s", code, body, reviewerRotationSecond)
	}
	// rev is not kept from the rest of the lane: the next head is its own.
	if code, body := reviewerRotationClaim(t, s, admissionReviewer, "w2", reviewerRotationRepo, 1003); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("rev's claim on the next head = %d %v, want claimed", code, body)
	}
	// rev2 takes the head reserved for it.
	if code, body := reviewerRotationClaim(t, s, reviewerRotationSecond, "w1", reviewerRotationRepo, 1002); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("rev2's claim on its reserved head = %d %v, want claimed", code, body)
	}
	// rev2 has no idle worker left, so the rest is rev's.
	if code, body := reviewerRotationClaim(t, s, admissionReviewer, "w3", reviewerRotationRepo, 1004); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("rev's claim once rev2 has no idle worker = %d %v, want claimed", code, body)
	}

	// The status payload gets a reviewer lane row by itself.
	now := time.Now()
	given := map[string]int{}
	if rot := s.statusForDashboard(&StatusPayload{HiveID: "h"}, now, s.clankerStatusRows(now)).ContributorRotation; rot != nil {
		for _, lane := range rot.Lanes {
			if lane.Role != "reviewer" {
				continue
			}
			for _, row := range lane.Contributors {
				given[row.Login] = row.Given
			}
		}
	}
	if given[admissionReviewer] != 3 || given[reviewerRotationSecond] != 1 {
		t.Fatalf("reviewer lane given = %v, want rev 3 and rev2 1", given)
	}
}

// A login with no verdict grant for a repository is never kept a turn on that
// repository's heads, and is still kept its turn on a repository it may review.
func TestReviewerLaneRoundRobinSkipsALoginWithNoVerdictGrantForTheRepository(t *testing.T) {
	s := reviewerRotationServer(t, []string{reviewerRotationRepo, "myorg/repo2"},
		reviewerRotationHead("repo1", 1001, "alice"), reviewerRotationHead("repo1", 1002, "alice"),
		reviewerRotationHead("repo2", 1008, "alice"))
	// rev's grant covers myorg/repo1 only. Its one worker is idle and waiting.
	reviewerRotationAsk(t, s, admissionReviewer, "w1")

	if code, body := reviewerRotationClaim(t, s, reviewerRotationSecond, "w1", reviewerRotationRepo, 1001); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("rev2's first claim = %d %v, want claimed", code, body)
	}
	// rev was served less recently than rev2, but may not review myorg/repo2:
	// the head is rev2's at once.
	if code, body := reviewerRotationClaim(t, s, reviewerRotationSecond, "w2", "myorg/repo2", 1008); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("rev2's claim in a repository rev has no grant for = %d %v, want claimed: rev can never take it", code, body)
	}
	// A head in the repository rev may review is still rev's turn.
	code, body := reviewerRotationClaim(t, s, reviewerRotationSecond, "w3", reviewerRotationRepo, 1002)
	if code != http.StatusConflict || body["status"] != laneClaimStatusWithheld || body["turn"] != admissionReviewer {
		t.Fatalf("rev2's claim in the repository rev may review = %d %v, want 409 withheld, turn %s", code, body, admissionReviewer)
	}
}

// A login does not hold the turn on its own pull request. The head is
// reserved for it once, its worker lists twice more without claiming it (the
// lane withholds its own pull request from it), and the head is then the
// other reviewer's. No clock is moved: the turn passed on because the worker
// came back and took nothing, not because round_robin_turn_pass_after ran out.
func TestReviewerLaneRoundRobinPassesTheTurnOnTheLoginsOwnPullRequest(t *testing.T) {
	s := reviewerRotationServer(t, []string{reviewerRotationRepo},
		reviewerRotationHead("repo1", 1001, "alice"), reviewerRotationHead("repo1", 1007, admissionReviewer))
	reviewerRotationAsk(t, s, admissionReviewer, "w1")

	if code, body := reviewerRotationClaim(t, s, reviewerRotationSecond, "w1", reviewerRotationRepo, 1001); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("rev2's first claim = %d %v, want claimed", code, body)
	}
	// #1007 is rev's own pull request. rev is next, so it is reserved for rev.
	code, body := reviewerRotationClaim(t, s, reviewerRotationSecond, "w2", reviewerRotationRepo, 1007)
	if code != http.StatusConflict || body["status"] != laneClaimStatusWithheld || body["turn"] != admissionReviewer {
		t.Fatalf("rev2's claim on rev's own pull request = %d %v, want 409 withheld, turn %s", code, body, admissionReviewer)
	}
	// rev's worker polls twice and claims nothing.
	reviewerRotationAsk(t, s, admissionReviewer, "w1")
	reviewerRotationAsk(t, s, admissionReviewer, "w1")
	if code, body := reviewerRotationClaim(t, s, reviewerRotationSecond, "w2", reviewerRotationRepo, 1007); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("rev2's claim after rev's worker passed = %d %v, want claimed: rev must not hold the turn on its own pull request", code, body)
	}
}
