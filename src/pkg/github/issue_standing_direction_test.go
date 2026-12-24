package github

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// directedTracker is the hivecommons/hive#25980 shape: a tracker whose every
// listed item is delivered by a merged or open pull request (the #22571
// fixture), resting at 040, carrying the merged Refs claim the guard
// released. direction is when the owner's direction was recorded (zero for
// none) and claimEvidence when that claim's pull request was opened.
func directedTracker(t *testing.T, fake *issueStageServer, direction, claimEvidence time.Time) *ActionableResult {
	t.Helper()
	body := "Port tracker for Escape Hatch 0.8.0:\n\n- [ ] port the governor (#68)\n- [ ] port the dialogs (#69)\n"
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{{
		Repo: "acme/widgets", Number: 64, Title: "[governor] upstream: Escape Hatch 0.8.0", Body: body,
		Labels:           []string{stagelabels.CoveredByPR.Label(), HumanAckLabel},
		ClaimContext:     &IssueClaimContext{PRNumber: 67, PRURL: "https://x/pr/67", Reference: true, MergedPR: true, EvidenceAt: claimEvidence},
		UnparkDecisionAt: direction, UnparkDecisionRead: true,
	}})
	if !direction.IsZero() {
		result.Issues.Items[0].UnparkDecision = "ship the remaining follow-ups in one PR"
	}
	fake.pullRequests = map[int]string{}
	fake.timelines = map[int][]map[string]any{}
	fake.mu.Lock()
	fake.bodies[64] = body
	fake.pullRequests[68] = "2026-10-08T10:00:00Z"
	fake.closed[68] = "completed"
	fake.pullRequests[69] = ""
	fake.pullRequests[67] = "2026-10-08T09:00:00Z"
	fake.closed[67] = "completed"
	fake.mu.Unlock()
	return result
}

// The measured failure: quorum-companion#160, #148 and #185 each took an
// owner direction and stayed at stage/040-covered-by-pr ("every listed item
// is covered by an open or merged PR") with no open PR, so the scanner lane,
// which reads 010 / 015, never offered them. A direction recorded after the
// covering pull requests makes the tracker stage/010-actionable with a
// reason that names the direction; a pull request opened after the direction
// answers it, the tracker rests again, and it does not come back when that
// claim leaves the ledger.
func TestSyncIssueStageLabels_DirectedCoveredTrackerIsActionableUntilAnswered(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	key := stagelabels.Key("acme/widgets", 64)
	direction := stageNow().Add(-30 * time.Minute)
	result := directedTracker(t, fake, direction, direction.Add(-48*time.Hour))

	syncSeeded(t, fake, c, result, store, stageNow())
	rec, _ := store.Get(key)
	if rec.Stage != stagelabels.Actionable {
		t.Fatalf("store stage = %v (%q), want 010: the owner's direction makes the covered tracker work", rec.Stage, rec.Reason)
	}
	if !stageengine.ReasonIsOwnerDirection(rec.Reason) {
		t.Fatalf("reason = %q, want it to name the owner direction so the board row says why it is offered", rec.Reason)
	}
	if !rec.StandingDirectionAt().Equal(direction) {
		t.Fatalf("record direction = %v (answered %v), want it standing at %v for the offer ladder", rec.DirectionAt, rec.DirectionAnsweredAt, direction)
	}
	fake.mu.Lock()
	added, removed := strings.Join(fake.added[64], ","), strings.Join(fake.removed[64], ",")
	fake.mu.Unlock()
	if added != stagelabels.Actionable.Label() || removed != stagelabels.CoveredByPR.Label() {
		t.Fatalf("label writes added=%q removed=%q, want 010 on and 040 off", added, removed)
	}

	// A pull request opened after the direction merges with `Refs`: the
	// direction is answered and the tracker rests at 040 again.
	result.Issues.Items[0].Labels = []string{stagelabels.Actionable.Label(), HumanAckLabel}
	result.Issues.Items[0].ClaimContext = &IssueClaimContext{PRNumber: 71, PRURL: "https://x/pr/71", Reference: true, MergedPR: true, EvidenceAt: direction.Add(10 * time.Minute)}
	syncSeeded(t, fake, c, result, store, stageNow().Add(time.Hour))
	rec, _ = store.Get(key)
	if rec.Stage != stagelabels.CoveredByPR {
		t.Fatalf("store stage = %v (%q), want the 040 rest: a PR opened after the direction covered it", rec.Stage, rec.Reason)
	}
	if !rec.StandingDirectionAt().IsZero() || !rec.DirectionAnsweredAt.Equal(direction) {
		t.Fatalf("direction = %v answered %v, want it answered at %v", rec.DirectionAt, rec.DirectionAnsweredAt, direction)
	}

	// The claim ages out of the ledger; the same direction is still spent.
	result.Issues.Items[0].Labels = []string{stagelabels.CoveredByPR.Label(), HumanAckLabel}
	result.Issues.Items[0].ClaimContext = nil
	syncSeeded(t, fake, c, result, store, stageNow().Add(2*time.Hour))
	if rec, _ := store.Get(key); rec.Stage != stagelabels.CoveredByPR {
		t.Fatalf("store stage = %v (%q), want the rest to hold once the answering claim is gone", rec.Stage, rec.Reason)
	}

	// A newer direction stands again.
	second := stageNow().Add(150 * time.Minute)
	result.Issues.Items[0].UnparkDecisionAt = second
	syncSeeded(t, fake, c, result, store, stageNow().Add(3*time.Hour))
	if rec, _ := store.Get(key); rec.Stage != stagelabels.Actionable || !rec.StandingDirectionAt().Equal(second) {
		t.Fatalf("stage = %v direction = %v, want a newer direction to make the tracker work again", rec.Stage, rec.DirectionAt)
	}
}

