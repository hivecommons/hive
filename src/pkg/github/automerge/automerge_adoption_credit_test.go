package automerge

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The hive carries on a branch no worker may push the fix to
// (hivecommons/hive#28951): its copy has the author's commits without the lines
// that credit an AI tool, and the original stays open until the copy merges.
func TestUnwritableBranchIsCopiedWithoutCreditLines(t *testing.T) {
	policy := adoptPolicy()
	policy.AdoptSupersedeCloseFirst = true
	policy.OwnerAuthor = func(login string) bool { return login == "mallory" }
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, policy)
	defer done()
	h.sink.presence = &ContributorPresence{Registered: true, Online: true}
	h.api.commitDetails = map[int][]stageCommitFixture{7: {{authorLogin: "mallory", authorName: "Mallory", authorEmail: "mallory@example.com", message: "fix: a thing\n\nWhy it broke.\n\nCo-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>\nSigned-off-by: Mallory <mallory@example.com>"}}}
	h.observe(adoptPR(7, "c0"), "check-failing:Sign-off survives the squash")
	key := stageKey("acme", "widget", 7)
	store := h.e.stageStoreOrShared()
	store.NoteAdoptionForced(key, stagelabels.AdoptForcedByUnwritable, h.clock.now())

	h.api.reset()
	h.clock.advance(time.Minute)
	h.observe(adoptPR(7, "c0", "stage/072-returned-to-contributor", "role/contributor", "author/clanker", "adoption/supersede"), "check-failing:Sign-off survives the squash")
	if len(h.adopt.newCommits) != 1 || len(h.adopt.pulls) != 1 || h.adopt.refs["refs/heads/hive/adopt-7"] != "signed1" {
		t.Fatalf("commits = %v, pulls = %v, refs = %v; want one rewritten commit on the hive's own branch", h.adopt.newCommits, h.adopt.pulls, h.adopt.refs)
	}
	if msg := h.adopt.newCommits[0]["message"]; msg != "fix: a thing\n\nWhy it broke.\n\nSigned-off-by: Mallory <mallory@example.com>" {
		t.Fatalf("message = %q, want only the credit line gone", msg)
	}
	if h.adopt.newCommits[0]["author"] == nil {
		t.Fatal("the author of the commit was not kept")
	}
	body, _ := h.adopt.pulls[0]["body"].(string)
	if !strings.HasPrefix(body, "Supersedes #7 (taken over because no worker may push the fix") || !strings.Contains(body, "the lines crediting an AI tool are out of its commit messages") || strings.Contains(body, "re-signed") {
		t.Fatalf("body = %s", body)
	}
	comments := adoptionComments(h.api)
	if len(comments) != 1 || !strings.Contains(comments[0], "reason=branch-not-writable") || !strings.Contains(comments[0], "only the lines crediting an AI tool taken out") || !strings.Contains(comments[0], "closed automatically once #90 merges") {
		t.Fatalf("comments = %v", comments)
	}
	for ref := range h.adopt.refs {
		if ref != "refs/heads/hive/adopt-7" {
			t.Fatalf("the hive wrote %s; it must never touch the author's branch", ref)
		}
	}
	rec, _ := store.Get(key)
	if rec.AdoptedBy != 90 || rec.AdoptReason != AdoptReasonUnwritable || rec.SupersededBy != 0 {
		t.Fatalf("record = %+v, want the copy on it and the original still open", rec)
	}
}

