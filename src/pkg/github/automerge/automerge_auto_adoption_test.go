package automerge

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The trigger matrix behind automatic adoption (hivecommons/hive#15565,
// #15566, #15609, #15312: PRs by an offline clanker sat at 072 —
// conflicting, changes requested, an optional check red, a fork hive
// cannot update — until the operator clicked Adopt now). Every 072 reason
// the nudge fires for × the author's presence × whether a new head landed,
// asserting adopt vs wait through the real sweep (ApplyStageLabels), with
// the default 15m offline wait.
func TestAutoAdoptionTriggerMatrix(t *testing.T) {
	// optionalRed is the lane snapshot for an optional check red on the
	// head: the engine derives optional-check-failing:<name> from the check
	// digest, not from the recorded lane reason.
	const optionalRed = "optional-check-failing:overlayfs-exec-guard"
	reasons := []string{
		"conflicting",
		contributorLaneReasonChangesRequested,
		optionalRed,
		"required-check-failing:changelog-fragment-guard",
		autoMergeReasonForkNotEditable,
	}
	type presenceCase struct {
		name string
		// presence is the author's live presence read after the nudge;
		// lastSeenAfterNudge is the heartbeat offset (0 = none).
		online             bool
		lastSeenAfterNudge time.Duration
		// adoptAt16m / adoptAt31m: adopted when the sweep runs 16m / 31m
		// after the nudge with the same head.
		adoptAt16m, adoptAt31m bool
	}
	presences := []presenceCase{
		// Online clanker: the 2h online grace holds (it may be mid-fix).
		{name: "online", online: true},
		// Offline since the nudge: adopted once the 15m wait is out.
		{name: "offline", adoptAt16m: true, adoptAt31m: true},
		// Acknowledged — a heartbeat (reconnect, queued task completing) 5m
		// after the nudge — buys one window, not a sliding one: not yet at
		// 16m, adopted by 31m.
		{name: "acknowledged", lastSeenAfterNudge: 5 * time.Minute, adoptAt31m: true},
	}
	for _, reason := range reasons {
		for _, pc := range presences {
			for _, headMoved := range []bool{false, true} {
				name := reason + "/" + pc.name
				if headMoved {
					name += "/head-moved"
				}
				t.Run(name, func(t *testing.T) {
					policy := adoptPolicy()
					h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, policy)
					defer done()
					start := h.clock.at
					h.sink.presence = &ContributorPresence{Registered: true, Online: pc.online}
					laneReason := reason
					if reason == optionalRed {
						laneReason = "queued"
						h.e.noteStageRedChecks("acme", "widget", 7, "aaa", []string{"overlayfs-exec-guard"})
					}
					h.observe(adoptPR(7, "aaa"), laneReason)
					if len(nudgeComments(h.api)) != 1 {
						t.Fatalf("no nudge for %q: %v", reason, h.api.comments)
					}
					labels := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
					p := ContributorPresence{Registered: true, Online: pc.online}
					if pc.lastSeenAfterNudge > 0 {
						p.LastSeen = start.Add(pc.lastSeenAfterNudge)
					}
					h.sink.presence = &p
					head := "aaa"
					if headMoved {
						// The clanker pushed: the hive never adopts a PR
						// whose author is pushing; the clock restarts.
						head = "bbb"
					}
					for _, step := range []struct {
						at    time.Duration
						adopt bool
					}{{16 * time.Minute, pc.adoptAt16m}, {31 * time.Minute, pc.adoptAt31m}} {
						h.api.reset()
						h.clock.at = start.Add(step.at)
						if reason == optionalRed {
							// The lane re-reports the red optional check on
							// every sweep; the note is consumed by each pass.
							h.e.noteStageRedChecks("acme", "widget", 7, head, []string{"overlayfs-exec-guard"})
						}
						h.observe(adoptPR(7, head, labels...), laneReason)
						want := step.adopt
						if headMoved {
							// The new head is nudged afresh on the 16m sweep;
							// 15m later it is adopted unless the clanker is
							// online.
							want = step.at > 16*time.Minute && !pc.online
						}
						got := len(h.adopt.pulls) > 0 || len(adoptionComments(h.api)) > 0
						if got != want {
							t.Fatalf("at +%v adopted=%v want %v (pulls=%d comments=%v)", step.at, got, want, len(h.adopt.pulls), h.api.comments)
						}
						if got {
							if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonOffline) {
								t.Fatalf("adoption note: %v", c)
							}
							break
						}
					}
				})
			}
		}
	}
}

// Regression for the three example rows (hive's spoke, 2026-10-29): each
// nudged once at its head, author registered and offline 13m, with a
// heartbeat (acknowledgement) just after the nudge. Under the old clock
// the heartbeat restarted the 15m wait and the operator had to click; the
// one predicate says adoption is due 15m after the nudge-capped heartbeat.
func TestAutoAdoptionExampleRows(t *testing.T) {
	now := time.Date(2026, 10, 29, 22, 48, 0, 0, time.UTC)
	nudged := now.Add(-13 * time.Minute)
	clock := StageLabelPolicy{}.AdoptionClock()
	for _, tc := range []struct {
		pr   int
		head string
	}{{15565, "1f5a879f"}, {15566, "7336cd99"}, {15609, "4cd8b23c"}} {
		rec := stagelabels.Record{NudgeHead: tc.head, NudgeCount: 1, FirstNudgeAt: nudged, LastNudgeAt: nudged}
		// The clanker pinged once right after the nudge, then went quiet.
		p := ContributorPresence{Registered: true, LastSeen: nudged.Add(time.Minute)}
		v := AutoAdoption(rec, tc.head, clock, now, p, true)
		if !v.Running || v.Due || v.Reason != AdoptReasonOffline || !v.At.Equal(nudged.Add(16*time.Minute)) {
			t.Fatalf("#%d at 13m: %+v", tc.pr, v)
		}
		if v = AutoAdoption(rec, tc.head, clock, now.Add(3*time.Minute), p, true); !v.Due {
			t.Fatalf("#%d not due at 16m: %+v", tc.pr, v)
		}
		// A heartbeat long after the nudge cannot push the wait past one
		// window: still due at nudge+30m.
		late := ContributorPresence{Registered: true, LastSeen: nudged.Add(29 * time.Minute)}
		if v = AutoAdoption(rec, tc.head, clock, nudged.Add(30*time.Minute), late, true); !v.Due {
			t.Fatalf("#%d: late heartbeat extended the wait: %+v", tc.pr, v)
		}
		// Head moved: nothing until the new head is nudged.
		if v = AutoAdoption(rec, "newhead", clock, now.Add(time.Hour), p, true); v.Running || v.Due {
			t.Fatalf("#%d: moved head judged: %+v", tc.pr, v)
		}
	}
	// "queued" is a registered relay's queue, not its presence: a nudge
	// answered with mode queued by an offline relay records NudgeOnline
	// false, so without a presence source the offline grace applies.
	store := stagelabels.NewStore("", func() time.Time { return now })
	store.Observe("hivecommons/hive#15566", stagelabels.ReturnedToContributor, "conflicting")
	store.MarkNudged("hivecommons/hive#15566", "7336cd99", 1, false, nudged)
	rec, _ := store.Get("hivecommons/hive#15566")
	if v := AutoAdoption(rec, "7336cd99", clock, nudged.Add(15*time.Minute), ContributorPresence{}, false); !v.Due || v.Reason != AdoptReasonGrace {
		t.Fatalf("no-presence offline grace: %+v", v)
	}
	// Trigger names on the adoption log line.
	if got := adoptionTrigger(AdoptReasonOffline, "conflicting"); got != "automatic:conflicting" {
		t.Fatalf("trigger %q", got)
	}
	if got := adoptionTrigger(AdoptReasonOperatorForced, "conflicting"); got != AdoptTriggerForced {
		t.Fatalf("forced trigger %q", got)
	}
}

// askedVerdict is the review swarm's changes_requested verdict the
// author-reply tests send PR 7 back for: the only 072 the hold applies to.
var askedVerdict = ContributorLaneVerdict{Configured: true, Verdict: "changes_requested", HumanSummaries: []string{"rename the flag"}}

// authorReplyApprovedVerdict is an approving verdict on the head.
var authorReplyApprovedVerdict = ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}

// observeAsked is observe with the swarm's verdict v noted on PR 7 for the
// pass, as the contributor lane notes it.
func (h *adoptHarness) observeAsked(pr *gh.PullRequest, reason string, v ContributorLaneVerdict) StageLabelResult {
	h.t.Helper()
	h.e.noteStageVerdict("acme", "widget", pr.GetNumber(), v)
	return h.observe(pr, reason)
}

// passAt runs one sweep at nudged+at over PR 7 at head with labels.
func (h *adoptHarness) passAt(nudged time.Time, at time.Duration, head string, labels []string, reason string, v ContributorLaneVerdict) {
	h.t.Helper()
	h.api.reset()
	h.clock.at = nudged.Add(at)
	h.observeAsked(adoptPR(7, head, labels...), reason, v)
}

