package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
)

const (
	// claimLoadReviewers and claimLoadPRs are the load the claim path is
	// sized for (hivecommons/hive#26188): a 40-worker farm on a 120-PR board.
	claimLoadReviewers = 40
	claimLoadPRs       = 120
	// claimLoadAggregates is the recorded-verdict history a long-lived hive
	// carries in review-verdicts.json; the measured hive held about 7,000.
	claimLoadAggregates = 7000
	// claimLoadP95Budget is the claim latency the issue asks for.
	claimLoadP95Budget = time.Second
	// claimLoadFirstPR numbers the load board's pull requests above the
	// admission fixture's own.
	claimLoadFirstPR = 1000
)

// claimLoadServer is the admission fixture with a claimLoadPRs board and a
// verdict artifact of claimLoadAggregates settled aggregates for other heads,
// each with the prose (reasons, findings) a real aggregate carries.
func claimLoadServer(t *testing.T) *Server {
	t.Helper()
	s := reviewerLaneAdmissionTestServer(t)
	opened := time.Now().Add(-3 * time.Hour)
	prs := make([]ghpkg.PullRequest, 0, claimLoadPRs)
	for i := 0; i < claimLoadPRs; i++ {
		n := claimLoadFirstPR + i
		prs = append(prs, ghpkg.PullRequest{Repo: "repo1", Number: n, Title: fmt.Sprintf("fix: load item %d", n),
			Author: "alice", HeadSHA: fmt.Sprintf("head%d", n), CIStatus: "success", CreatedAt: opened})
	}
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: opened, PRs: ghpkg.PRResult{Items: prs},
	}}
	items := make([]review.Aggregate, 0, claimLoadAggregates)
	for i := 0; i < claimLoadAggregates; i++ {
		items = append(items, review.Aggregate{
			Repo: "myorg/repo1", Number: i + 1, HeadSHA: fmt.Sprintf("old%d", i),
			Verdict: review.VerdictRequiresHuman, RequiresHuman: true,
			Reasons:        []string{"review perspectives did not unanimously approve", strings.Repeat("the change reorders two calls in the handler. ", 4)},
			HumanSummaries: []string{strings.Repeat("the reviewer could not settle the trade-off between the two approaches. ", 3)},
			Findings: []review.PerspectiveFinding{
				{Perspective: review.PerspectiveCorrectness, Finding: outputschema.Finding{Title: "ordering of the two writes", Summary: strings.Repeat("the second write can land before the first. ", 4)}},
				{Perspective: review.PerspectiveCorrectness, Finding: outputschema.Finding{Title: "missing test for the empty case", Summary: strings.Repeat("no test covers an empty list. ", 4)}},
			},
			Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictRequiresHuman},
			Confidence:   review.Confidence{Score: 3},
		})
	}
	if err := review.WriteArtifact(review.ReviewVerdictsPath, review.Artifact{Items: items}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	orig := review.ReviewDispatchStatePath
	review.ReviewDispatchStatePath = filepath.Join(t.TempDir(), "review-dispatch-state.json")
	t.Cleanup(func() { review.ReviewDispatchStatePath = orig })
	return s
}