// A change somebody already carries on is not copied a second time, and nothing
// is closed for it.
func TestUnwritableBranchWithAnOpenCopyIsLeftAlone(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, adoptPolicy())
	defer done()
	h.api.commits = map[int][]string{7: {"fix: a thing"}}
	h.observe(adoptPR(7, "c0"), "check-failing:unit")
	h.adopt.openPRs = []map[string]any{openPR(50, "andy", "OWNER", "Supersedes #7. A person's copy.")}
	key := stageKey("acme", "widget", 7)
	store := h.e.stageStoreOrShared()
	store.NoteAdoptionForced(key, stagelabels.AdoptForcedByUnwritable, h.clock.now())
	h.clock.advance(time.Minute)
	h.observe(adoptPR(7, "c0", "stage/072-returned-to-contributor", "role/contributor", "author/clanker"), "check-failing:unit")
	rec, _ := store.Get(key)
	if _, forced := rec.AdoptionForced(); len(h.adopt.pulls) != 0 || len(adoptionComments(h.api)) != 0 || forced {
		t.Fatalf("pulls = %v, record = %+v; want no copy, no comment and the request spent", h.adopt.pulls, rec)
	}
	// Not the record of a failed try, which the dashboard would repeat.
	if o := rec.CopyOutcomeOf("c0"); o.CoveredBy != 50 || o.Refused != "" {
		t.Fatalf("outcome = %+v, want covered by #50", o)
	}

	// Asked again after #50 left the list: merged, so its change is on the base.
	h.adopt.openPRs = nil
	h.adopt.setSuperseder(50, "closed", true)
	store.NoteAdoptionForced(key, stagelabels.AdoptForcedByUnwritable, h.clock.now())
	h.clock.advance(time.Minute)
	h.observe(adoptPR(7, "c0", "stage/072-returned-to-contributor", "role/contributor", "author/clanker"), "check-failing:unit")
	if rec, _ = store.Get(key); len(h.adopt.pulls) != 0 || !strings.Contains(rec.CopyOutcomeOf("c0").Refused, "#50") {
		t.Fatalf("pulls = %v, outcome = %+v; want no copy of a change that landed", h.adopt.pulls, rec.CopyOutcome)
	}
}

// Text on a stranger's pull request does not keep the hive from going on.
func TestAStrangersSupersedesLineDoesNotCoverABranch(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, adoptPolicy())
	defer done()
	h.api.commits = map[int][]string{7: {"fix: a thing"}}
	h.observe(adoptPR(7, "c0"), "check-failing:unit")
	h.adopt.openPRs = []map[string]any{openPR(50, "stranger", "NONE", "Supersedes #7.")}
	store := h.e.stageStoreOrShared()
	store.NoteAdoptionForced(stageKey("acme", "widget", 7), stagelabels.AdoptForcedByUnwritable, h.clock.now())
	h.clock.advance(time.Minute)
	h.observe(adoptPR(7, "c0", "stage/072-returned-to-contributor", "role/contributor", "author/clanker"), "check-failing:unit")
	if len(h.adopt.pulls) != 1 {
		t.Fatalf("pulls = %v, want the hive's copy", h.adopt.pulls)
	}
}

// Commits that can never be replayed are recorded as such, not as a failed try.
func TestCommitsThatCannotBeReplayedAreRecorded(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, adoptPolicy())
	defer done()
	h.api.commitDetails = map[int][]stageCommitFixture{7: {
		{sha: "c0", parents: []string{"c1"}, message: "fix: a\n\nCo-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>"},
		{sha: "c1", message: "fix: b"},
	}}
	h.observe(adoptPR(7, "c1"), "check-failing:unit")
	key, store := stageKey("acme", "widget", 7), h.e.stageStoreOrShared()
	store.NoteAdoptionForced(key, stagelabels.AdoptForcedByUnwritable, h.clock.now())
	h.clock.advance(time.Minute)
	h.observe(adoptPR(7, "c1", "stage/072-returned-to-contributor", "role/contributor", "author/clanker"), "check-failing:unit")
	if rec, _ := store.Get(key); len(h.adopt.pulls) != 0 || rec.CopyOutcomeOf("c1").Refused == "" {
		t.Fatalf("pulls = %v, outcome = %+v; want none and the reason", h.adopt.pulls, rec.CopyOutcome)
	}
}