// The same tracker with no direction rests at 040 exactly as before, and so
// does one whose `approved-direction` label has no recorded decision behind
// it: the label alone never makes a roadmap issue actionable.
func TestSyncIssueStageLabels_CoveredTrackerWithoutDirectionStaysRested(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	result := directedTracker(t, fake, time.Time{}, stageNow().Add(-48*time.Hour))

	syncSeeded(t, fake, c, result, store, stageNow())
	rec, _ := store.Get(stagelabels.Key("acme/widgets", 64))
	if rec.Stage != stagelabels.CoveredByPR {
		t.Fatalf("store stage = %v (%q), want 040: no direction, so the tracker rule is unchanged", rec.Stage, rec.Reason)
	}
	if !rec.DirectionAt.IsZero() || !rec.DirectionAnsweredAt.IsZero() {
		t.Fatalf("direction = %v answered %v, want none booked", rec.DirectionAt, rec.DirectionAnsweredAt)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.added[64]) != 0 || len(fake.removed[64]) != 0 {
		t.Fatalf("label writes added=%v removed=%v, want none", fake.added[64], fake.removed[64])
	}
}

// A direction given while a pull request opened later already claims the
// tracker is answered on first sight: the claim is newer than the direction.
func TestSyncIssueStageLabels_DirectionOlderThanTheClaimIsAlreadyAnswered(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	direction := stageNow().Add(-72 * time.Hour)
	result := directedTracker(t, fake, direction, direction.Add(time.Hour))

	syncSeeded(t, fake, c, result, store, stageNow())
	rec, _ := store.Get(stagelabels.Key("acme/widgets", 64))
	if rec.Stage != stagelabels.CoveredByPR || !rec.StandingDirectionAt().IsZero() {
		t.Fatalf("stage = %v (%q) direction = %v answered %v, want the 040 rest with the direction answered", rec.Stage, rec.Reason, rec.DirectionAt, rec.DirectionAnsweredAt)
	}
}

func TestClaimAnswersDirection(t *testing.T) {
	at := time.Date(2026, 12, 22, 4, 49, 0, 0, time.UTC)
	cases := []struct {
		name  string
		claim *IssueClaimContext
		at    time.Time
		want  bool
	}{
		{"no claim", nil, at, false},
		{"no direction", &IssueClaimContext{PRNumber: 9, EvidenceAt: at.Add(time.Hour)}, time.Time{}, false},
		{"claim older than the direction", &IssueClaimContext{PRNumber: 9, MergedPR: true, EvidenceAt: at.Add(-time.Hour)}, at, false},
		{"claim at the same instant", &IssueClaimContext{PRNumber: 9, EvidenceAt: at}, at, false},
		{"undated claim", &IssueClaimContext{PRNumber: 9, MergedPR: true}, at, false},
		{"PR opened after the direction", &IssueClaimContext{PRNumber: 9, EvidenceAt: at.Add(time.Minute)}, at, true},
		{"verdict recorded after the direction", &IssueClaimContext{MergedPR: true, EvidenceAt: at.Add(time.Minute)}, at, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := claimAnswersDirection(tc.claim, tc.at); got != tc.want {
				t.Fatalf("claimAnswersDirection = %v, want %v", got, tc.want)
			}
		})
	}
}

