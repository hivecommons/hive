package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// approvedRequiresHumanReason is the stage reason of a requires_human head a
// trusted merger (maint1) approved.
const approvedRequiresHumanReason = "reviewer-verdict:requires_human:human-approved\x40maint1"

// approvedRequiresHumanStage drives the stage pass for PR 9: an author the
// contributor lane does not admit (author-association), so the lane stops
// before it reads the PR's reviews and never notes an approval, with the
// reviewer's requires_human verdict on head "sha". reviews is what
// GET /pulls/9/reviews answers; reads counts those calls.
type approvedRequiresHumanStage struct {
	e       *Engine
	store   *stagelabels.Store
	api     *stageAPI
	clock   *contributorLaneClock
	verdict ContributorLaneVerdict
	reads   *int
	key     string
}

func newApprovedRequiresHumanStage(t *testing.T, soak time.Duration, reviews []map[string]any) (*approvedRequiresHumanStage, func()) {
	t.Helper()
	api, closeAPI := seededStageAPI(t)
	reads := 0
	api.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/9/reviews" {
			return false
		}
		reads++
		_ = json.NewEncoder(w).Encode(reviews)
		return true
	}
	clock := &contributorLaneClock{at: time.Date(2026, 11, 30, 13, 30, 0, 0, time.UTC)}
	verdict := ContributorLaneVerdict{Configured: true, Verdict: "requires_human", DecisionFinding: "the security review asks an owner about the configurable signer"}
	e, store := humanStageEngine(t, api.url, clock, &verdict, soak)
	e.SetMergerAuthorizer(func(login string) bool { return strings.EqualFold(strings.TrimSpace(login), "maint1") })
	return &approvedRequiresHumanStage{e: e, store: store, api: api, clock: clock, verdict: verdict, reads: &reads, key: stageKey("acme", "widget", 9)}, closeAPI
}

// sweep runs one cycle: the contributor lane's observation and verdict, then
// the stage pass. clanker marks the PR an agent's (attribution trailer); a
// requires_human head with no approval is the maintainer's decision (085)
// either way (hivecommons/hive#20750).
func (s *approvedRequiresHumanStage) sweep(t *testing.T, clanker bool, labels ...string) stagelabels.Record {
	t.Helper()
	s.api.reset()
	pr := stagePR(9, labels...)
	if clanker {
		pr.Body = gh.Ptr("Fixes the widget.\n\n-- hive: backend=pi model=gpt-6\n")
	}
	s.e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, contributorLaneReasonAuthorAssociation, false, nil)
	s.e.noteStageVerdict("acme", "widget", 9, s.verdict)
	s.e.noteStageRole("acme", "widget", 9, stagelabels.RoleUntrusted)
	if _, err := s.e.ApplyStageLabels(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec, ok := s.store.Get(s.key)
	if !ok {
		t.Fatal("pr 9 not tracked")
	}
	return rec
}

// noLaneNotedApproval reports whether the tracker holds no approval for the
// next drain: the cycle after it is one where no lane noted it.
func (s *approvedRequiresHumanStage) noLaneNotedApproval() bool {
	tracker := s.e.stageTrackerOrShared()
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	return strings.TrimSpace(tracker.details[s.key].HumanApprover) == ""
}