// authorReplyPR nudges the harness's PR 7 at head "aaa" for the review's
// requested changes, with its author's relay registered and offline:
// automatic adoption comes due 16 minutes later
// (TestAutoAdoptionTriggerMatrix). It returns the nudge time.
func authorReplyPR(t *testing.T, h *adoptHarness) time.Time {
	t.Helper()
	h.sink.presence = &ContributorPresence{Registered: true, Online: false}
	nudged := h.clock.at
	h.observeAsked(adoptPR(7, "aaa"), contributorLaneReasonChangesRequested, askedVerdict)
	if len(nudgeComments(h.api)) != 1 {
		t.Fatalf("no nudge: %v", h.api.comments)
	}
	return nudged
}

// parkAuthorReply runs the due pass (+16m) and the parking pass (+17m) for
// PR 7 at "aaa" and fails unless the head is held and parked.
func parkAuthorReply(t *testing.T, h *adoptHarness, nudged time.Time) {
	t.Helper()
	h.passAt(nudged, 16*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	h.passAt(nudged, 17*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if h.adopted() || rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.LaneReasonAuthorRepliedAfterNudge {
		t.Fatalf("not parked: adopted=%v stage=%v reason=%q", h.adopted(), rec.Stage, rec.Reason)
	}
}

// prComment is a GET issues/7/comments or pulls/7/comments entry by login
// (GitHub user type typ) at at.
func prComment(id int64, login, typ string, at time.Time) map[string]any {
	return map[string]any{"id": id, "body": "the finding does not apply here; please merge as is", "created_at": at.Format(time.RFC3339), "user": map[string]any{"login": login, "type": typ}}
}

// prReview is a GET pulls/7/reviews entry by login in state at at.
func prReview(id int64, login, typ, state string, at time.Time) map[string]any {
	return map[string]any{"id": id, "state": state, "body": "the finding does not apply here", "submitted_at": at.Format(time.RFC3339), "user": map[string]any{"login": login, "type": typ}}
}

func (h *adoptHarness) setPRComments(comments ...map[string]any) {
	h.adopt.mu.Lock()
	defer h.adopt.mu.Unlock()
	h.adopt.issueComments = map[int][]map[string]any{7: comments}
}

func (h *adoptHarness) setPRReviews(reviews ...map[string]any) {
	h.adopt.mu.Lock()
	defer h.adopt.mu.Unlock()
	h.adopt.prReviews = map[int][]map[string]any{7: reviews}
}

func (h *adoptHarness) setPRReviewComments(comments ...map[string]any) {
	h.adopt.mu.Lock()
	defer h.adopt.mu.Unlock()
	h.adopt.prReviewComments = map[int][]map[string]any{7: comments}
}

func (h *adoptHarness) prCommentReads() int {
	h.adopt.mu.Lock()
	defer h.adopt.mu.Unlock()
	return h.adopt.commentReadsOf[7]
}

func (h *adoptHarness) prReviewReads() (reviews, threads int) {
	h.adopt.mu.Lock()
	defer h.adopt.mu.Unlock()
	return h.adopt.prReviewReadsOf[7], h.adopt.prReviewCommentReadsOf[7]
}

func (h *adoptHarness) adopted() bool {
	return len(h.adopt.pulls) > 0 || len(adoptionComments(h.api)) > 0
}

// decisionEntries are the 085 entry comments posted this pass.
func decisionEntries(api *stageAPI) []string {
	var out []string
	for _, c := range api.comments {
		if strings.HasPrefix(c, stagelabels.DecisionCommentMarker) {
			out = append(out, c)
		}
	}
	return out
}

var authorReplyAt072 = []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
var authorReplyAt085 = []string{"stage/085-needs-decision", "role/contributor", "author/clanker"}

// A contributor PR at 072 for the review's requested changes, nudged, head
// unchanged, its author offline, and the author answered the review in a
// comment after the nudge: when adoption comes due the hive does not
// adopt. The next pass parks the PR at 085 with the author-replied reason
// and posts one entry comment saying so; later passes keep it there
// without posting again or listing the PR's comments again. The author's
// login matches in any case, and a reply in a comment costs no review read.
func TestAutoAdoptionAuthorReplyParksAt085(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	nudged := authorReplyPR(t, h)
	key := stageKey("acme", "widget", 7)
	store := h.e.stageStoreOrShared()
	h.setPRComments(
		prComment(1, "ci-helper[bot]", "Bot", nudged.Add(2*time.Minute)),
		prComment(2, "MALLORY", "User", nudged.Add(5*time.Minute)),
	)

	// Due: the comments are read, nothing is adopted, the head is held.
	before := h.prCommentReads()
	h.passAt(nudged, 16*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if h.adopted() {
		t.Fatalf("adopted although the author replied after the nudge: pulls=%d comments=%v", len(h.adopt.pulls), h.api.comments)
	}
	if h.prCommentReads() == before {
		t.Fatal("PR comments not read on the due pass")
	}
	if reviews, threads := h.prReviewReads(); reviews != 0 || threads != 0 {
		t.Fatalf("reviews read after a reply was found in the comments: reviews=%d threads=%d", reviews, threads)
	}
	if rec, _ := store.Get(key); !rec.AuthorReplied("aaa") || !rec.AuthorRepliedAt.Equal(h.clock.at) || rec.AuthorRepliedChangesBy != "" {
		t.Fatalf("reply not recorded for the head: %+v", rec)
	}

	// The next pass writes 085 with the reason and posts one entry comment.
	h.passAt(nudged, 17*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if !containsLabel(h.addedLabels(), "stage/085-needs-decision") {
		t.Fatalf("not parked at 085: added=%v removed=%v", h.api.added, h.api.removed)
	}
	if rec, _ := store.Get(key); rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.LaneReasonAuthorRepliedAfterNudge {
		t.Fatalf("record after the park: stage=%v reason=%q", rec.Stage, rec.Reason)
	}
	if h.adopted() {
		t.Fatalf("adopted on the parking pass: %v", h.api.comments)
	}
	entries := decisionEntries(h.api)
	if len(entries) != 1 || !strings.Contains(entries[0], "replied on the PR after the hive sent it back") || !strings.Contains(entries[0], "a maintainer decides") || !strings.Contains(entries[0], "**Adopt now**") {
		t.Fatalf("085 entry comment: %v", h.api.comments)
	}

	// Parked: later passes keep 085, adopt nothing, post nothing more and
	// do not list the PR's comments again (the first 085 pass's own
	// adoption-marker scan and entry upsert, once per head, are counted).
	reads := h.prCommentReads()
	for _, at := range []time.Duration{30 * time.Minute, 45 * time.Minute} {
		h.passAt(nudged, at, "aaa", authorReplyAt085, contributorLaneReasonChangesRequested, askedVerdict)
		if h.adopted() || len(decisionEntries(h.api)) != 0 {
			t.Fatalf("parked PR at +%v: adopted=%v comments=%v", at, h.adopted(), h.api.comments)
		}
		if rec, _ := store.Get(key); rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.LaneReasonAuthorRepliedAfterNudge {
			t.Fatalf("park lost at +%v: stage=%v reason=%q", at, rec.Stage, rec.Reason)
		}
	}
	if got := h.prCommentReads(); got != reads {
		t.Fatalf("parked PR's comments listed again: %d reads, want %d", got, reads)
	}
}

// The park holds on its head whatever the lanes read meanwhile: a pass
// whose opinion is no longer 072 (checks re-running on an approved head
// read 060) keeps 085 with the reason instead of dropping it and parking
// again on the next 072 pass.
func TestAutoAdoptionAuthorReplyParkHoldsWhateverTheLaneReads(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	nudged := authorReplyPR(t, h)
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
	parkAuthorReply(t, h, nudged)

	h.passAt(nudged, 20*time.Minute, "aaa", authorReplyAt085, "check-pending", authorReplyApprovedVerdict)
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.LaneReasonAuthorRepliedAfterNudge {
		t.Fatalf("park dropped on a pass reading another stage: stage=%v reason=%q added=%v removed=%v", rec.Stage, rec.Reason, h.api.added, h.api.removed)
	}
	if containsLabel(h.api.removed, "stage/085-needs-decision") || h.adopted() {
		t.Fatalf("park label removed or adopted: removed=%v comments=%v", h.api.removed, h.api.comments)
	}
}

// Only the PR author's own reply after the nudge holds the adoption, in a
// comment, a review or a review-thread comment: none at all, the author's
// reply from before the nudge, and a reply after it by a bot, the hive's
// App or another person each leave the adoption to fire as it does today.
// The reviews are read only when the comments show no reply, and the
// review threads only when neither does.
func TestAutoAdoptionAuthorReplyOnlyTheAuthorAfterTheNudge(t *testing.T) {
	type replies struct{ comments, reviews, threads []map[string]any }
	for _, tc := range []struct {
		name    string
		replies func(nudged time.Time) replies
		parked  bool
		// readsReviews / readsThreads: the review and review-thread lists
		// are read on the due pass.
		readsReviews, readsThreads bool
	}{
		{"no reply", func(time.Time) replies { return replies{} }, false, true, true},
		{"author comment before the nudge", func(n time.Time) replies {
			return replies{comments: []map[string]any{prComment(1, "mallory", "User", n.Add(-time.Hour))}}
		}, false, true, true},
		{"bot comment after the nudge", func(n time.Time) replies {
			return replies{comments: []map[string]any{prComment(1, "ci-helper[bot]", "Bot", n.Add(5*time.Minute))}}
		}, false, true, true},
		{"hive app comment after the nudge", func(n time.Time) replies {
			return replies{comments: []map[string]any{prComment(1, testHiveAppBotLogin, "Bot", n.Add(5*time.Minute))}}
		}, false, true, true},
		{"another person's comment after the nudge", func(n time.Time) replies {
			return replies{comments: []map[string]any{prComment(1, "contrib2", "User", n.Add(5*time.Minute))}}
		}, false, true, true},
		{"author review before the nudge", func(n time.Time) replies {
			return replies{reviews: []map[string]any{prReview(1, "mallory", "User", "COMMENTED", n.Add(-time.Hour))}}
		}, false, true, true},
		{"another person's review after the nudge", func(n time.Time) replies {
			return replies{reviews: []map[string]any{prReview(1, "contrib2", "User", "COMMENTED", n.Add(5*time.Minute))}}
		}, false, true, true},
		{"author review-thread comment before the nudge", func(n time.Time) replies {
			return replies{threads: []map[string]any{prComment(1, "mallory", "User", n.Add(-time.Hour))}}
		}, false, true, true},
		{"bot review-thread comment after the nudge", func(n time.Time) replies {
			return replies{threads: []map[string]any{prComment(1, "ci-helper[bot]", "Bot", n.Add(5*time.Minute))}}
		}, false, true, true},
		{"author comment after the nudge", func(n time.Time) replies {
			return replies{comments: []map[string]any{prComment(1, "mallory", "User", n.Add(5*time.Minute))}}
		}, true, false, false},
		{"author review after the nudge", func(n time.Time) replies {
			return replies{reviews: []map[string]any{prReview(1, "mallory", "User", "COMMENTED", n.Add(5*time.Minute))}}
		}, true, true, false},
		{"author review-thread comment after the nudge", func(n time.Time) replies {
			return replies{threads: []map[string]any{prComment(1, "Mallory", "User", n.Add(5*time.Minute))}}
		}, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
			defer done()
			nudged := authorReplyPR(t, h)
			r := tc.replies(nudged)
			h.setPRComments(r.comments...)
			h.setPRReviews(r.reviews...)
			h.setPRReviewComments(r.threads...)
			h.passAt(nudged, 16*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
			if got := h.adopted(); got == tc.parked {
				t.Fatalf("adopted=%v, want %v (pulls=%d comments=%v)", got, !tc.parked, len(h.adopt.pulls), h.api.comments)
			}
			if !tc.parked {
				if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonOffline) {
					t.Fatalf("adoption note: %v", c)
				}
			}
			if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); rec.AuthorReplied("aaa") != tc.parked {
				t.Fatalf("reply recorded=%v, want %v", rec.AuthorReplied("aaa"), tc.parked)
			}
			if reviews, threads := h.prReviewReads(); (reviews > 0) != tc.readsReviews || (threads > 0) != tc.readsThreads {
				t.Fatalf("reads: reviews=%d threads=%d, want reviews read=%v threads read=%v", reviews, threads, tc.readsReviews, tc.readsThreads)
			}
		})
	}
}

// Only a PR sent back for the review's requested changes is held: one at
// 072 for a red check on an approved head adopts as today, author reply
// or not, and nothing is recorded.
func TestAutoAdoptionAuthorReplyOnlyForReviewAsks(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	const red = "required-check-failing:unit"
	h.sink.presence = &ContributorPresence{Registered: true, Online: false}
	nudged := h.clock.at
	h.observeAsked(adoptPR(7, "aaa"), red, authorReplyApprovedVerdict)
	if len(nudgeComments(h.api)) != 1 {
		t.Fatalf("no nudge: %v", h.api.comments)
	}
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
	h.passAt(nudged, 16*time.Minute, "aaa", authorReplyAt072, red, authorReplyApprovedVerdict)
	if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonOffline) {
		t.Fatalf("red-CI 072 not adopted as today: pulls=%d comments=%v", len(h.adopt.pulls), h.api.comments)
	}
	if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); rec.AuthorReplied("aaa") {
		t.Fatalf("reply recorded on a red-CI 072: %+v", rec)
	}
}