// A 40-worker farm claiming on a 120-PR board: every claim is answered inside
// the budget, the queue is not rebuilt for any of them, and each claimed head
// ends with one holder.
func TestReviewerClaimsDoNotRebuildTheQueue(t *testing.T) {
	s := claimLoadServer(t)
	var builds atomic.Int32
	reviewQueueSnapshotBuilder = func(s *Server, now time.Time) (reviewQueueSnapshotResult, error) {
		builds.Add(1)
		return s.reviewQueueSnapshot(now)
	}
	t.Cleanup(func() { reviewQueueSnapshotBuilder = nil })

	// The first claim after the verdict artifact changes parses it, once for
	// the whole fleet; it is timed on its own so the budget below is about
	// the claims, not about how fast this machine parses JSON under -race.
	coldBegan := time.Now()
	if _, _, inLane, _, err := s.claimInLane(t.Context(), admissionReviewer, "reviewer", "myorg/repo1", claimLoadFirstPR); err != nil || !inLane {
		t.Fatalf("first claim = inLane %v, err %v, want in lane", inLane, err)
	}
	cold := time.Since(coldBegan)

	const rounds = 3
	took := make([]time.Duration, claimLoadReviewers*rounds)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for w := 0; w < claimLoadReviewers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for r := 0; r < rounds; r++ {
				number := claimLoadFirstPR + (w*rounds+r)%claimLoadPRs
				began := time.Now()
				repo, withheld, inLane, _, err := s.claimInLane(t.Context(), admissionReviewer, "reviewer", "myorg/repo1", number)
				took[w*rounds+r] = time.Since(began)
				if err != nil || !inLane || withheld != "" || repo != "myorg/repo1" {
					t.Errorf("claim of #%d = (%q, %q, %v, %v), want in lane as myorg/repo1", number, repo, withheld, inLane, err)
				}
			}
		}(w)
	}
	began := time.Now()
	close(start)
	wg.Wait()
	wall := time.Since(began)
	sort.Slice(took, func(i, j int) bool { return took[i] < took[j] })
	p50, p95 := took[len(took)/2], took[len(took)*95/100]
	t.Logf("%d claims by %d workers on %d PRs with %d recorded aggregates: p50=%s p95=%s max=%s wall=%s (first claim after the artifact changed: %s)",
		len(took), claimLoadReviewers, claimLoadPRs, claimLoadAggregates, p50, p95, took[len(took)-1], wall, cold)
	if p95 > claimLoadP95Budget {
		t.Fatalf("claim p95 = %s, want under %s", p95, claimLoadP95Budget)
	}
	if got := builds.Load(); got != 0 {
		t.Fatalf("the review queue was rebuilt %d times for %d claims, want 0", got, len(took))
	}
}

// The entry a claim builds for one head is the entry the full rebuild lists
// for it, for every admission outcome the fixture holds, and the claim's
// answer follows a verdict recorded after an earlier claim read the file.
func TestReviewerClaimEntryMatchesTheListing(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	now := time.Now()
	snapshot, err := s.reviewQueueSnapshot(now)
	if err != nil {
		t.Fatalf("reviewQueueSnapshot: %v", err)
	}
	if len(snapshot.Queue) == 0 {
		t.Fatal("fixture queue is empty")
	}
	for _, want := range snapshot.Queue {
		got, found, err := s.reviewQueueEntryFor(want.Repo, want.Number, now)
		if err != nil || !found {
			t.Fatalf("reviewQueueEntryFor(%s#%d) = found %v, err %v", want.Repo, want.Number, found, err)
		}
		// Position is a rank among the other entries; a single entry is first.
		want.Position, got.Position = 0, 0
		wantJSON, _ := json.Marshal(want)
		gotJSON, _ := json.Marshal(got)
		if string(wantJSON) != string(gotJSON) {
			t.Fatalf("entry for %s#%d differs from the listing's:\n got %s\nwant %s", want.Repo, want.Number, gotJSON, wantJSON)
		}
	}
	if _, found, err := s.reviewQueueEntryFor("myorg/repo1", 4242, now); found || err != nil {
		t.Fatalf("a PR the enumeration does not hold = found %v, err %v, want not found", found, err)
	}
	// The short repo spelling names the same pull request.
	if got, found, _ := s.reviewQueueEntryFor("repo1", admissionPRGreen050, now); !found || got.Repo != "myorg/repo1" {
		t.Fatalf("short spelling = %+v (found %v), want myorg/repo1", got, found)
	}

	if _, _, inLane, _, err := s.claimInLane(t.Context(), admissionReviewer, "reviewer", "myorg/repo1", admissionPRGreen050); err != nil || !inLane {
		t.Fatalf("claim before the verdict = inLane %v, err %v, want in lane", inLane, err)
	}
	offered := func() bool {
		for _, item := range admissionRoleWork(t, s).Items {
			if item.Number == admissionPRGreen050 {
				return true
			}
		}
		return false
	}
	if !offered() {
		t.Fatal("the listing does not offer the head before its verdict")
	}
	// A settled verdict for the head lands in the artifact: the next claim
	// must read the new file, not the parse the first claim kept.
	if err := review.WriteArtifact(review.ReviewVerdictsPath, review.Artifact{Items: []review.Aggregate{{
		Repo: "myorg/repo1", Number: admissionPRGreen050, HeadSHA: "h1", Verdict: review.VerdictApprove,
		Confidence: review.Confidence{Score: review.ConfidenceMax},
	}}}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	_, withheld, inLane, _, err := s.claimInLane(t.Context(), admissionReviewer, "reviewer", "myorg/repo1", admissionPRGreen050)
	if err != nil || inLane || withheld != withheldReasonReviewSettled {
		t.Fatalf("claim after the verdict = (withheld %q, inLane %v, err %v), want withheld %s", withheld, inLane, err, withheldReasonReviewSettled)
	}
	// The listing shares the claim's parsed file and follows the change too.
	if offered() {
		t.Fatal("the listing still offers a head whose settled verdict was just recorded")
	}
	// An unreadable artifact is an error, never "not in the lane".
	if err := writeFileForClaimTest(review.ReviewVerdictsPath, "{not json"); err != nil {
		t.Fatal(err)
	}
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=reviewer", admissionReviewer); rec.Code != http.StatusInternalServerError {
		t.Fatalf("listing over an unreadable artifact = %d, want 500", rec.Code)
	}
	if _, _, inLane, _, err := s.claimInLane(t.Context(), admissionReviewer, "reviewer", "myorg/repo1", admissionPRGreen050); err == nil || inLane {
		t.Fatalf("claim over an unreadable artifact = inLane %v, err %v, want an error", inLane, err)
	}
}