// IssueClaim.EvidenceAt dates a scan claim by its pull request's open
// instant and a verdict claim by when the verdict was recorded, however old
// the pull request it cites; PredatesDirection orders that against a
// direction and keeps the hold of an undated claim.
func TestIssueClaimEvidenceAtAndPredatesDirection(t *testing.T) {
	opened := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	first := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	observed := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	direction := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		claim    IssueClaim
		evidence time.Time
		predates bool
	}{
		{"scan claim dates from the PR's open instant", IssueClaim{PROpenedAt: opened, FirstObservedAt: first, ObservedAt: observed}, opened, true},
		{"verdict claim dates from its record, not the cited PR", IssueClaim{Source: ClaimSourceVerdict, PROpenedAt: opened, FirstObservedAt: observed, ObservedAt: observed}, observed, false},
		{"claim without the open instant falls back to first sight", IssueClaim{FirstObservedAt: first, ObservedAt: observed}, first, true},
		{"claim with only an observation", IssueClaim{ObservedAt: observed}, observed, false},
		{"undated claim keeps its hold", IssueClaim{}, time.Time{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.claim.EvidenceAt(); !got.Equal(tc.evidence) {
				t.Fatalf("EvidenceAt = %v, want %v", got, tc.evidence)
			}
			if got := tc.claim.PredatesDirection(direction); got != tc.predates {
				t.Fatalf("PredatesDirection = %v, want %v", got, tc.predates)
			}
			if tc.claim.PredatesDirection(time.Time{}) {
				t.Fatal("no direction: nothing predates it")
			}
			if got := claimContext(tc.claim, "").EvidenceAt; !got.Equal(tc.evidence) {
				t.Fatalf("claim context EvidenceAt = %v, want %v", got, tc.evidence)
			}
		})
	}
}

// An out-of-cycle fact reads the standing direction the sweep recorded, so
// a claim release between sweeps does not drop a directed tracker back to
// its covered rest; a nil store, a PR fact and an answered direction leave
// the fact as it was.
func TestEnrichStandingDirection(t *testing.T) {
	store := stagelabels.NewStore("", stageNow)
	ref := stageengine.Ref{Owner: "acme", Repo: "widgets", Number: 64, Kind: stagelabels.IssueItem}
	direction := stageNow().Add(-time.Hour)
	facts := func() stageengine.Facts {
		return stageengine.Facts{Ref: ref, Open: true, Issue: &stageengine.IssueFacts{Bucket: stageengine.BucketActionable, RemainderCovered: true}}
	}
	if f := enrichStandingDirection(store, facts()); f.Issue.StandingDirection {
		t.Fatal("no direction on record: the fact must not invent one")
	}
	store.NoteDirection(ref.Key(), direction, false)
	f := enrichStandingDirection(store, facts())
	if !f.Issue.StandingDirection {
		t.Fatal("the recorded direction must reach the out-of-cycle fact")
	}
	if d := stageengine.DeriveIssue(f); d.Stage != stagelabels.Actionable {
		t.Fatalf("stage = %v, want 010 between sweeps", d.Stage)
	}
	if f := enrichStandingDirection(nil, facts()); f.Issue.StandingDirection {
		t.Fatal("a nil store knows no direction")
	}
	pr := stageengine.Facts{Ref: stageengine.Ref{Owner: "acme", Repo: "widgets", Number: 64, Kind: stagelabels.PRItem}, PR: &stageengine.PRFacts{}}
	if got := enrichStandingDirection(store, pr); got.Issue != nil {
		t.Fatal("a PR fact is left alone")
	}
	store.NoteDirection(ref.Key(), direction, true)
	if f := enrichStandingDirection(store, facts()); f.Issue.StandingDirection {
		t.Fatal("an answered direction no longer stands")
	}
}

// withStandingDirection without a store is the behaviour before the rule.
func TestWithStandingDirectionNilStore(t *testing.T) {
	in := withStandingDirection(IssueStageInput{Repo: "acme/widgets", Number: 64, DirectionAt: stageNow(), StandingDirection: true}, nil, "acme/widgets#64", testLogger())
	if in.StandingDirection {
		t.Fatal("a nil store must leave the row without a standing direction")
	}
}