// A person's change request standing on the held head is kept with the
// hold: the park's reason says so and the entry comment does not offer
// merging as is. With the decision store wired, that standing request is
// still no answer, so the head stays parked; a new change request on the
// head from another maintainer (a GitHub changes-requested review) is a
// direction: the park lifts and, the author still offline, the hive adopts.
func TestAutoAdoptionAuthorReplyOverPersonChangeRequest(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	h.e.humanChangeRequests = review.NewHumanChangeRequests("")
	nudged := authorReplyPR(t, h)
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
	h.e.noteStageHumanChangeRequest("acme", "widget", 7, "aaa", "maint1")
	h.passAt(nudged, 16*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	h.passAt(nudged, 17*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if h.adopted() || rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.AuthorRepliedReason(true) || rec.AuthorRepliedChangesBy != "maint1" {
		t.Fatalf("park over a person's change request: adopted=%v stage=%v reason=%q changes_by=%q", h.adopted(), rec.Stage, rec.Reason, rec.AuthorRepliedChangesBy)
	}
	if entries := decisionEntries(h.api); len(entries) != 1 || !strings.Contains(entries[0], "not on offer while `maint1`'s change request stands") {
		t.Fatalf("085 entry comment: %v", h.api.comments)
	}

	h.passAt(nudged, 18*time.Minute, "aaa", authorReplyAt085, contributorLaneReasonChangesRequested, askedVerdict)
	if rec, _ = h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); h.adopted() || rec.Stage != stagelabels.NeedsDecision {
		t.Fatalf("the change request that stood at the hold released it: adopted=%v stage=%v", h.adopted(), rec.Stage)
	}

	h.e.noteStageHumanChangeRequest("acme", "widget", 7, "aaa", "maint2")
	for _, at := range []time.Duration{19 * time.Minute, 20 * time.Minute} {
		labels := authorReplyAt085
		if at > 19*time.Minute {
			labels = authorReplyAt072
		}
		h.passAt(nudged, at, "aaa", labels, contributorLaneReasonChangesRequested, askedVerdict)
		if h.adopted() {
			break
		}
	}
	if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonOffline) {
		t.Fatalf("a new change request did not lift the hold: pulls=%d comments=%v", len(h.adopt.pulls), h.api.comments)
	}
}

// When the review verdict on the head is not known (the first pass after a
// restart, a drained detail), a 072 whose own reason is the review's
// changes request still counts as the review's asks: the replies are read
// and the author's reply parks it.
func TestAutoAdoptionAuthorReplyVerdictUnknownChangesRequested(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	h.sink.presence = &ContributorPresence{Registered: true, Online: false}
	nudged := h.clock.at
	h.observe(adoptPR(7, "aaa"), contributorLaneReasonChangesRequested)
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
	h.api.reset()
	h.clock.at = nudged.Add(16 * time.Minute)
	h.observe(adoptPR(7, "aaa", authorReplyAt072...), contributorLaneReasonChangesRequested)
	if h.adopted() {
		t.Fatalf("adopted with no verdict known although the 072 is the review's: %v", h.api.comments)
	}
	if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); !rec.AuthorReplied("aaa") {
		t.Fatalf("reply not recorded: %+v", rec)
	}
}

// When the verdict is not known and the 072's reason does not say it is the
// review's (here a red check), an author reply defers the adoption, logged
// once per head and with nothing recorded, until a pass knows the verdict:
// then a verdict that does not ask for changes adopts as before.
func TestAutoAdoptionAuthorReplyVerdictUnknownDefers(t *testing.T) {
	const red, line = "required-check-failing:unit", "the review verdict on the head is not known yet"
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	var logs bytes.Buffer
	h.e.logger = slog.New(slog.NewTextHandler(&logs, nil))
	h.sink.presence = &ContributorPresence{Registered: true, Online: false}
	nudged := h.clock.at
	h.observe(adoptPR(7, "aaa"), red)
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
	for _, at := range []time.Duration{16 * time.Minute, 17 * time.Minute} {
		h.api.reset()
		h.clock.at = nudged.Add(at)
		h.observe(adoptPR(7, "aaa", authorReplyAt072...), red)
		if h.adopted() {
			t.Fatalf("adopted at +%v with an author reply and no verdict known: %v", at, h.api.comments)
		}
	}
	if n := strings.Count(logs.String(), line); n != 1 {
		t.Fatalf("deferral logged %d times, want once per head:\n%s", n, logs.String())
	}
	if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); rec.AuthorReplied("aaa") {
		t.Fatalf("a deferral recorded a reply: %+v", rec)
	}
	h.passAt(nudged, 18*time.Minute, "aaa", authorReplyAt072, red, authorReplyApprovedVerdict)
	if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonOffline) {
		t.Fatalf("not adopted once the verdict was known: pulls=%d comments=%v", len(h.adopt.pulls), h.api.comments)
	}
}