// A trusted merger's approval on the head answers the requires_human verdict
// (hivecommons/hive#14568) on every cycle, not only on the cycle after some
// read noted it: the PR stays at 090 under the human-approved reason, with
// no label written after the first cycle, including a cycle where no lane
// noted the approval and one past the read cache. Before the fold the first
// cycle (and every cache hit after a noted one) read 085.
func TestApprovedRequiresHumanStaysReadyAcrossCycles(t *testing.T) {
	s, closeAPI := newApprovedRequiresHumanStage(t, 0, []map[string]any{
		{"id": 1, "state": "APPROVED", "commit_id": "sha", "user": map[string]any{"login": "maint1"}},
		{"id": 2, "state": "CHANGES_REQUESTED", "commit_id": "old", "user": map[string]any{"login": "contrib1"}},
		{"id": 3, "state": "APPROVED", "commit_id": "sha", "user": map[string]any{"login": "contrib1"}},
	})
	defer closeAPI()
	ready := []string{"role/untrusted", "author/human", stagelabels.ReadyForHumanMerge.Label()}

	if !s.noLaneNotedApproval() {
		t.Fatal("a lane noted the approval before the first cycle")
	}
	rec := s.sweep(t, false, "role/untrusted", "author/human", stagelabels.NeedsAuthor.Label())
	if rec.Stage != stagelabels.ReadyForHumanMerge || rec.Reason != approvedRequiresHumanReason {
		t.Fatalf("first cycle: stage=%v reason=%q, want 090 %q", rec.Stage, rec.Reason, approvedRequiresHumanReason)
	}
	for i, step := range []time.Duration{time.Minute, time.Minute, humanChecksTTL} {
		s.clock.at = s.clock.at.Add(step)
		noted := !s.noLaneNotedApproval()
		rec = s.sweep(t, false, ready...)
		if rec.Stage != stagelabels.ReadyForHumanMerge || rec.Reason != approvedRequiresHumanReason {
			t.Fatalf("cycle %d (approval noted by a lane: %v): stage=%v reason=%q, want 090 %q", i+2, noted, rec.Stage, rec.Reason, approvedRequiresHumanReason)
		}
		if s.api.writes() != 0 {
			t.Fatalf("cycle %d wrote added=%v removed=%v comments=%d, want nothing on an unchanged head", i+2, s.api.added, s.api.removed, len(s.api.comments))
		}
		if i == 1 && noted {
			t.Fatal("cycle 3 should start with no approval noted by a lane")
		}
		if i == 1 && *s.reads != 1 {
			t.Fatalf("review reads = %d inside the TTL, want 1 (cached per head)", *s.reads)
		}
	}
}

// The 060 the same head gets while its soak runs is the same approved
// opinion, not a third one: every cycle inside the soak reads 060 under the
// human-approved reason (never 085), and the soak's end moves it to 090.
// Before the fold the cycles without a noted approval read 085, so the
// labels went 085, 060, 085, 090 on one head.
func TestApprovedRequiresHumanSoaksAt060ThenReady(t *testing.T) {
	s, closeAPI := newApprovedRequiresHumanStage(t, time.Hour, []map[string]any{
		{"id": 1, "state": "APPROVED", "commit_id": "sha", "user": map[string]any{"login": "maint1"}},
	})
	defer closeAPI()
	labels := []string{"role/untrusted", "author/human", stagelabels.NeedsDecision.Label()}
	for i := 0; i < 3; i++ {
		rec := s.sweep(t, false, labels...)
		if rec.Stage != stagelabels.Reviewed || rec.Reason != approvedRequiresHumanReason {
			t.Fatalf("soak cycle %d: stage=%v reason=%q, want 060 %q", i+1, rec.Stage, rec.Reason, approvedRequiresHumanReason)
		}
		labels = []string{"role/untrusted", "author/human", stagelabels.Reviewed.Label()}
		s.clock.at = s.clock.at.Add(time.Minute)
	}
	s.clock.at = s.clock.at.Add(time.Hour)
	if rec := s.sweep(t, false, labels...); rec.Stage != stagelabels.ReadyForHumanMerge || rec.Reason != approvedRequiresHumanReason {
		t.Fatalf("soak elapsed: stage=%v reason=%q, want 090 %q", rec.Stage, rec.Reason, approvedRequiresHumanReason)
	}
}