// The reply the hive posts for a recorded decision dates the direction, and
// the cached read returns the same instant; a maintainer comment that changes
// the direction (a new decision command, an explicit withdrawal,
// hivecommons/hive#26503) voids both the text and the instant.
func TestStandingUnparkDecisionRecordDatesTheDirection(t *testing.T) {
	command := personWire(2, "Danathar", "OWNER", "/hive decision ship it in one PR", 6)
	reply := personWire(3, "hive-app[bot]", "NONE", renderLiftedParkDecisionReply("Danathar", "ship it in one PR", ""), 6)
	reply.CreatedAt = personDay(6).Add(time.Minute)
	laterMaintainer := personWire(6, "Danathar", "OWNER", "/hive decision never mind, split it in two", 9)

	t.Run("standing", func(t *testing.T) {
		server, _, _ := personCommentServer(t, []personWireComment{command, reply})
		c := newTestClient(t, server, "acme", []string{"server"})
		c.appBotLogin = "hive-app[bot]"
		issue := personCommentIssue(2, personCommentUpdated)
		for _, pass := range []string{"read", "cached"} {
			decision, at, read := c.standingUnparkDecisionRecord(context.Background(), "acme", "server", issue, nil)
			if decision != "ship it in one PR" || !at.Equal(reply.CreatedAt) || !read {
				t.Fatalf("%s: decision = %q at %v, want the reply's text and instant %v", pass, decision, at, reply.CreatedAt)
			}
		}
	})
	t.Run("voided by a later maintainer decision command", func(t *testing.T) {
		server, _, _ := personCommentServer(t, []personWireComment{command, reply, laterMaintainer})
		c := newTestClient(t, server, "acme", []string{"server"})
		c.appBotLogin = "hive-app[bot]"
		decision, at, read := c.standingUnparkDecisionRecord(context.Background(), "acme", "server", personCommentIssue(3, personCommentUpdated), nil)
		if decision != "" || !at.IsZero() || !read {
			t.Fatalf("decision = %q at %v read=%v, want an established none", decision, at, read)
		}
	})
	t.Run("an over-budget read is not an answer", func(t *testing.T) {
		server, fetches, _ := personCommentServer(t, []personWireComment{command, reply})
		c := newTestClient(t, server, "acme", []string{"server"})
		c.appBotLogin = "hive-app[bot]"
		issue := personCommentIssue(2, personCommentUpdated)
		spent := &personCommentPass{}
		decision, at, read := c.standingUnparkDecisionRecord(context.Background(), "acme", "server", issue, spent)
		if decision != "" || !at.IsZero() || read {
			t.Fatalf("decision = %q at %v read=%v, want an unread empty answer on a cache miss with no budget", decision, at, read)
		}
		if fetches.Load() != 0 {
			t.Fatalf("an over-budget read must not fetch, got %d", fetches.Load())
		}
		// Once read, a stale cache entry served over budget keeps the last
		// known direction and still says it was not read this cycle.
		if _, _, read := c.standingUnparkDecisionRecord(context.Background(), "acme", "server", issue, nil); !read {
			t.Fatal("a completed read establishes the direction")
		}
		moved := personCommentIssue(3, personCommentUpdated.Add(time.Hour))
		decision, at, read = c.standingUnparkDecisionRecord(context.Background(), "acme", "server", moved, spent)
		if decision != "ship it in one PR" || !at.Equal(reply.CreatedAt) || read {
			t.Fatalf("decision = %q at %v read=%v, want the last known direction, marked unread", decision, at, read)
		}
	})
	t.Run("the enumeration reads only an issue that wears approved-direction", func(t *testing.T) {
		server, fetches, _ := personCommentServer(t, []personWireComment{command, reply})
		c := newTestClient(t, server, "acme", []string{"server"})
		c.appBotLogin = "hive-app[bot]"
		issue := personCommentIssue(2, personCommentUpdated)
		decision, at, read := c.issueUnparkDecision(context.Background(), "acme", "server", issue, []string{"roadmap"}, nil)
		if decision != "" || !at.IsZero() || !read || fetches.Load() != 0 {
			t.Fatalf("decision = %q at %v read=%v fetches=%d: no label is an established none, with no read", decision, at, read, fetches.Load())
		}
		decision, at, read = c.issueUnparkDecision(context.Background(), "acme", "server", issue, []string{"roadmap", HumanAckLabel}, nil)
		if decision != "ship it in one PR" || !at.Equal(reply.CreatedAt) || !read {
			t.Fatalf("decision = %q at %v read=%v, want the recorded direction", decision, at, read)
		}
		if _, _, read := c.issueUnparkDecision(context.Background(), "acme", "server", personCommentIssue(3, personCommentUpdated.Add(time.Hour)), []string{HumanAckLabel}, &personCommentPass{}); read {
			t.Fatal("an over-budget read on a labelled issue leaves the direction unknown")
		}
	})
	t.Run("a failed read is not an answer", func(t *testing.T) {
		server, _, _ := personCommentServer(t, []personWireComment{command, reply})
		c := newTestClient(t, server, "acme", []string{"server"})
		server.Close()
		if decision, at, read := c.standingUnparkDecisionRecord(context.Background(), "acme", "server", personCommentIssue(2, personCommentUpdated), nil); decision != "" || !at.IsZero() || read {
			t.Fatalf("decision = %q at %v read=%v, want an unread empty answer when the read fails", decision, at, read)
		}
	})
	t.Run("no comments, no client", func(t *testing.T) {
		server, _, _ := personCommentServer(t, nil)
		live := newTestClient(t, server, "acme", []string{"server"})
		if decision, at, read := live.standingUnparkDecisionRecord(context.Background(), "acme", "server", personCommentIssue(0, personCommentUpdated), nil); decision != "" || !at.IsZero() || !read {
			t.Fatalf("decision = %q at %v read=%v: an issue with no comments is an established none", decision, at, read)
		}
		var c *Client
		if decision, at, read := c.standingUnparkDecisionRecord(context.Background(), "acme", "server", personCommentIssue(2, personCommentUpdated), nil); decision != "" || !at.IsZero() || read {
			t.Fatalf("decision = %q at %v read=%v: a nil client reads nothing", decision, at, read)
		}
	})
}