// A "no reply" read is kept per head with its time: a due adoption that
// keeps deferring further down (here the diff fence cannot read the files)
// does not re-read every list in full each sweep. The comments and the
// review-thread comments are read again only since the last read, the
// reviews only after authorReplyReviewsReread, and a reply posted later is
// still found and parks the head.
func TestAutoAdoptionAuthorReplyNoReplyReadsOnlyWhatIsNew(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	nudged := authorReplyPR(t, h)
	h.adopt.mu.Lock()
	h.adopt.failPRFiles = true
	h.adopt.mu.Unlock()
	reads := func() (comments, threads []string, reviews int) {
		h.adopt.mu.Lock()
		defer h.adopt.mu.Unlock()
		return append([]string(nil), h.adopt.commentSincesOf[7]...), append([]string(nil), h.adopt.prReviewCommentSincesOf[7]...), h.adopt.prReviewReadsOf[7]
	}
	full := func(sinces []string) int {
		n := 0
		for _, s := range sinces {
			if s == "" {
				n++
			}
		}
		return n
	}

	h.passAt(nudged, 16*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if h.adopted() {
		t.Fatalf("adopted with the files unreadable: %v", h.api.comments)
	}
	comments0, threads0, reviews0 := reads()
	if reviews0 != 1 || len(threads0) != 1 || threads0[0] != "" || full(comments0) == 0 {
		t.Fatalf("first read not full: comments=%q threads=%q reviews=%d", comments0, threads0, reviews0)
	}
	if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); rec.AuthorReplyCheckedHead != "aaa" || !rec.AuthorReplyCheckedAt.Equal(h.clock.at) || !rec.AuthorReplyReviewsAt.Equal(h.clock.at) {
		t.Fatalf("no-reply read not recorded: %+v", rec)
	}

	for _, at := range []time.Duration{17 * time.Minute, 20 * time.Minute} {
		h.passAt(nudged, at, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
		if h.adopted() {
			t.Fatalf("adopted at +%v with the files unreadable: %v", at, h.api.comments)
		}
	}
	comments1, threads1, reviews1 := reads()
	if reviews1 != 1 {
		t.Fatalf("reviews re-read inside %v: %d reads", authorReplyReviewsReread, reviews1)
	}
	if full(comments1) != full(comments0) || len(comments1)-len(comments0) != 2 {
		t.Fatalf("comments re-read in full: before=%q after=%q", comments0, comments1)
	}
	if len(threads1) != 3 || threads1[1] == "" || threads1[2] == "" {
		t.Fatalf("review-thread comments re-read in full: %q", threads1)
	}

	h.passAt(nudged, 27*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if _, _, reviews2 := reads(); reviews2 != 2 {
		t.Fatalf("reviews not re-read after %v: %d reads", authorReplyReviewsReread, reviews2)
	}

	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(28*time.Minute)))
	h.passAt(nudged, 29*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); h.adopted() || !rec.AuthorReplied("aaa") {
		t.Fatalf("a reply posted after a no-reply read did not hold the head: adopted=%v %+v", h.adopted(), rec)
	}
}

// A new commit from the author restarts the clock as today, and the held
// head's reply does not carry over: the author replied, the head was held,
// then the author pushed. The new head is nudged afresh, and the earlier
// comment (before that nudge) does not hold it, so it is adopted once the
// offline wait after the new nudge is out.
func TestAutoAdoptionAuthorReplyNewHeadRestartsClock(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	nudged := authorReplyPR(t, h)
	key := stageKey("acme", "widget", 7)
	store := h.e.stageStoreOrShared()
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))

	h.passAt(nudged, 16*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if h.adopted() {
		t.Fatalf("adopted although the author replied: %v", h.api.comments)
	}

	// The author pushes: the new head is nudged, nothing is adopted.
	h.passAt(nudged, 20*time.Minute, "bbb", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if h.adopted() {
		t.Fatalf("adopted on the new head's first pass: %v", h.api.comments)
	}
	rec, _ := store.Get(key)
	if rec.NudgeHead != "bbb" || !rec.NudgeStart().Equal(h.clock.at) || rec.AuthorReplied("bbb") || rec.Stage != stagelabels.ReturnedToContributor {
		t.Fatalf("new head: nudge_head=%q nudged_at=%v replied=%v stage=%v", rec.NudgeHead, rec.NudgeStart(), rec.AuthorReplied("bbb"), rec.Stage)
	}

	// 16 minutes after the new nudge: adopted as today.
	h.passAt(nudged, 36*time.Minute, "bbb", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonOffline) || !strings.Contains(c[0], "head=bbb") {
		t.Fatalf("new head not adopted after its own wait: pulls=%d comments=%v", len(h.adopt.pulls), h.api.comments)
	}
}

// An operator's Adopt now (forced) and an owner-delegated supersede
// (requested) still adopt a PR the author's reply parked at 085: neither
// path reads the reply. At 085 both arrive with the request label (the
// dashboard's Adopt now sets it beside the forced mark); the forced one is
// told apart by its operator and reason.
func TestAutoAdoptionAuthorReplyForcedAndRequestedStillAdopt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		forced bool
		marker string
	}{
		{"adopt now", true, "op1 reason=" + AdoptReasonOperatorForced},
		{"delegated supersede", false, "reason=" + AdoptReasonOperator + " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
			defer done()
			nudged := authorReplyPR(t, h)
			key := stageKey("acme", "widget", 7)
			store := h.e.stageStoreOrShared()
			h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
			parkAuthorReply(t, h, nudged)

			if tc.forced {
				store.NoteAdoptionForced(key, "op1", h.clock.now())
			}
			h.passAt(nudged, 18*time.Minute, "aaa", append(append([]string(nil), authorReplyAt085...), "adoption/supersede"), contributorLaneReasonChangesRequested, askedVerdict)
			c := adoptionComments(h.api)
			if len(h.adopt.pulls) != 1 || len(c) != 1 || !strings.Contains(c[0], tc.marker) {
				t.Fatalf("%s did not adopt: pulls=%d comments=%v", tc.name, len(h.adopt.pulls), h.api.comments)
			}
			if !tc.forced && strings.Contains(c[0], AdoptReasonOperatorForced) {
				t.Fatalf("delegated supersede read as forced: %s", c[0])
			}
			if rec, _ := store.Get(key); rec.AdoptedHead != "aaa" || rec.AuthorReplied("aaa") {
				t.Fatalf("record after the adoption: %+v", rec)
			}
		})
	}
}

// A maintainer's answer on the parked head lifts the park. A direction
// lets the automatic adoption go ahead (on the next pass, with the author
// still offline: the clock is not restarted). A recorded approval answers
// the review for this head on every pass, whichever lane noted the raw
// changes_requested verdict (foldAuthorReplyApproval), so a 072 left after
// it for a conflict adopts as before; while the 072 is still the review's own (a
// lane reason from before the approval) the adoption waits, and nothing is
// recorded as a hold.
func TestAutoAdoptionAuthorReplyApprovalHoldsDirectionAdopts(t *testing.T) {
	const red = "required-check-failing:unit"
	for _, tc := range []struct {
		name    string
		kind    string
		reason  string
		after   ContributorLaneVerdict
		adopted bool
	}{
		{"approval, raw verdict, conflicting head", review.HumanChangeRequestKindApprove, "conflicting", askedVerdict, true},
		{"approval, the review's own 072", review.HumanChangeRequestKindApprove, contributorLaneReasonChangesRequested, askedVerdict, false},
		{"direction", "", contributorLaneReasonChangesRequested, askedVerdict, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
			defer done()
			decisions := review.NewHumanChangeRequests("")
			h.e.humanChangeRequests = decisions
			h.e.SetMergerAuthorizer(func(login string) bool { return login == "maint1" })
			nudged := authorReplyPR(t, h)
			h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
			parkAuthorReply(t, h, nudged)

			if err := decisions.Record(review.HumanChangeRequest{Repo: "acme/widget", Number: 7, HeadSHA: "aaa", Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "maint1", Body: "rename the flag first", Kind: tc.kind, RecordedAt: h.clock.at.Add(30 * time.Second)}); err != nil {
				t.Fatal(err)
			}
			for _, at := range []time.Duration{18 * time.Minute, 19 * time.Minute} {
				labels := authorReplyAt085
				if at > 18*time.Minute {
					labels = authorReplyAt072
				}
				h.passAt(nudged, at, "aaa", labels, tc.reason, tc.after)
				if h.adopted() {
					break
				}
			}
			if got := h.adopted(); got != tc.adopted {
				t.Fatalf("adopted=%v after the %s, want %v (pulls=%d comments=%v)", got, tc.name, tc.adopted, len(h.adopt.pulls), h.api.comments)
			}
			rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
			if tc.adopted {
				if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonOffline) {
					t.Fatalf("adoption note: %v", c)
				}
				return
			}
			// The park lifted; the lane's 072 is still the review's own, so
			// the adoption waits (here the trusted merger's approval also
			// admits the head, which keeps the hive off it too).
			if rec.Stage != stagelabels.ReturnedToContributor || !rec.AuthorReplied("aaa") {
				t.Fatalf("after the approval: stage=%v replied=%v", rec.Stage, rec.AuthorReplied("aaa"))
			}
		})
	}
}

