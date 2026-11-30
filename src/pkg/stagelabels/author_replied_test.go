package stagelabels

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The author-replied reason round-trips with and without the person's change
// request, in any case, and nothing else parses as it.
func TestAuthorRepliedReasonParses(t *testing.T) {
	if got := AuthorRepliedReason(false); got != LaneReasonAuthorRepliedAfterNudge {
		t.Fatalf("reason = %q", got)
	}
	if got := AuthorRepliedReason(true); got != LaneReasonAuthorRepliedAfterNudge+LaneReasonAuthorRepliedPersonChangesSuffix {
		t.Fatalf("reason with changes = %q", got)
	}
	for _, tc := range []struct {
		reason        string
		ok, personCRs bool
	}{
		{AuthorRepliedReason(false), true, false},
		{AuthorRepliedReason(true), true, true},
		{" AUTHOR-REPLIED-AFTER-NUDGE ", true, false},
		{"author-replied-after-nudge:other", false, false},
		{"contributor-lane:changes-requested", false, false},
		{"", false, false},
	} {
		personCRs, ok := ParseAuthorReplied(tc.reason)
		if ok != tc.ok || personCRs != tc.personCRs {
			t.Errorf("ParseAuthorReplied(%q) = %v, %v; want %v, %v", tc.reason, personCRs, ok, tc.personCRs, tc.ok)
		}
	}
}

// The park's route names the author and the head, offers merge as is, give
// direction and Adopt now, and takes merge as is off the table while a
// person's change request stands.
func TestAuthorRepliedRoute(t *testing.T) {
	head := "2d4b7195abcdef0123456789"
	r := AuthorRepliedRoute(head, " contrib1 ", "")
	if r.Stage != NeedsDecision || r.Head != head || r.ActionsHeading != "Your options:" {
		t.Fatalf("route = %+v", r)
	}
	if len(r.Reasons) != 1 || !strings.Contains(r.Reasons[0], "(`contrib1`)") || !strings.Contains(r.Reasons[0], ShortSHA(head)) {
		t.Fatalf("reasons = %q", r.Reasons)
	}
	if len(r.Actions) != 3 || !strings.HasPrefix(r.Actions[0], "**Merge it as is**: approve") ||
		!strings.HasPrefix(r.Actions[1], "**Give direction**") || !strings.HasPrefix(r.Actions[2], "**Adopt now**") {
		t.Fatalf("actions = %q", r.Actions)
	}

	over := AuthorRepliedRoute(head, "", " maint1 ")
	if !strings.HasPrefix(over.Reasons[0], "The PR's author replied") {
		t.Fatalf("no author: reasons = %q", over.Reasons)
	}
	if !strings.Contains(over.Actions[0], "not on offer while `maint1`'s change request stands") {
		t.Fatalf("person's change request: actions = %q", over.Actions)
	}
}

// The hold is kept once per head with its time and the person whose change
// request stood; a later mark of the same head keeps the first, a new head
// replaces it, and an adoption clears it.
func TestStoreAuthorReplied(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	s := NewStore(filepath.Join(t.TempDir(), "stages.json"), func() time.Time { return t0 })
	s.MarkAuthorReplied("missing", "aaa", "", t0) // unknown key: no-op
	if _, ok := s.Get("missing"); ok {
		t.Fatal("MarkAuthorReplied created a record")
	}

	key := Key("acme/widgets", 7)
	s.Observe(key, ReturnedToContributor, "contributor-lane:changes-requested")
	s.MarkAuthorReplied(key, "", "", t0) // no head: no-op
	if r, _ := s.Get(key); r.AuthorReplied("") || r.AuthorRepliedHead != "" {
		t.Fatalf("an empty head was marked: %+v", r)
	}

	s.MarkAuthorReplied(key, "aaa", "maint1", t0)
	r, _ := s.Get(key)
	if !r.AuthorReplied("aaa") || r.AuthorReplied("bbb") || !r.AuthorRepliedAt.Equal(t0) || r.AuthorRepliedChangesBy != "maint1" {
		t.Fatalf("after mark: %+v", r)
	}
	s.MarkAuthorReplied(key, "aaa", "", t0.Add(time.Hour)) // same head: first mark kept
	if r, _ := s.Get(key); !r.AuthorRepliedAt.Equal(t0) || r.AuthorRepliedChangesBy != "maint1" {
		t.Fatalf("same head re-marked: %+v", r)
	}
	s.MarkAuthorReplied(key, "bbb", "", t0.Add(time.Hour))
	if r, _ := s.Get(key); !r.AuthorReplied("bbb") || r.AuthorReplied("aaa") || r.AuthorRepliedChangesBy != "" {
		t.Fatalf("new head: %+v", r)
	}

	s.MarkAdoptedInPlace(key, "bbb", "contributor-offline", t0.Add(2*time.Hour))
	if r, _ := s.Get(key); r.AuthorReplied("bbb") || !r.AuthorRepliedAt.IsZero() {
		t.Fatalf("in-place adoption kept the hold: %+v", r)
	}
	s.MarkAuthorReplied(key, "ccc", "", t0.Add(3*time.Hour))
	s.MarkAdopted(key, "ccc", 90, t0.Add(4*time.Hour))
	if r, _ := s.Get(key); r.AuthorReplied("ccc") {
		t.Fatalf("supersede adoption kept the hold: %+v", r)
	}
}

// A head an approval answered after the author's reply is summarised as the
// review having asked for changes and who approved it as is, not as an
// approve verdict; the approver is named once.
func TestSummaryNamesTheAuthorReplyApprover(t *testing.T) {
	got := summarize(Evidence{Head: "2d4b7195abcdef", Verdict: VerdictApproved, ApprovedAsIsBy: "maint1", HumanApprover: "maint1"})
	if !strings.Contains(got, "the review asked for changes @2d4b719; approved as is by @maint1 after the author's reply") || strings.Contains(got, "verdict approved") || strings.Count(got, "maint1") != 1 {
		t.Fatalf("summary = %q", got)
	}
	if plain := summarize(Evidence{Head: "2d4b7195abcdef", Verdict: VerdictApproved, HumanApprover: "maint1"}); !strings.Contains(plain, "verdict approved @2d4b719") || !strings.Contains(plain, "approved by @maint1") {
		t.Fatalf("plain approval summary = %q", plain)
	}
}

// An approved-as-is hold an earlier release recorded is no hold now.
func TestAdoptionBlockedIgnoresLegacyApprovedAsIs(t *testing.T) {
	r := Record{AdoptBlockedHead: "aaa", AdoptBlockedBy: AdoptBlockedLegacyApprovedAsIs}
	if got := r.AdoptionBlocked("aaa"); got != "" {
		t.Fatalf("AdoptionBlocked = %q", got)
	}
	r.AdoptBlockedBy = AdoptBlockedHumanClaim
	if got := r.AdoptionBlocked("aaa"); got != AdoptBlockedHumanClaim {
		t.Fatalf("AdoptionBlocked = %q", got)
	}
}