// IssueChurn.Since keeps only the pull requests opened after the direction,
// in every state; a record with no open instant predates the field and
// counts as before; no direction leaves the churn as it is.
func TestIssueChurnSinceCountsOnlyPullRequestsOpenedAfter(t *testing.T) {
	at := time.Date(2026, 12, 22, 4, 49, 0, 0, time.UTC)
	rec := func(n int, opened time.Time) IssuePRRecord {
		return IssuePRRecord{Repo: "acme/widgets", Issue: 64, PRNumber: n, PROpenedAt: opened}
	}
	churn := IssueChurn{Repo: "acme/widgets", Issue: 64,
		Open:           []IssuePRRecord{rec(1, at.Add(-time.Hour)), rec(2, at.Add(time.Hour))},
		Merged:         []IssuePRRecord{rec(3, at.Add(-time.Hour)), rec(4, at.Add(-2*time.Hour)), rec(5, at.Add(time.Minute))},
		ClosedUnmerged: []IssuePRRecord{rec(6, time.Time{}), rec(7, at), rec(8, at.Add(time.Hour)), rec(9, at.Add(2*time.Hour))},
	}
	if !churn.NeedsHumanTriage() {
		t.Fatal("fixture: the whole history is over the threshold")
	}
	since := churn.Since(at)
	if since.Repo != churn.Repo || since.Issue != churn.Issue {
		t.Fatalf("Since must keep the issue identity: %+v", since)
	}
	numbers := func(records []IssuePRRecord) string {
		var out []string
		for _, r := range records {
			out = append(out, strconv.Itoa(r.PRNumber))
		}
		return strings.Join(out, ",")
	}
	if got := numbers(since.Open) + "|" + numbers(since.Merged) + "|" + numbers(since.ClosedUnmerged); got != "2|5|8,9" {
		t.Fatalf("Since kept %q, want only the pull requests opened after the direction (2|5|8,9)", got)
	}
	if !since.NeedsHumanTriage() {
		t.Fatal("two pull requests closed unmerged after the direction are churn again")
	}
	if got := churn.Since(at.Add(90 * time.Minute)); got.NeedsHumanTriage() {
		t.Fatalf("one pull request after a later direction is not churn: %+v", got)
	}
	if got := churn.Since(time.Time{}); len(got.Open) != 2 || len(got.Merged) != 3 || len(got.ClosedUnmerged) != 4 {
		t.Fatalf("no direction must leave the churn unchanged: %+v", got)
	}
	// The scan carries the open instant from the claim onto the record.
	history := prHistoryFromClaims([]IssueClaim{{Repo: "acme/widgets", Issue: 64, PRNumber: 5, PROpenedAt: at}}, PRStateMerged, at.Add(time.Hour))
	if len(history) != 1 || !history[0].PROpenedAt.Equal(at) {
		t.Fatalf("history = %+v, want the pull request's open instant carried over", history)
	}
}