// The contributor lane takes a maintainer's approval of a head the author's
// reply parked as the answer to the swarm's changes request for that head
// only: a decision approve recorded after the hold, or a trusted merger's
// GitHub approval after it. The head is then read as
// approved (the noted verdict) and goes on to the merge gates instead of
// back to the author, and merged once soaked and green. Without the park on
// the head, with the approval from before the hold, over a person's change
// request that stood at the hold (unless that person approves), for a
// reject, or for an approval by the PR's own author, a write collaborator
// who is not a trusted merger, a bot, anyone when no mergers are configured,
// the hive's delegate, or a review-backed record whose review was
// dismissed, the general rule stands: changes requested, nothing merged.
func TestContributorLaneAuthorReplyApprovalAnswersChanges(t *testing.T) {
	held := time.Date(2026, 10, 9, 17, 0, 0, 0, time.UTC)
	approveAs := func(by string, at time.Time, edit func(*review.HumanChangeRequest)) func(*contributorLaneFixture, *review.HumanChangeRequests, *stagelabels.Store, string) {
		return func(_ *contributorLaneFixture, d *review.HumanChangeRequests, _ *stagelabels.Store, _ string) {
			req := review.HumanChangeRequest{Repo: "acme/widget", Number: 7, HeadSHA: "sha7", Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: by, Body: "approve", Kind: review.HumanChangeRequestKindApprove, RecordedAt: at}
			if edit != nil {
				edit(&req)
			}
			_ = d.Record(req)
		}
	}
	approve := func(at time.Time) func(*contributorLaneFixture, *review.HumanChangeRequests, *stagelabels.Store, string) {
		return approveAs("maint1", at, nil)
	}
	// A GitHub approval the stage pass recorded as a review-backed decision,
	// whose review maint1 then dismissed.
	dismissedReviewRecord := func(fx *contributorLaneFixture, d *review.HumanChangeRequests, s *stagelabels.Store, key string) {
		approveAs("maint1", held.Add(29*time.Minute), func(r *review.HumanChangeRequest) { r.Source, r.SourceID = review.HumanChangeRequestSourceReview, 1 })(fx, d, s, key)
		fx.reviews = []map[string]any{humanReview(1, "maint1", "DISMISSED", "sha7", "fine as is")}
	}
	githubApproval := func(fx *contributorLaneFixture, _ *review.HumanChangeRequests, _ *stagelabels.Store, _ string) {
		fx.reviews = []map[string]any{humanReview(1, "maint1", "APPROVED", "sha7", "fine as is")} // submitted 17:29
	}
	byAuthor := func(_ *contributorLaneFixture, d *review.HumanChangeRequests, _ *stagelabels.Store, _ string) {
		_ = d.Record(review.HumanChangeRequest{Repo: "acme/widget", Number: 7, HeadSHA: "sha7", Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: contributorLaneTestAuthor, Body: "approve", Kind: review.HumanChangeRequestKindApprove, RecordedAt: held.Add(10 * time.Minute)})
	}
	// The hold records maint1's GitHub approval, which maint1 then
	// dismissed: the lane confirms it on its own read before treating the
	// head as approved, and clears it.
	dismissed := func(fx *contributorLaneFixture, _ *review.HumanChangeRequests, s *stagelabels.Store, key string) {
		s.MarkAuthorRepliedApproved(key, "sha7", "maint1", held.Add(29*time.Minute))
		fx.reviews = []map[string]any{humanReview(1, "maint1", "DISMISSED", "sha7", "fine as is")}
	}
	rejected := ContributorLaneVerdict{Configured: true, Verdict: "reject", HumanSummaries: []string{"wrong approach"}}
	for _, tc := range []struct {
		name      string
		park      bool
		heldAt    time.Time
		changesBy string
		setup     func(*contributorLaneFixture, *review.HumanChangeRequests, *stagelabels.Store, string)
		answered  bool
		verdict   *ContributorLaneVerdict
		// noMergers: no trusted mergers configured on the hive.
		noMergers bool
	}{
		{"decision approve after the hold", true, held, "", approve(held.Add(10 * time.Minute)), true, nil, false},
		{"GitHub approval after the hold", true, held, "", githubApproval, true, nil, false},
		{"GitHub approval before the hold", true, held.Add(time.Hour), "", githubApproval, false, nil, false},
		{"decision approve before the hold", true, held, "", approve(held.Add(-10 * time.Minute)), false, nil, false},
		{"no park on the head", false, held, "", approve(held.Add(10 * time.Minute)), false, nil, false},
		{"over a person's change request at the hold", true, held, "maint2", approve(held.Add(10 * time.Minute)), false, nil, false},
		{"a reject is not answered by an approval", true, held, "", approve(held.Add(10 * time.Minute)), false, &rejected, false},
		{"the PR's author approving it", true, held, "", byAuthor, false, nil, false},
		{"recorded GitHub approval since dismissed", true, held, "", dismissed, false, nil, false},
		{"the person whose change request stood approves", true, held, "maint1", approve(held.Add(10 * time.Minute)), true, nil, false},
		{"approval by a write collaborator who is not a merger", true, held, "", approveAs("writer1", held.Add(10*time.Minute), nil), false, nil, false},
		{"approval by a bot the authorizer trusts", true, held, "", approveAs("deploy-bot[bot]", held.Add(10*time.Minute), nil), false, nil, false},
		{"approval by an untrusted login, no mergers configured", true, held, "", approve(held.Add(10 * time.Minute)), false, nil, true},
		{"approval the hive's delegate recorded", true, held, "", approveAs("maint1", held.Add(10*time.Minute), func(r *review.HumanChangeRequest) { r.Delegated = true }), false, nil, false},
		{"review-backed approval record since dismissed", true, held, "", dismissedReviewRecord, false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			clock := &contributorLaneClock{at: held.Add(2 * time.Hour)}
			store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stage.json"), clock.now)
			key := stageKey("acme", "widget", 7)
			store.Observe(key, stagelabels.ReturnedToContributor, contributorLaneReasonChangesRequested)
			if tc.park {
				store.MarkAuthorReplied(key, "sha7", tc.changesBy, tc.heldAt)
			}
			decisions := review.NewHumanChangeRequests("")
			tc.setup(&fx, decisions, store, key)
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			policy := defaultContributorLanePolicy()
			verdict := askedVerdict
			if tc.verdict != nil {
				verdict = *tc.verdict
			}
			engine := newContributorLaneEngine(api.URL, policy, clock, Options{
				ContributorLaneVerdict: func(string, int, string) ContributorLaneVerdict { return verdict },
				StageStore:             store,
				ContributorSoak:        soakedTracker(clock),
			})
			if !tc.noMergers {
				engine.SetMergerAuthorizer(func(login string) bool { return login == "maint1" || login == "deploy-bot[bot]" })
			}
			engine.humanChangeRequests = decisions
			engine.stageTracker = NewStageTracker()
			engine.stageLabelPolicy = func() StageLabelPolicy { return StageLabelPolicy{Enabled: true} }
			_, reason, err := engine.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil {
				t.Fatalf("err=%v reason=%s", err, reason)
			}
			detail := engine.stageTracker.details[key]
			if tc.answered {
				if reason == contributorLaneReasonChangesRequested || !detail.VerdictKnown || !detail.Verdict.Approved || verdictBlocks(detail) {
					t.Fatalf("approval did not answer the changes request: reason=%s verdict=%+v", reason, detail.Verdict)
				}
				// End to end: the soaked, green, approved head is merged.
				if fx.merges != 1 {
					t.Fatalf("approved head not merged: reason=%s merges=%d", reason, fx.merges)
				}
				return
			}
			if reason != contributorLaneReasonChangesRequested || detail.Verdict.Approved || fx.merges != 0 {
				t.Fatalf("general rule broken: reason=%s verdict=%+v merges=%d", reason, detail.Verdict, fx.merges)
			}
			if rec, _ := store.Get(key); rec.AuthorRepliedApprovedBy != "" {
				t.Fatalf("a GitHub approval that does not stand is still recorded: %+v", rec)
			}
		})
	}
}