// Only an approval on the head by a trusted merger answers the verdict: an
// approval on an older head, one by someone who is not a merger, or none at
// all keeps the requires_human park at 085, on every cycle. The approved
// head goes to 090, which the code before the fold did not do on a cycle
// where no lane had noted the approval.
func TestRequiresHumanParksUnlessTheHeadIsApproved(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reviews []map[string]any
		stage   stagelabels.Stage
		reason  string
	}{
		{name: "approved on head", reviews: []map[string]any{{"id": 1, "state": "APPROVED", "commit_id": "sha", "user": map[string]any{"login": "maint1"}}},
			stage: stagelabels.ReadyForHumanMerge, reason: approvedRequiresHumanReason},
		{name: "approved on an older head", reviews: []map[string]any{{"id": 1, "state": "APPROVED", "commit_id": "old", "user": map[string]any{"login": "maint1"}}},
			stage: stagelabels.NeedsDecision, reason: stageReasonVerdictRequiresHuman},
		{name: "approved by a non-merger", reviews: []map[string]any{{"id": 1, "state": "APPROVED", "commit_id": "sha", "user": map[string]any{"login": "contrib1"}}},
			stage: stagelabels.NeedsDecision, reason: stageReasonVerdictRequiresHuman},
		{name: "no approval", reviews: []map[string]any{}, stage: stagelabels.NeedsDecision, reason: stageReasonVerdictRequiresHuman},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, closeAPI := newApprovedRequiresHumanStage(t, 0, tc.reviews)
			defer closeAPI()
			labels := []string{"role/untrusted", "author/clanker", stagelabels.ReviewPending.Label()}
			for i := 0; i < 3; i++ {
				rec := s.sweep(t, true, labels...)
				if rec.Stage != tc.stage || rec.Reason != tc.reason {
					t.Fatalf("cycle %d: stage=%v reason=%q, want %v %q", i+1, rec.Stage, rec.Reason, tc.stage, tc.reason)
				}
				labels = []string{"role/untrusted", "author/clanker", tc.stage.Label()}
				s.clock.at = s.clock.at.Add(time.Minute)
			}
		})
	}
}

// The fold gives every derivation the same input: the lane opinion
// (resolveStage) and the engine's DerivePR over the pass's Facts both read
// the approved head as 090 under the human-approved reason, and a head the
// approval is not on as the 085 park.
func TestFoldHeadApprovalEveryPassAgrees(t *testing.T) {
	now := time.Date(2026, 11, 30, 13, 30, 0, 0, time.UTC)
	key := stageKey("acme", "widget", 9)
	list := func(head string) []stageObservation {
		return []stageObservation{{Lane: stageLaneContributor, Display: "acme/widget", Owner: "acme", Repo: "widget", Number: 9, HeadSHA: head,
			Reason: contributorLaneReasonAuthorAssociation, Labels: []string{"role/untrusted", "author/human"},
			Detail: stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Verdict: "requires_human"}, Role: stagelabels.RoleUntrusted}}}
	}
	tracker := NewStageTracker()
	// The human route's read of the head, cached: no lane noted it.
	tracker.approvals = map[string]humanApprovalEntry{key: {head: "sha", at: now, login: "maint1"}}
	e := &Engine{}

	approved := list("sha")
	e.foldHeadApproval(context.Background(), tracker, approved, nil, now)
	if v, _, _ := resolveStage(approved); v.Stage != stagelabels.ReadyForHumanMerge || v.Reason != approvedRequiresHumanReason || !v.Human {
		t.Fatalf("lane opinion = %+v, want a 090 human route under %q", v, approvedRequiresHumanReason)
	}
	if d := stageengine.DerivePR(factsFrom(approved)); d.Stage != stagelabels.ReadyForHumanMerge || d.Reason != approvedRequiresHumanReason {
		t.Fatalf("DerivePR = stage %v reason %q, want 090 %q", d.Stage, d.Reason, approvedRequiresHumanReason)
	}

	// The approval is on "sha", not on this head, and no merger is
	// configured to read another: the park stands.
	older := list("sha2")
	e.foldHeadApproval(context.Background(), tracker, older, nil, now)
	if older[0].Detail.HumanApprover != "" {
		t.Fatalf("approval stamped on a head it is not on: %+v", older[0].Detail)
	}
	if v, _, _ := resolveStage(older); v.Stage != stagelabels.NeedsDecision || v.Reason != stageReasonVerdictRequiresHuman {
		t.Fatalf("unapproved head opinion = %+v, want 085 %q", v, stageReasonVerdictRequiresHuman)
	}
	if d := stageengine.DerivePR(factsFrom(older)); d.Stage != stagelabels.NeedsDecision {
		t.Fatalf("DerivePR on the unapproved head = %v, want 085", d.Stage)
	}

	// A head whose verdict asks nobody, a merged PR and a head a person
	// already asked to change are left as they are.
	tracker.approvals[key] = humanApprovalEntry{head: "sha", at: now, login: "maint1"}
	skipped := append(list("sha"), list("sha")...)
	skipped[0].Detail.Verdict = ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	skipped[1].Merged = true
	changes := list("sha")[0]
	changes.Detail.HumanChangeRequester, changes.Detail.HumanChangeRequestHead = "maint2", "sha"
	skipped = append(skipped, changes)
	e.foldHeadApproval(context.Background(), tracker, skipped, nil, now)
	for i, o := range skipped {
		if o.Detail.HumanApprover != "" {
			t.Fatalf("observation %d stamped: %+v", i, o.Detail)
		}
	}
}