// The review finding on #26001: the direction's date comes from a comment
// read that shares a small per-repository budget. A cycle in which that read
// is over budget (or fails) carries no date; booking it as "no direction"
// erased the standing direction and flapped the tracker back to 040. An
// unread row keeps the direction on record, and the claim it carries can
// still answer it; only a row that established "none" clears it.
func TestSyncIssueStageLabels_UnreadDirectionKeepsTheOneOnRecord(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	key := stagelabels.Key("acme/widgets", 64)
	direction := stageNow().Add(-30 * time.Minute)
	result := directedTracker(t, fake, direction, direction.Add(-48*time.Hour))
	syncSeeded(t, fake, c, result, store, stageNow())
	if rec, _ := store.Get(key); rec.Stage != stagelabels.Actionable {
		t.Fatalf("fixture: store stage = %v, want 010", rec.Stage)
	}

	// The next cycle's comment read is over budget: no date, not read.
	item := &result.Issues.Items[0]
	item.Labels = []string{stagelabels.Actionable.Label(), HumanAckLabel}
	item.UnparkDecision, item.UnparkDecisionAt, item.UnparkDecisionRead = "", time.Time{}, false
	fake.mu.Lock()
	fake.added, fake.removed = map[int][]string{}, map[int][]string{}
	fake.mu.Unlock()
	syncSeeded(t, fake, c, result, store, stageNow().Add(time.Hour))
	rec, _ := store.Get(key)
	if rec.Stage != stagelabels.Actionable || !rec.StandingDirectionAt().Equal(direction) {
		t.Fatalf("stage = %v direction = %v, want the direction kept and the tracker still 010", rec.Stage, rec.DirectionAt)
	}
	fake.mu.Lock()
	writes := len(fake.added[64]) + len(fake.removed[64])
	fake.mu.Unlock()
	if writes != 0 {
		t.Fatal("an unread cycle must not flap the stage label")
	}

	// Still unread, but a PR opened after the recorded direction now claims
	// the issue: it answers the direction on record.
	item.ClaimContext = &IssueClaimContext{PRNumber: 71, PRURL: "https://x/pr/71", Reference: true, MergedPR: true, EvidenceAt: direction.Add(10 * time.Minute)}
	syncSeeded(t, fake, c, result, store, stageNow().Add(2*time.Hour))
	rec, _ = store.Get(key)
	if rec.Stage != stagelabels.CoveredByPR || !rec.DirectionAnsweredAt.Equal(direction) {
		t.Fatalf("stage = %v answered = %v, want the recorded direction answered and the 040 rest", rec.Stage, rec.DirectionAnsweredAt)
	}
}

// A row that established the issue carries no direction any more (a
// maintainer commented after it) does clear the one on record.
func TestSyncIssueStageLabels_EstablishedNoDirectionClearsTheRecord(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	key := stagelabels.Key("acme/widgets", 64)
	direction := stageNow().Add(-30 * time.Minute)
	result := directedTracker(t, fake, direction, direction.Add(-48*time.Hour))
	syncSeeded(t, fake, c, result, store, stageNow())

	item := &result.Issues.Items[0]
	item.Labels = []string{stagelabels.Actionable.Label(), HumanAckLabel}
	item.UnparkDecision, item.UnparkDecisionAt, item.UnparkDecisionRead = "", time.Time{}, true
	syncSeeded(t, fake, c, result, store, stageNow().Add(time.Hour))
	rec, _ := store.Get(key)
	if rec.Stage != stagelabels.CoveredByPR || !rec.DirectionAt.IsZero() {
		t.Fatalf("stage = %v direction = %v, want the withdrawn direction cleared and the tracker rested", rec.Stage, rec.DirectionAt)
	}
}