// An unreadable reply list holds the adoption (it cannot be undone) and
// records nothing; the hold is logged once per head, not every sweep, and
// once the list reads again the adoption goes ahead.
func TestAutoAdoptionAuthorReplyUnreadableHoldsAndLogsOnce(t *testing.T) {
	const line = "the author's replies on the PR are unreadable"
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	var logs bytes.Buffer
	h.e.logger = slog.New(slog.NewTextHandler(&logs, nil))
	nudged := authorReplyPR(t, h)
	h.adopt.mu.Lock()
	h.adopt.failPRReviews = true
	h.adopt.mu.Unlock()
	for _, at := range []time.Duration{16 * time.Minute, 17 * time.Minute} {
		h.passAt(nudged, at, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
		if h.adopted() {
			t.Fatalf("adopted at +%v with the reviews unreadable: %v", at, h.api.comments)
		}
	}
	if n := strings.Count(logs.String(), line); n != 1 {
		t.Fatalf("hold logged %d times, want once per head:\n%s", n, logs.String())
	}
	if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); rec.AuthorReplied("aaa") {
		t.Fatalf("an unreadable list recorded a reply: %+v", rec)
	}
	h.adopt.mu.Lock()
	h.adopt.failPRReviews = false
	h.adopt.mu.Unlock()
	h.passAt(nudged, 18*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonOffline) {
		t.Fatalf("not adopted once the list read again: pulls=%d comments=%v", len(h.adopt.pulls), h.api.comments)
	}
}

// The App filter on its own: on a hive whose App login carries no [bot]
// suffix, a comment from that login is never the author's reply, even on
// a PR that login opened; another login's own comment is.
func TestAuthorReplyAfterSkipsTheAppLogin(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	since := h.clock.at
	for _, tc := range []struct {
		app, author string
		want        bool
	}{
		{"acme-hive-app", "acme-hive-app", false},
		{"other-app", "acme-hive-app", true},
	} {
		h.e.transport.(*hgithub.Client).SetAppBotLogin(tc.app)
		h.setPRComments(prComment(1, "acme-hive-app", "User", since.Add(5*time.Minute)))
		obs := stageObservation{Owner: "acme", Repo: "widget", Number: 7, Author: tc.author, HeadSHA: "aaa"}
		_, _, replied, err := h.e.authorReplyAfter(context.Background(), obs, since, time.Time{}, true)
		if err != nil || replied != tc.want {
			t.Fatalf("app=%q author=%q: replied=%v err=%v, want %v", tc.app, tc.author, replied, err, tc.want)
		}
	}
}

// A person's answer on the held head (authorReplyAnswerFor): whether there
// is one since the hold, whether it is a direction, and who approved it. A
// decision recorded after the hold answers (the newest of it and a GitHub
// approval recorded on the hold wins); a decision from before the hold
// (typed before it, whenever the sweep recorded it), on another head, or by
// the PR's own author does not, and neither does an admission alone. An
// approval answers only from a trusted merger: not a write collaborator who
// is not one, not a bot, not the hive's delegate, not with no mergers
// configured, and over a standing change request only from that request's
// author. A review-backed record is marked for confirmation. A trusted
// person's change request on the head is a direction unless it already
// stood when the hive held the head.
func TestAuthorReplyAnswer(t *testing.T) {
	held := time.Date(2026, 11, 29, 22, 30, 0, 0, time.UTC)
	decisions := review.NewHumanChangeRequests("")
	direction := func(number int, head string, at time.Time) review.HumanChangeRequest {
		return review.HumanChangeRequest{Repo: "acme/widget", Number: number, HeadSHA: head, Source: review.HumanChangeRequestSourceDecision, SourceID: int64(number), Actor: "maint1", Body: "rename the flag", RecordedAt: at}
	}
	approval := func(number int, head, by string, at time.Time) review.HumanChangeRequest {
		r := direction(number, head, at)
		r.Actor, r.Kind = by, review.HumanChangeRequestKindApprove
		return r
	}
	delegated := approval(21, "ooo", "maint1", held.Add(time.Hour))
	delegated.Delegated = true
	reviewBacked := approval(22, "sss", "maint1", held.Add(time.Hour))
	reviewBacked.Source = review.HumanChangeRequestSourceReview
	// Typed a minute before the hold, recorded by the sweep an hour after.
	typedEarlier := approval(23, "ppp", "maint1", held.Add(time.Hour))
	typedEarlier.CommentedAt = held.Add(-time.Minute)
	for _, req := range []review.HumanChangeRequest{
		direction(7, "aaa", held.Add(time.Hour)),
		approval(8, "bbb", "maint1", held.Add(time.Hour)),
		direction(9, "ccc", held.Add(-time.Hour)),
		approval(10, "ddd", "contrib1", held.Add(time.Hour)),
		direction(11, "eee", held.Add(10*time.Minute)),
		direction(12, "fff", held.Add(30*time.Minute)),
		approval(19, "mmm", "writer1", held.Add(time.Hour)),
		approval(20, "nnn", "deploy-bot[bot]", held.Add(time.Hour)),
		delegated,
		reviewBacked,
		typedEarlier,
		approval(24, "qqq", "maint1", held.Add(time.Hour)),
		approval(25, "rrr", "maint2", held.Add(time.Hour)),
	} {
		if err := decisions.Record(req); err != nil {
			t.Fatal(err)
		}
	}
	c := &Engine{humanChangeRequests: decisions}
	// Trusted mergers: maint1, maint2, and a bot login (which still never
	// approves). writer1 has write access but is not a merger.
	c.SetMergerAuthorizer(func(login string) bool { return login == "maint1" || login == "maint2" || login == "deploy-bot[bot]" })
	obs := func(number int, head string) stageObservation {
		return stageObservation{Owner: "acme", Repo: "widget", Number: number, HeadSHA: head, Author: "contrib1"}
	}
	rec := func(head string) stagelabels.Record {
		return stagelabels.Record{AuthorRepliedHead: head, AuthorRepliedAt: held}
	}
	githubApproved := func(head, by string, at time.Time) stagelabels.Record {
		r := rec(head)
		r.AuthorRepliedApprovedBy, r.AuthorRepliedApprovedAt = by, at
		return r
	}
	admitted := rec("ggg")
	admitted.AdmittedHead, admitted.AdmittedAt, admitted.AdmittedBy = "ggg", held.Add(time.Minute), stagelabels.OperatorApprovalAdmission("maint1")
	standing := func(head, by string) stagelabels.Record {
		r := rec(head)
		r.AuthorRepliedChangesBy = by
		return r
	}
	changesBy := func(number int, head, by string) stageObservation {
		o := obs(number, head)
		o.Detail.HumanChangeRequester, o.Detail.HumanChangeRequestHead = by, head
		return o
	}
	for _, tc := range []struct {
		name string
		obs  stageObservation
		rec  stagelabels.Record
		want authorReplyAnswer
	}{
		{"direction after the hold", obs(7, "aaa"), rec("aaa"), authorReplyAnswer{answered: true, direction: true}},
		{"decision approve after the hold", obs(8, "bbb"), rec("bbb"), authorReplyAnswer{answered: true, approver: "maint1"}},
		{"decision before the hold", obs(9, "ccc"), rec("ccc"), authorReplyAnswer{}},
		{"decision on another head", obs(7, "zzz"), rec("zzz"), authorReplyAnswer{}},
		{"approval by the PR's author", obs(10, "ddd"), rec("ddd"), authorReplyAnswer{}},
		{"GitHub approval recorded on the hold", obs(13, "hhh"), githubApproved("hhh", "maint1", held.Add(time.Minute)), authorReplyAnswer{answered: true, approver: "maint1", fromReview: true}},
		{"GitHub approval by the PR's author", obs(13, "hhh"), githubApproved("hhh", "contrib1", held.Add(time.Minute)), authorReplyAnswer{}},
		{"direction after the GitHub approval", obs(12, "fff"), githubApproved("fff", "maint1", held.Add(20*time.Minute)), authorReplyAnswer{answered: true, direction: true}},
		{"GitHub approval after the direction", obs(11, "eee"), githubApproved("eee", "maint1", held.Add(20*time.Minute)), authorReplyAnswer{answered: true, approver: "maint1", fromReview: true}},
		{"an admission alone", obs(14, "ggg"), admitted, authorReplyAnswer{}},
		{"nothing", obs(15, "iii"), rec("iii"), authorReplyAnswer{}},
		{"new change request, none at the hold", changesBy(16, "jjj", "maint1"), rec("jjj"), authorReplyAnswer{answered: true, direction: true}},
		{"change request that stood at the hold", changesBy(17, "kkk", "maint1"), standing("kkk", "maint1"), authorReplyAnswer{}},
		{"another person's new change request", changesBy(18, "lll", "maint2"), standing("lll", "maint1"), authorReplyAnswer{answered: true, direction: true}},
		{"approval by a write collaborator who is not a merger", obs(19, "mmm"), rec("mmm"), authorReplyAnswer{}},
		{"approval by a bot, even one the authorizer trusts", obs(20, "nnn"), rec("nnn"), authorReplyAnswer{}},
		{"approval the hive's delegate recorded", obs(21, "ooo"), rec("ooo"), authorReplyAnswer{}},
		{"review-backed approval record", obs(22, "sss"), rec("sss"), authorReplyAnswer{answered: true, approver: "maint1", fromReview: true}},
		{"approval typed before the hold, recorded after", obs(23, "ppp"), rec("ppp"), authorReplyAnswer{}},
		{"the person whose change request stood approves", obs(24, "qqq"), standing("qqq", "maint1"), authorReplyAnswer{answered: true, approver: "maint1"}},
		{"another merger approves over a standing change request", obs(25, "rrr"), standing("rrr", "maint1"), authorReplyAnswer{}},
		{"GitHub approval by a non-merger on the hold", obs(13, "hhh"), githubApproved("hhh", "writer1", held.Add(time.Minute)), authorReplyAnswer{}},
	} {
		got := c.authorReplyAnswerFor(context.Background(), tc.obs.Owner, tc.obs.Repo, tc.obs.Number, "", tc.obs.HeadSHA, tc.obs.Author, tc.obs.Detail, tc.rec)
		if got != tc.want {
			t.Errorf("%s: answer=%+v, want %+v", tc.name, got, tc.want)
		}
		if a := c.authorReplyAnswered(context.Background(), tc.obs, tc.rec); a != tc.want.answered {
			t.Errorf("%s: authorReplyAnswered=%v", tc.name, a)
		}
	}
	if got := (&Engine{}).authorReplyAnswerFor(context.Background(), "acme", "widget", 7, "", "aaa", "contrib1", stageDetail{}, rec("aaa")); got.answered {
		t.Fatal("no decision store and nothing recorded on the hold must read as unanswered")
	}
	// No trusted mergers configured: nobody's approval answers.
	unconfigured := &Engine{humanChangeRequests: decisions}
	if got := unconfigured.authorReplyAnswerFor(context.Background(), "acme", "widget", 8, "", "bbb", "contrib1", stageDetail{}, rec("bbb")); got.answered {
		t.Fatalf("approval answered with no trusted mergers configured: %+v", got)
	}
}