// A reviewer item another worker holds is refused as held from the claim
// store alone: the lane is not read, and the answer names the holder with a
// UTC expiry the farm's jq parser accepts.
func TestReviewerClaimHeldAnswersBeforeTheLaneIsRead(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	post := func(instance string, number int) (int, map[string]any) {
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
			map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": number, "instance": instance})
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("claim body is not JSON (%d): %s", rec.Code, rec.Body.String())
		}
		return rec.Code, out
	}
	// The store hands out local-zone times; the wire must still say Z.
	local := time.FixedZone("local", -5*60*60)
	s.clankerLaneClaims().now = func() time.Time { return time.Now().In(local) }

	code, first := post("w-1", admissionPRGreen050)
	if code != http.StatusOK || first["status"] != "claimed" {
		t.Fatalf("first claim = %d %v, want 200 claimed", code, first)
	}
	claim, _ := first["claim"].(map[string]any)
	for _, field := range []string{"claimed_at", "expires_at"} {
		if v, _ := claim[field].(string); !strings.HasSuffix(v, "Z") {
			t.Fatalf("claim %s = %q, want a UTC time ending in Z", field, v)
		}
	}

	// From here a lane read fails: the held answer must not need one.
	if err := writeFileForClaimTest(review.ReviewVerdictsPath, "{not json"); err != nil {
		t.Fatal(err)
	}
	code, held := post("w-2", admissionPRGreen050)
	if code != http.StatusConflict || held["status"] != "held" || held["held_by"] != admissionReviewer+"#w-1" {
		t.Fatalf("second worker = %d %v, want 409 held by %s#w-1", code, held, admissionReviewer)
	}
	if v, _ := held["expires_at"].(string); !strings.HasSuffix(v, "Z") {
		t.Fatalf("held expires_at = %q, want a UTC time ending in Z", v)
	}
	// The short spelling finds the same holder.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "repo1", "number": admissionPRGreen050, "instance": "w-3"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"held"`) {
		t.Fatalf("short-spelling claim = %d %s, want 409 held", rec.Code, rec.Body.String())
	}
	// The holder itself is not short-circuited: its claim reads the lane, and
	// here that read fails loudly rather than answering held.
	if code, own := post("w-1", admissionPRGreen050); code != http.StatusInternalServerError {
		t.Fatalf("holder's own claim over an unreadable lane = %d %v, want 500", code, own)
	}
	// An item nobody holds is not answered as held.
	if code, other := post("w-2", admissionPRPendingNoStage); code == http.StatusConflict && other["status"] == "held" {
		t.Fatalf("unheld item answered held: %v", other)
	}

	// The listing serialises the claim expiry in UTC too.
	if err := review.WriteArtifact(review.ReviewVerdictsPath, review.Artifact{}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	body := roleWorkGet(t, s, "/api/contribute/role-work?role=reviewer", admissionReviewer).Body.String()
	var listing struct {
		Items []struct {
			Number         int    `json:"number"`
			ClaimExpiresAt string `json:"claim_expires_at"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(body), &listing); err != nil {
		t.Fatalf("listing is not JSON: %s", body)
	}
	seen := false
	for _, item := range listing.Items {
		if item.Number != admissionPRGreen050 {
			continue
		}
		seen = true
		if !strings.HasSuffix(item.ClaimExpiresAt, "Z") {
			t.Fatalf("listing claim_expires_at = %q, want a UTC time ending in Z", item.ClaimExpiresAt)
		}
	}
	if !seen {
		t.Fatalf("the held item is missing from the listing: %s", body)
	}
}

// writeFileForClaimTest replaces a state file by rename, as the hive's own
// writers do.
func writeFileForClaimTest(path, content string) error {
	tmp := path + ".claimtest"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// A token GitHub verified keeps its login while the re-check is rate limited
// or GitHub is unreachable, so a farm's renews and heartbeats are not all
// refused for a minute each time the check falls due. A 401 ends the login at
// once, the grace is measured from the real verification, and a token never
// verified gets no grace.
func TestVerifiedTokenKeepsItsLoginWhileTheRecheckCannotBeAnswered(t *testing.T) {
	token := uniqueWorkerToken("stale_grace")
	stub := newIdentityStub(t, admissionReviewer, false)
	// Sent on every answer; it only means "rate limited" beside a 403.
	stub.headers = map[string]string{"Retry-After": "60"}
	if login, failure := validateGitHubTokenDetail(token, stub.srv.URL); login != admissionReviewer || failure != "" {
		t.Fatalf("first check = (%q, %q), want the verified login", login, failure)
	}
	verified, _ := tokenCacheEntry(token)

	for _, outage := range []struct{ status int }{{http.StatusForbidden}, {http.StatusBadGateway}} {
		stub.status.Store(int32(outage.status))
		expireTokenCacheEntry(token)
		before := stub.hits.Load()
		login, failure := validateGitHubTokenDetail(token, stub.srv.URL)
		if login != admissionReviewer || failure != "" {
			t.Fatalf("re-check answered %d: (%q, %q), want the login GitHub last verified", outage.status, login, failure)
		}
		if stub.hits.Load() != before+1 {
			t.Fatalf("re-check answered %d was not attempted", outage.status)
		}
		entry, _ := tokenCacheEntry(token)
		if !entry.verifiedAt.Equal(verified.verifiedAt) {
			t.Fatalf("a grace extension moved verifiedAt from %s to %s; the grace would renew itself", verified.verifiedAt, entry.verifiedAt)
		}
		if remaining := time.Until(entry.expiresAt); remaining > ghTokenRetryTTL {
			t.Fatalf("a kept login is cached for %s, want at most the retry TTL %s", remaining, ghTokenRetryTTL)
		}
	}

	// Past the grace the same outage is an outage again.
	ghTokenCacheMu.Lock()
	entry := ghTokenCache[ghTokenCacheKey(token)]
	entry.verifiedAt = time.Now().Add(-(ghTokenSuccessTTL + ghTokenStaleGrace + time.Second))
	entry.expiresAt = time.Now().Add(-time.Second)
	ghTokenCache[ghTokenCacheKey(token)] = entry
	ghTokenCacheMu.Unlock()
	if login, failure := validateGitHubTokenDetail(token, stub.srv.URL); login != "" || failure != ghTokenFailureUnavailable {
		t.Fatalf("re-check past the grace = (%q, %q), want no login and unavailable", login, failure)
	}

	// A rejection is never covered, however fresh the verification.
	rejected := uniqueWorkerToken("stale_grace_rejected")
	stub.status.Store(http.StatusOK)
	if login, _ := validateGitHubTokenDetail(rejected, stub.srv.URL); login != admissionReviewer {
		t.Fatalf("first check of the second token = %q, want the login", login)
	}
	stub.status.Store(http.StatusUnauthorized)
	expireTokenCacheEntry(rejected)
	if login, failure := validateGitHubTokenDetail(rejected, stub.srv.URL); login != "" || failure != ghTokenFailureRejected {
		t.Fatalf("re-check answered 401 = (%q, %q), want no login and rejected", login, failure)
	}

	// A token GitHub never verified has nothing to keep.
	never := uniqueWorkerToken("stale_grace_never")
	stub.status.Store(http.StatusBadGateway)
	if login, failure := validateGitHubTokenDetail(never, stub.srv.URL); login != "" || failure != ghTokenFailureUnavailable {
		t.Fatalf("an unverified token during an outage = (%q, %q), want no login", login, failure)
	}
	expireTokenCacheEntry(never)
	if login, _ := validateGitHubTokenDetail(never, stub.srv.URL); login != "" {
		t.Fatalf("an unverified token gained login %q from the grace", login)
	}
}

// A heartbeat that names the item its own instance holds renews that claim,
// so a lost renew call does not lapse a claim under a live worker. It renews
// nothing for another instance, and it never takes a claim.
func TestHeartbeatRenewsTheHoldersOwnClaim(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	claims := s.clankerLaneClaims()
	clock := time.Now()
	claims.now = func() time.Time { return clock }
	beat := func(instance string, number int) float64 {
		rec := roleWorkPost(t, s, "/api/contribute/worker-presence", admissionReviewer, map[string]any{
			"role": "reviewer", "instance": instance,
			"items": []map[string]any{{"repo": "myorg/repo1", "number": number, "kind": "review"}},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("heartbeat from %s = %d: %s", instance, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("heartbeat body: %s", rec.Body.String())
		}
		n, _ := out["claims_renewed"].(float64)
		return n
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": admissionPRGreen050, "instance": "w-1"}); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d: %s", rec.Code, rec.Body.String())
	}
	taken, _ := claims.liveClaim("reviewer", "myorg/repo1", admissionPRGreen050)

	// Most of the lease has run down and no renew call arrived.
	clock = clock.Add(claims.claimTTL() - time.Second)
	if n := beat("w-2", admissionPRGreen050); n != 0 {
		t.Fatalf("another instance's heartbeat renewed %v claims, want 0", n)
	}
	if after, _ := claims.liveClaim("reviewer", "myorg/repo1", admissionPRGreen050); !after.ExpiresAt.Equal(taken.ExpiresAt) || after.Holder != taken.Holder {
		t.Fatalf("another instance's heartbeat changed the claim: %+v, was %+v", after, taken)
	}
	if n := beat("w-1", admissionPRPendingNoStage); n != 0 {
		t.Fatalf("a heartbeat naming an item nobody holds renewed %v claims, want 0", n)
	}
	if _, held := claims.liveClaim("reviewer", "myorg/repo1", admissionPRPendingNoStage); held {
		t.Fatal("a heartbeat took a claim")
	}
	if n := beat("w-1", admissionPRGreen050); n != 1 {
		t.Fatalf("the holder's heartbeat renewed %v claims, want 1", n)
	}
	// Past the original expiry the claim is still the holder's.
	clock = clock.Add(2 * time.Second)
	after, held := claims.liveClaim("reviewer", "myorg/repo1", admissionPRGreen050)
	if !held || after.Holder != taken.Holder || !after.ExpiresAt.After(taken.ExpiresAt) {
		t.Fatalf("after the holder's heartbeat the claim = %+v (held %v), want it renewed past %s", after, held, taken.ExpiresAt)
	}
}

// A farm worker's presence instance (worker-<id>) differs from the instance it
// claims under (<host>-worker-<id>); its heartbeat carries the claim instance
// as claim_instance, and that is the holder the renewal must match.
func TestHeartbeatRenewsTheClaimNamedByClaimInstance(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	claims := s.clankerLaneClaims()
	clock := time.Now()
	claims.now = func() time.Time { return clock }
	beat := func(claimInstance string) float64 {
		body := map[string]any{
			"role": "reviewer", "instance": "worker-1",
			"items": []map[string]any{{"repo": "myorg/repo1", "number": admissionPRGreen050, "kind": "review"}},
		}
		if claimInstance != "" {
			body["claim_instance"] = claimInstance
		}
		rec := roleWorkPost(t, s, "/api/contribute/worker-presence", admissionReviewer, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("heartbeat = %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("heartbeat body: %s", rec.Body.String())
		}
		n, _ := out["claims_renewed"].(float64)
		return n
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": admissionPRGreen050, "instance": "host-a-worker-1"}); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d: %s", rec.Code, rec.Body.String())
	}
	taken, _ := claims.liveClaim("reviewer", "myorg/repo1", admissionPRGreen050)
	clock = clock.Add(claims.claimTTL() - time.Second)

	if n := beat(""); n != 0 {
		t.Fatalf("a heartbeat with no claim_instance renewed %v claims held under another instance, want 0", n)
	}
	if n := beat("host-b-worker-1"); n != 0 {
		t.Fatalf("a heartbeat naming another claim instance renewed %v claims, want 0", n)
	}
	if n := beat("host-a-worker-1"); n != 1 {
		t.Fatalf("the farm worker's heartbeat renewed %v claims, want 1", n)
	}
	clock = clock.Add(2 * time.Second)
	after, held := claims.liveClaim("reviewer", "myorg/repo1", admissionPRGreen050)
	if !held || after.Holder != taken.Holder || !after.ExpiresAt.After(taken.ExpiresAt) {
		t.Fatalf("after the heartbeat the claim = %+v (held %v), want it renewed past %s", after, held, taken.ExpiresAt)
	}
}
