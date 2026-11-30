package automerge

import (
	"bytes"
	"context"
	"log/slog"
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
// merging as is.
func TestAutoAdoptionAuthorReplyOverPersonChangeRequest(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
	defer done()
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
// still offline: the clock is not restarted). An approval does only once
// the review stops asking for changes: a recorded approval folds into the
// verdict as an answered decision and leaves its changes_requested as it
// was, so while that stands the adoption of a head the lane still reads
// at 072 (here a red check) stays held, recorded as approved-as-is for the
// tracker row. When the swarm's verdict on the head no longer blocks, the
// red-CI 072 adopts as before.
func TestAutoAdoptionAuthorReplyApprovalHoldsDirectionAdopts(t *testing.T) {
	const red = "required-check-failing:unit"
	for _, tc := range []struct {
		name    string
		kind    string
		reason  string
		after   ContributorLaneVerdict
		adopted bool
	}{
		{"approval, review still asks", review.HumanChangeRequestKindApprove, red, askedVerdict, false},
		{"approval, review no longer asks", review.HumanChangeRequestKindApprove, red, authorReplyApprovedVerdict, true},
		{"direction", "", contributorLaneReasonChangesRequested, askedVerdict, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, adoptPolicy())
			defer done()
			decisions := review.NewHumanChangeRequests("")
			h.e.humanChangeRequests = decisions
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
			// The park lifted (the lane's 072 for the red check stands) and
			// the adoption due on it stays held, with the reason recorded.
			if rec.Stage != stagelabels.ReturnedToContributor || !rec.AuthorReplied("aaa") || rec.AdoptionBlocked("aaa") != stagelabels.AdoptBlockedApprovedAsIs {
				t.Fatalf("after the approval: stage=%v replied=%v blocked_by=%q", rec.Stage, rec.AuthorReplied("aaa"), rec.AdoptionBlocked("aaa"))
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
		_, _, replied, err := h.e.authorReplyAfter(context.Background(), obs, since)
		if err != nil || replied != tc.want {
			t.Fatalf("app=%q author=%q: replied=%v err=%v, want %v", tc.app, tc.author, replied, err, tc.want)
		}
	}
}

// A person's answer on the held head: whether there is one since the hold,
// and whether the newest is a direction (anything but an approval). An
// approval admits the head or is a decision approve; a decision from
// before the hold, or on another head, is no answer.
func TestAuthorReplyAnswer(t *testing.T) {
	held := time.Date(2026, 11, 29, 22, 30, 0, 0, time.UTC)
	decisions := review.NewHumanChangeRequests("")
	direction := func(number int, head string, at time.Time) review.HumanChangeRequest {
		return review.HumanChangeRequest{Repo: "acme/widget", Number: number, HeadSHA: head, Source: review.HumanChangeRequestSourceDecision, SourceID: int64(number), Actor: "maint1", Body: "rename the flag", RecordedAt: at}
	}
	approval := direction(8, "bbb", held.Add(time.Hour))
	approval.Kind = review.HumanChangeRequestKindApprove
	for _, req := range []review.HumanChangeRequest{
		direction(7, "aaa", held.Add(time.Hour)),
		approval,
		direction(9, "ccc", held.Add(-time.Hour)),
		direction(11, "fff", held.Add(20*time.Minute)),
		direction(12, "ggg", held.Add(10*time.Minute)),
	} {
		if err := decisions.Record(req); err != nil {
			t.Fatal(err)
		}
	}
	c := &Engine{humanChangeRequests: decisions}
	obs := func(number int, head string) stageObservation {
		return stageObservation{Owner: "acme", Repo: "widget", Number: number, HeadSHA: head}
	}
	rec := func(head string) stagelabels.Record {
		return stagelabels.Record{AuthorRepliedHead: head, AuthorRepliedAt: held}
	}
	admitted := func(head string, at time.Time) stagelabels.Record {
		r := rec(head)
		r.AdmittedHead, r.AdmittedAt = head, at
		return r
	}
	for _, tc := range []struct {
		name                string
		obs                 stageObservation
		rec                 stagelabels.Record
		answered, direction bool
	}{
		{"direction after the hold", obs(7, "aaa"), rec("aaa"), true, true},
		{"decision approve after the hold", obs(8, "bbb"), rec("bbb"), true, false},
		{"decision before the hold", obs(9, "ccc"), rec("ccc"), false, false},
		{"decision on another head", obs(7, "zzz"), rec("zzz"), false, false},
		{"approval admitted the head", obs(10, "ddd"), admitted("ddd", held.Add(time.Minute)), true, false},
		{"direction after the admission", obs(11, "fff"), admitted("fff", held.Add(10*time.Minute)), true, true},
		{"admission after the direction", obs(12, "ggg"), admitted("ggg", held.Add(20*time.Minute)), true, false},
		{"nothing", obs(13, "hhh"), rec("hhh"), false, false},
	} {
		answered, direction := c.authorReplyAnswer(tc.obs, tc.rec)
		if answered != tc.answered || direction != tc.direction {
			t.Errorf("%s: answered=%v direction=%v, want %v %v", tc.name, answered, direction, tc.answered, tc.direction)
		}
		if got := c.authorReplyAnswered(tc.obs, tc.rec); got != tc.answered {
			t.Errorf("%s: authorReplyAnswered=%v", tc.name, got)
		}
	}
	if answered, _ := (&Engine{}).authorReplyAnswer(obs(7, "aaa"), rec("aaa")); answered {
		t.Fatal("no decision store and no admission must read as unanswered")
	}
}