// replyApprovalReview is a trusted merger's GitHub APPROVED review of head
// submitted at at, as GET pulls/7/reviews serves it.
func replyApprovalReview(login, head string, at time.Time) map[string]any {
	return map[string]any{"id": int64(41), "state": "APPROVED", "body": "fine as is", "commit_id": head, "submitted_at": at.Format(time.RFC3339), "user": map[string]any{"login": login, "type": "User"}}
}

// A trusted merger's GitHub approval of a parked head, submitted after the
// hold, answers it on the stage pass itself, whichever lane noted the raw
// verdict: the pass reads the head's reviews, records the approval on the
// hold, reads the verdict as approved, and the PR leaves 085 for the merge
// gates (here the lane is soaking it).
func TestAutoAdoptionAuthorReplyGitHubApprovalLeaves085(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	h.e.SetMergerAuthorizer(func(login string) bool { return login == "maint1" })
	h.e.humanChangeRequests = review.NewHumanChangeRequests("")
	nudged := authorReplyPR(t, h)
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
	parkAuthorReply(t, h, nudged)

	// The parking pass (+17m) already read the reviews this window; the
	// next read comes in the next authorReplyReviewsReread window (+21m).
	// The approval's reach to the head is read from the head commit
	// (reviewReachesHead), which GitHub always has: serve it.
	h.adopt.setCommitAuthor("aaa", "mallory")
	h.setPRReviews(replyApprovalReview("maint1", "aaa", nudged.Add(17*time.Minute+30*time.Second)))
	h.passAt(nudged, 21*time.Minute, "aaa", authorReplyAt085, contributorLaneReasonSoaking, askedVerdict)
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if rec.Stage == stagelabels.NeedsDecision || rec.AuthorRepliedApprovedBy != "maint1" {
		t.Fatalf("GitHub approval did not answer the park: stage=%v reason=%q approved_by=%q", rec.Stage, rec.Reason, rec.AuthorRepliedApprovedBy)
	}
	if !containsLabel(h.api.removed, "stage/085-needs-decision") || h.adopted() {
		t.Fatalf("085 not lifted, or adopted: removed=%v comments=%v", h.api.removed, h.api.comments)
	}
}

// A dashboard Approve (a recorded decision approve) answers the parked head
// on a pass where no lane rewrote the verdict: another lane noted the raw
// changes_requested, and the pass itself reads the approval, so the head
// goes to the merge gates (the lane is soaking it: 095) instead of back to
// 072 with the adoption silently held.
func TestAutoAdoptionAuthorReplyRecordedApprovalIndependentOfLane(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	decisions := review.NewHumanChangeRequests("")
	h.e.humanChangeRequests = decisions
	h.e.SetMergerAuthorizer(func(login string) bool { return login == "maint1" })
	nudged := authorReplyPR(t, h)
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
	parkAuthorReply(t, h, nudged)
	if err := decisions.Record(review.HumanChangeRequest{Repo: "acme/widget", Number: 7, HeadSHA: "aaa", Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "maint1", Body: "approve", Kind: review.HumanChangeRequestKindApprove, RecordedAt: h.clock.at.Add(30 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	h.passAt(nudged, 18*time.Minute, "aaa", authorReplyAt085, contributorLaneReasonSoaking, askedVerdict)
	if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); rec.Stage != stagelabels.PreMergeSoak || h.adopted() {
		t.Fatalf("approved head not at the merge gates: stage=%v reason=%q adopted=%v", rec.Stage, rec.Reason, h.adopted())
	}
}

// A conflicting 072 carries no noted verdict (the contributor lane stops on
// the conflict before it notes one): the hive reads the verdict from the
// reviewer directly, and a changes_requested there with an author reply
// parks the head instead of deferring it for good.
func TestAutoAdoptionAuthorReplyConflictingReadsVerdict(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	h.e.contributorLaneVerdict = func(string, int, string) ContributorLaneVerdict { return askedVerdict }
	h.sink.presence = &ContributorPresence{Registered: true, Online: false}
	nudged := h.clock.at
	h.observe(adoptPR(7, "aaa"), "conflicting")
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
	h.api.reset()
	h.clock.at = nudged.Add(16 * time.Minute)
	h.observe(adoptPR(7, "aaa", authorReplyAt072...), "conflicting")
	if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); h.adopted() || !rec.AuthorReplied("aaa") {
		t.Fatalf("conflicting 072 with a reply: adopted=%v replied=%v", h.adopted(), rec.AuthorReplied("aaa"))
	}
}

// Only an exact changes_requested verdict is the review an author's reply
// answers: a reject on the head, with an author reply, adopts as before.
// And a 072 whose reason is the changes-requested one while the swarm's
// verdict approves (an untrusted reviewer's change request) adopts as
// before too: the reason stands in only when no verdict is known.
func TestAutoAdoptionAuthorReplyOnlyExactChangesRequested(t *testing.T) {
	rejected := ContributorLaneVerdict{Configured: true, Verdict: "reject", HumanSummaries: []string{"wrong approach"}}
	for _, tc := range []struct {
		name    string
		verdict ContributorLaneVerdict
	}{
		{"reject", rejected},
		{"swarm approved, untrusted change request", authorReplyApprovedVerdict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
			defer done()
			h.sink.presence = &ContributorPresence{Registered: true, Online: false}
			nudged := h.clock.at
			h.observeAsked(adoptPR(7, "aaa"), contributorLaneReasonChangesRequested, tc.verdict)
			h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
			h.passAt(nudged, 16*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, tc.verdict)
			if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonOffline) {
				t.Fatalf("not adopted as before: pulls=%d comments=%v", len(h.adopt.pulls), h.api.comments)
			}
			if rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); rec.AuthorReplied("aaa") {
				t.Fatalf("reply recorded: %+v", rec)
			}
		})
	}
}