// An approval foldRecordedDecision takes back on this pass (its review was
// dismissed over a delegated direction) is not read back by the fold from
// the human route's read of the head cached before the dismissal, and that
// cached read is dropped, so the human route reads the head afresh. Without
// it the PR read 090 again for up to humanChecksTTL.
func TestFoldHeadApprovalSkipsARevokedApproval(t *testing.T) {
	now := time.Date(2026, 10, 28, 3, 5, 0, 0, time.UTC)
	c, store, approval, _ := supersededDelegatedDirection(t)
	approval["state"] = "DISMISSED"
	approval["submitted_at"] = "2026-10-28T03:00:00Z"
	key := stageKey("acme", "widget", 7)
	tracker := NewStageTracker()
	cached := humanApprovalEntry{head: "sha7", at: now, login: "bob"}
	tracker.approvals = map[string]humanApprovalEntry{key: cached}

	second := delegatedDirectionObservations("acme", "widget", 7, "sha7", delegatedAsked.WithDecisionAnswer("bob", "sha7", review.DecisionDirectiveApprove), "", "bob")
	revoked := c.foldRecordedDecision(context.Background(), second)
	if !revoked["sha7"] {
		t.Fatalf("revoked heads = %v, want sha7", revoked)
	}
	assertDirectionStands(t, store, second, "acme/widget", 7, "sha7", "bob")
	c.foldHeadApproval(context.Background(), tracker, second, revoked, now)
	for _, o := range second {
		if o.Detail.HumanApprover != "" {
			t.Fatalf("lane %s carries the revoked approval again: %q", o.Lane, o.Detail.HumanApprover)
		}
	}
	if _, ok := tracker.approvals[key]; ok {
		t.Fatal("the cached read from before the dismissal is still served")
	}

	// No direction stands on the head (nothing else skips it): the revoked
	// head is still not read back from the cache.
	tracker.approvals[key] = cached
	bare := []stageObservation{{Lane: stageLaneContributor, Owner: "acme", Repo: "widget", Number: 7, HeadSHA: "sha7", Reason: contributorLaneReasonNoVerdict,
		Detail: stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Verdict: "requires_human"}}}}
	c.foldHeadApproval(context.Background(), tracker, bare, map[string]bool{"sha7": true}, now)
	if bare[0].Detail.HumanApprover != "" {
		t.Fatalf("revoked head stamped from the cache: %+v", bare[0].Detail)
	}
	if _, ok := tracker.approvals[key]; ok {
		t.Fatal("the cached read for the revoked head is still served")
	}
	// The same cache entry on a head nothing revoked is used as before.
	tracker.approvals[key] = cached
	kept := []stageObservation{bare[0]}
	c.foldHeadApproval(context.Background(), tracker, kept, nil, now)
	if kept[0].Detail.HumanApprover != "bob" {
		t.Fatalf("unrevoked head not stamped from the cache: %+v", kept[0].Detail)
	}
}