// The hold, and the approval that answered it, follow the PR onto a head
// that is nothing but the hive's own merge of the base branch (its
// update-branch): the stage pass moves the hold to the new head and reads
// the carried approval there. A merge by anyone else ends the hold.
func TestAuthorReplyHoldCarriesOverHiveBaseRefresh(t *testing.T) {
	const oldHead, newHead, baseTip = "aaaa", "72246f98", "b45e"
	held := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		mergeAuthor string
		carried     bool
	}{
		{"base refresh by the App", testHiveAppBotLogin, true},
		{"merge by a person", "contrib1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &baseRefreshAPI{mergeAuthor: tc.mergeAuthor, oldHead: oldHead, newHead: newHead, baseTip: baseTip, newFiles: refreshFiles("blob1")}
			server := httptest.NewServer(api.handler(t))
			defer server.Close()
			decisions := review.NewHumanChangeRequests("")
			if err := decisions.Record(review.HumanChangeRequest{Repo: "hivecommons/hive", Number: 15649, HeadSHA: oldHead, Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "maint1", Body: "approve", Kind: review.HumanChangeRequestKindApprove, RecordedAt: held.Add(10 * time.Minute)}); err != nil {
				t.Fatal(err)
			}
			store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stage.json"), time.Now)
			key := stageKey("hivecommons", "hive", 15649)
			store.Observe(key, stagelabels.NeedsDecision, stagelabels.AuthorRepliedReason(false))
			store.MarkAuthorReplied(key, oldHead, "", held)
			client := hgithub.NewClient("token", "hivecommons", []string{"hive"}, nil, server.URL)
			client.SetAppBotLogin(testHiveAppBotLogin)
			c := New(client, Options{HeadFirstSeen: NewHeadFirstSeenTracker(), HumanChangeRequests: decisions, StageStore: store, MergerAuthorizer: func(login string) bool { return login == "maint1" }})
			list := []stageObservation{{Lane: stageLaneContributor, Owner: "hivecommons", Repo: "hive", Number: 15649, HeadSHA: newHead, BaseRef: "v5", Author: "contrib1", Reason: contributorLaneReasonChangesRequested, Detail: stageDetail{VerdictKnown: true, Verdict: askedVerdict}}}
			c.foldAuthorReplyApproval(context.Background(), store, list)
			rec, _ := store.Get(key)
			if rec.AuthorReplied(newHead) != tc.carried || list[0].Detail.Verdict.Approved != tc.carried {
				t.Fatalf("carried=%v approved=%v, want %v (record %+v)", rec.AuthorReplied(newHead), list[0].Detail.Verdict.Approved, tc.carried, rec)
			}
			if !tc.carried && rec.AuthorRepliedHead != "" {
				t.Fatalf("a merge by someone else left the hold on the old head: %+v", rec)
			}
		})
	}
}

// An approval never answers the hold on a head the hive has adopted (Adopt
// now on the same head): the general rule stands there.
func TestAuthorReplyApprovalSkipsAnAdoptedHead(t *testing.T) {
	held := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	for _, adopted := range []bool{false, true} {
		store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stage.json"), time.Now)
		key := stageKey("acme", "widget", 7)
		store.Observe(key, stagelabels.NeedsDecision, stagelabels.AuthorRepliedReason(false))
		if adopted {
			store.MarkAdopted(key, "aaa", 90, held.Add(-time.Minute))
		}
		store.MarkAuthorReplied(key, "aaa", "", held)
		decisions := review.NewHumanChangeRequests("")
		if err := decisions.Record(review.HumanChangeRequest{Repo: "acme/widget", Number: 7, HeadSHA: "aaa", Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "maint1", Body: "approve", Kind: review.HumanChangeRequestKindApprove, RecordedAt: held.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		c := &Engine{stageStore: store, humanChangeRequests: decisions}
		c.SetMergerAuthorizer(func(login string) bool { return login == "maint1" })
		_, ok := c.authorReplyApproval(context.Background(), "acme", "widget", 7, "", "aaa", "contrib1", stageDetail{VerdictKnown: true, Verdict: askedVerdict}, nil, false)
		if ok == adopted {
			t.Fatalf("adopted=%v: approval answered=%v", adopted, ok)
		}
	}
}

// The merge comment for a head an approval answered after the author's reply
// says the review asked for changes and who approved it as is, never
// "reviewer verdict approve".
func TestContributorLaneMergeCommentNamesTheAuthorReplyApprover(t *testing.T) {
	c := contributorLaneMergeComment("contrib1", contributorClaimMatch{Issue: 5}, 30*time.Minute, authorReplyApproved(askedVerdict, "maint1", "sha7"))
	if !strings.Contains(c, "the review asked for changes; approved as is by @maint1 after the author's reply") || strings.Contains(c, "reviewer verdict approve") {
		t.Fatalf("merge comment = %q", c)
	}
	if by := authorReplyApprovedBy(authorReplyApprovedVerdict); by != "" {
		t.Fatalf("a swarm approval read as an author-reply approval by %q", by)
	}
}

// Right before an automatic adoption, which cannot be undone, the PR's
// reviews are read again even inside authorReplyReviewsReread: a reply the
// author left only as a review since the last full read holds the head.
func TestAutoAdoptionAuthorReplyReviewsReadBeforeAdopting(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	nudged := authorReplyPR(t, h)
	h.adopt.mu.Lock()
	h.adopt.failPRFiles = true
	h.adopt.mu.Unlock()
	h.passAt(nudged, 16*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if h.adopted() {
		t.Fatalf("adopted with the files unreadable: %v", h.api.comments)
	}
	h.adopt.mu.Lock()
	h.adopt.failPRFiles = false
	h.adopt.mu.Unlock()
	h.setPRReviews(prReview(1, "mallory", "User", "COMMENTED", nudged.Add(17*time.Minute)))
	h.passAt(nudged, 18*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if reviews, _ := h.prReviewReads(); h.adopted() || !rec.AuthorReplied("aaa") || reviews != 2 {
		t.Fatalf("review reply missed before adopting: adopted=%v replied=%v review reads=%d", h.adopted(), rec.AuthorReplied("aaa"), reviews)
	}
}

// Nothing is recorded as read when there was nothing to read against (no
// author, or no nudge time): a later pass reads in full.
func TestAuthorReplyNoReadNoRecord(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	authorReplyPR(t, h)
	store := h.e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	rec, _ := store.Get(key)
	obs := stageObservation{Owner: "acme", Repo: "widget", Number: 7, HeadSHA: "aaa", Reason: contributorLaneReasonChangesRequested, Detail: stageDetail{VerdictKnown: true, Verdict: askedVerdict}}
	if hold, _ := h.e.adoptionAwaitsAuthorReply(context.Background(), store, key, obs, rec, AdoptReasonOffline, h.clock.at); hold {
		t.Fatal("held with no author to read against")
	}
	if rec, _ = store.Get(key); rec.AuthorReplyCheckedHead != "" {
		t.Fatalf("a read that never happened was recorded: %+v", rec)
	}
}

// A hold an earlier release recorded as approved-as-is is no hold: it never
// shows as a blocked adoption, and the stage pass clears it when it sees it.
func TestAuthorReplyLegacyApprovedAsIsCleared(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	nudged := authorReplyPR(t, h)
	store := h.e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	store.NoteAdoptionBlocked(key, "aaa", stagelabels.AdoptBlockedLegacyApprovedAsIs, h.clock.at)
	if rec, _ := store.Get(key); rec.AdoptionBlocked("aaa") != "" {
		t.Fatalf("legacy approved-as-is read as a hold: %q", rec.AdoptionBlocked("aaa"))
	}
	h.passAt(nudged, time.Minute, "aaa", authorReplyAt072, contributorLaneReasonChangesRequested, askedVerdict)
	if rec, _ := store.Get(key); rec.AdoptBlockedBy != "" {
		t.Fatalf("legacy approved-as-is not cleared: %+v", rec)
	}
}

// A maintainer who dismisses the GitHub approval that answered a parked
// head stops the merge: the next read of the head's reviews finds the
// approval no longer standing, clears it from the hold, the verdict is no
// longer read as approved and the park returns.
func TestAutoAdoptionAuthorReplyDismissedApprovalReturnsThePark(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
	h.e.SetMergerAuthorizer(func(login string) bool { return login == "maint1" })
	h.e.humanChangeRequests = review.NewHumanChangeRequests("")
	nudged := authorReplyPR(t, h)
	h.setPRComments(prComment(1, "mallory", "User", nudged.Add(5*time.Minute)))
	parkAuthorReply(t, h, nudged)
	key := stageKey("acme", "widget", 7)

	h.adopt.setCommitAuthor("aaa", "mallory") // the approval's reach is read from the head commit
	approved := replyApprovalReview("maint1", "aaa", nudged.Add(17*time.Minute+30*time.Second))
	h.setPRReviews(approved)
	h.passAt(nudged, 21*time.Minute, "aaa", authorReplyAt085, contributorLaneReasonSoaking, askedVerdict)
	if rec, _ := h.e.stageStoreOrShared().Get(key); rec.Stage == stagelabels.NeedsDecision || rec.AuthorRepliedApprovedBy != "maint1" {
		t.Fatalf("approval did not lift the park first: stage=%v approved_by=%q", rec.Stage, rec.AuthorRepliedApprovedBy)
	}

	dismissed := replyApprovalReview("maint1", "aaa", nudged.Add(17*time.Minute+30*time.Second))
	dismissed["state"] = "DISMISSED"
	h.setPRReviews(dismissed)
	// Still inside the read window the approval was found in (+20m..+30m):
	// the stage pass confirms a GitHub approval on every pass before it
	// reads the head as approved.
	h.passAt(nudged, 22*time.Minute, "aaa", authorReplyAt072, contributorLaneReasonSoaking, askedVerdict)
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.AuthorRepliedApprovedBy != "" || rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.LaneReasonAuthorRepliedAfterNudge {
		t.Fatalf("dismissed approval kept: stage=%v reason=%q approved_by=%q", rec.Stage, rec.Reason, rec.AuthorRepliedApprovedBy)
	}
	if h.adopted() {
		t.Fatalf("adopted after the dismissal: %v", h.api.comments)
	}
}
