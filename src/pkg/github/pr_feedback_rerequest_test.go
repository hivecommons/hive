package github

import (
	"strings"
	"testing"
	"time"
)

type rawThreadComments = struct {
	Nodes []rawPRComment `json:"nodes"`
}

func addressed(c *Client, raw rawPRConversation, head string) []AddressedChangeRequest {
	return AddressedChangeRequests(raw, head, c.isHumanFeedbackAuthor, c.isHiveIdentityComment)
}

func reviewerNames(acrs []AddressedChangeRequest) string {
	names := make([]string, 0, len(acrs))
	for _, a := range acrs {
		names = append(names, a.Reviewer)
	}
	return strings.Join(names, ",")
}

// changeRequestConversation is a maintainer's CHANGES_REQUESTED review with a
// body and one inline comment, before the hive answered anything.
func changeRequestConversation(at time.Time) rawPRConversation {
	line := 42
	var raw rawPRConversation
	raw.Reviews.Nodes = []rawPRComment{{DatabaseID: 900, URL: "https://x/review-900", Body: "please drop the privileged flag", State: "CHANGES_REQUESTED", CreatedAt: at, AuthorAssociation: "MEMBER", Author: &rawPRCommentAuthor{Login: "Danathar", Typename: "User"}}}
	raw.ReviewThreads.Nodes = []rawPRCommentThread{{ID: "T1", Path: "sandbox/podman.go", Line: &line, Comments: rawThreadComments{Nodes: []rawPRComment{
		rawComment(901, "Danathar", "User", "MEMBER", "check the containment posture", at),
	}}}}
	return raw
}

func TestAddressedChangeRequests(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")
	at := time.Date(2026, 11, 22, 19, 32, 0, 0, time.UTC)
	handled := func(ids ...string) rawPRComment {
		return rawComment(1000, "hive[bot]", "Bot", "NONE", "addressed.\n"+FeedbackHandledMarker(ids), at.Add(time.Hour))
	}

	t.Run("nothing handled", func(t *testing.T) {
		if got := addressed(c, changeRequestConversation(at), "abc"); len(got) != 0 {
			t.Fatalf("got %v, want none", reviewerNames(got))
		}
	})
	t.Run("every point named by the feedback-handled marker", func(t *testing.T) {
		raw := changeRequestConversation(at)
		raw.Comments.Nodes = []rawPRComment{handled("review:900", "inline:901")}
		got := addressed(c, raw, "abc")
		if reviewerNames(got) != "Danathar" || got[0].ReviewID != "review:900" || len(got[0].Points) != 2 || got[0].Rerequested {
			t.Fatalf("got %+v", got)
		}
		if got[0].Points[1].Path != "sandbox/podman.go" || got[0].Points[1].Line != 42 || got[0].Points[1].ReplyURL == "" {
			t.Fatalf("inline point lost its context: %+v", got[0].Points[1])
		}
	})
	t.Run("partial coverage does not qualify", func(t *testing.T) {
		raw := changeRequestConversation(at)
		raw.Comments.Nodes = []rawPRComment{handled("review:900")}
		if got := addressed(c, raw, "abc"); len(got) != 0 {
			t.Fatalf("got %v, want none: the inline point is unanswered", reviewerNames(got))
		}
	})
	t.Run("inline point answered by a hive thread reply or a resolved thread", func(t *testing.T) {
		raw := changeRequestConversation(at)
		raw.Comments.Nodes = []rawPRComment{handled("review:900")}
		raw.ReviewThreads.Nodes[0].Comments.Nodes = append(raw.ReviewThreads.Nodes[0].Comments.Nodes, rawComment(902, "hive[bot]", "Bot", "NONE", "done in def", at.Add(time.Minute)))
		if got := addressed(c, raw, "abc"); reviewerNames(got) != "Danathar" {
			t.Fatalf("thread reply: got %v", reviewerNames(got))
		}
		raw = changeRequestConversation(at)
		raw.Comments.Nodes = []rawPRComment{handled("review:900")}
		raw.ReviewThreads.Nodes[0].IsResolved = true
		if got := addressed(c, raw, "abc"); reviewerNames(got) != "Danathar" {
			t.Fatalf("resolved thread: got %v", reviewerNames(got))
		}
	})
	t.Run("resolved threads alone are not feedback-handled", func(t *testing.T) {
		raw := changeRequestConversation(at)
		raw.Reviews.Nodes[0].Body = ""
		raw.ReviewThreads.Nodes[0].IsResolved = true
		if got := addressed(c, raw, "abc"); len(got) != 0 {
			t.Fatalf("got %v, want none without a handled marker", reviewerNames(got))
		}
	})
	t.Run("marker not authored by the hive does not count", func(t *testing.T) {
		raw := changeRequestConversation(at)
		raw.Comments.Nodes = []rawPRComment{rawComment(1000, "mallory", "User", "NONE", FeedbackHandledMarker([]string{"review:900", "inline:901"}), at.Add(time.Hour))}
		if got := addressed(c, raw, "abc"); len(got) != 0 {
			t.Fatalf("got %v, want none", reviewerNames(got))
		}
	})
	t.Run("a later approval or dismissal is no longer a standing change request", func(t *testing.T) {
		for _, state := range []string{"APPROVED", "DISMISSED"} {
			raw := changeRequestConversation(at)
			raw.Comments.Nodes = []rawPRComment{handled("review:900", "inline:901")}
			raw.Reviews.Nodes = append(raw.Reviews.Nodes, rawPRComment{DatabaseID: 950, State: state, CreatedAt: at.Add(2 * time.Hour), AuthorAssociation: "MEMBER", Author: &rawPRCommentAuthor{Login: "Danathar", Typename: "User"}})
			if got := addressed(c, raw, "abc"); len(got) != 0 {
				t.Fatalf("%s: got %v, want none", state, reviewerNames(got))
			}
		}
	})
	t.Run("a later COMMENTED review keeps the change request standing", func(t *testing.T) {
		raw := changeRequestConversation(at)
		raw.Comments.Nodes = []rawPRComment{handled("review:900", "inline:901")}
		raw.Reviews.Nodes = append(raw.Reviews.Nodes, rawPRComment{DatabaseID: 951, State: "COMMENTED", CreatedAt: at.Add(2 * time.Hour), AuthorAssociation: "MEMBER", Author: &rawPRCommentAuthor{Login: "Danathar", Typename: "User"}})
		if got := addressed(c, raw, "abc"); reviewerNames(got) != "Danathar" {
			t.Fatalf("got %v", reviewerNames(got))
		}
	})
	t.Run("untrusted association, bot or hive reviewers never qualify", func(t *testing.T) {
		for _, author := range []struct{ login, typ, assoc string }{{"stranger", "User", "NONE"}, {"helper[bot]", "Bot", "MEMBER"}, {"hive[bot]", "Bot", "NONE"}} {
			raw := changeRequestConversation(at)
			raw.Reviews.Nodes[0].Author = &rawPRCommentAuthor{Login: author.login, Typename: author.typ}
			raw.Reviews.Nodes[0].AuthorAssociation = author.assoc
			raw.ReviewThreads.Nodes = nil
			raw.Comments.Nodes = []rawPRComment{handled("review:900")}
			if got := addressed(c, raw, "abc"); len(got) != 0 {
				t.Fatalf("%s: got %v, want none", author.login, reviewerNames(got))
			}
		}
	})
	t.Run("hive review of the current head confirming the fix answers it", func(t *testing.T) {
		hiveReview := func(state, body, oid string) rawPRComment {
			rc := rawComment(1100, "hive[bot]", "Bot", "NONE", body, at.Add(time.Hour))
			rc.State, rc.Commit = state, &rawPRReviewCommit{OID: oid}
			return rc
		}
		raw := changeRequestConversation(at)
		raw.Reviews.Nodes = append(raw.Reviews.Nodes, hiveReview("COMMENTED", "@danathar, your requested change is fixed at this head", "ABC"))
		got := addressed(c, raw, "abc")
		if reviewerNames(got) != "Danathar" || len(got[0].Points) != 2 || got[0].Points[1].ReplyURL == "" {
			t.Fatalf("got %+v", got)
		}
		for name, rv := range map[string]rawPRComment{
			"does not name the reviewer":    hiveReview("COMMENTED", "looks fine", "abc"),
			"mention without a fixed claim": hiveReview("COMMENTED", "@danathar, can you take another look?", "abc"),
			"negated":                       hiveReview("COMMENTED", "@danathar this is not fixed yet", "abc"),
			"question":                      hiveReview("COMMENTED", "@danathar is this fixed?", "abc"),
			"other login prefix":            hiveReview("COMMENTED", "@danathar2 fixed", "abc"),
			"older head":                    hiveReview("COMMENTED", "@danathar fixed", "def"),
			"requests changes":              hiveReview("CHANGES_REQUESTED", "@danathar fixed but a new bug", "abc"),
		} {
			raw := changeRequestConversation(at)
			raw.Reviews.Nodes = append(raw.Reviews.Nodes, rv)
			if got := addressed(c, raw, "abc"); len(got) != 0 {
				t.Fatalf("%s: got %v, want none", name, reviewerNames(got))
			}
		}
	})
	t.Run("marker for the current head marks it re-requested; another head does not", func(t *testing.T) {
		raw := changeRequestConversation(at)
		raw.Comments.Nodes = []rawPRComment{handled("review:900", "inline:901"), rawComment(1001, "hive[bot]", "Bot", "NONE", ReviewRerequestedMarker("Danathar", "ABC")+"\nnote", at.Add(2*time.Hour))}
		if got := addressed(c, raw, "abc"); len(got) != 1 || !got[0].Rerequested {
			t.Fatalf("current head: got %+v", got)
		}
		if got := addressed(c, raw, "def"); len(got) != 1 || got[0].Rerequested {
			t.Fatalf("new head: got %+v", got)
		}
	})
}

func TestReviewRerequestedNote(t *testing.T) {
	acr := AddressedChangeRequest{Reviewer: "Danathar", ReviewURL: "https://x/review-900", Points: []AddressedPoint{
		{ID: "review:900", URL: "https://x/review-900", Excerpt: "please drop the privileged flag", ReplyURL: "https://x/c1"},
		{ID: "inline:901", Path: "sandbox/podman.go", Line: 42, URL: "https://x/r901"},
	}}
	note := ReviewRerequestedNote(acr, "abc1234def5678")
	for _, want := range []string{ReviewRerequestedMarker("Danathar", "abc1234def5678"), "`abc1234`", "please drop the privileged flag", "[`sandbox/podman.go:42`](https://x/r901)", "(thread resolved)", "([handled](https://x/c1))", "never dismisses"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "@Danathar") {
		t.Fatalf("note must not @-mention the reviewer:\n%s", note)
	}
	if !strings.HasPrefix(note, ReviewRerequestedMarkerPrefix) {
		t.Fatalf("note must open with the marker:\n%s", note)
	}
}

// hivecommons/hive#22901: a maintainer approved, then the hive pushed. The
// approval is stale on the new head, so its reviewer is reported once per
// head; a current approval from anyone, or the marker on the head, stops it.
func TestStaleApprovals(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")
	at := time.Date(2026, 12, 10, 18, 0, 55, 0, time.UTC)
	approval := func(id int64, login, sha string, when time.Time) rawPRComment {
		rv := rawComment(id, login, "User", "MEMBER", "", when)
		rv.State = "APPROVED"
		rv.Commit = &rawPRReviewCommit{OID: sha}
		return rv
	}
	stale := func(raw rawPRConversation, head string) []StaleApproval {
		return StaleApprovals(raw, staleApprovalInput{Head: head}, c.isHumanFeedbackAuthor, c.isHiveIdentityComment)
	}

	var raw rawPRConversation
	raw.Reviews.Nodes = []rawPRComment{approval(900, "Danathar", "aaa1111", at)}
	if got := stale(raw, "aaa1111"); len(got) != 0 {
		t.Fatalf("approval on the head is current: got %+v", got)
	}
	got := stale(raw, "bbb2222")
	if len(got) != 1 || got[0].Reviewer != "Danathar" || got[0].ApprovedSHA != "aaa1111" || got[0].ReviewID != "review:900" || got[0].Rerequested {
		t.Fatalf("got %+v, want Danathar's approval stale on the new head", got)
	}
	note := StaleApprovalNote(got[0], "bbb2222")
	for _, want := range []string{ReviewRerequestedMarker("Danathar", "bbb2222"), "aaa1111", "bbb2222", "predates the latest changes", "never re-applies"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "dropped") {
		t.Errorf("a review note must not claim the approval was dropped:\n%s", note)
	}
	if got := StaleApprovals(raw, staleApprovalInput{Head: "bbb2222", Labels: []string{"lgtm"}}, c.isHumanFeedbackAuthor, c.isHiveIdentityComment); len(got) != 0 {
		t.Fatalf("lgtm still on the PR (Prow kept it across a rebase): got %+v", got)
	}

	raw.Comments.Nodes = []rawPRComment{rawComment(1000, "hive[bot]", "Bot", "NONE", note, at.Add(time.Hour))}
	if got := stale(raw, "bbb2222"); len(got) != 1 || !got[0].Rerequested {
		t.Fatalf("marker on the head: got %+v, want Rerequested", got)
	}
	if got := stale(raw, "ccc3333"); len(got) != 1 || got[0].Rerequested {
		t.Fatalf("a newer head acts again: got %+v", got)
	}

	raw.Comments.Nodes = nil
	raw.Reviews.Nodes = append(raw.Reviews.Nodes, approval(901, "alice", "bbb2222", at.Add(time.Hour)))
	if got := stale(raw, "bbb2222"); len(got) != 0 {
		t.Fatalf("a current approval stands: got %+v", got)
	}

	raw.Reviews.Nodes = []rawPRComment{approval(900, "Danathar", "aaa1111", at)}
	cr := rawComment(902, "Danathar", "User", "MEMBER", "wait", at.Add(time.Minute))
	cr.State = "CHANGES_REQUESTED"
	raw.Reviews.Nodes = append(raw.Reviews.Nodes, cr)
	if got := stale(raw, "bbb2222"); len(got) != 0 {
		t.Fatalf("a later change request replaces the approval: got %+v", got)
	}

	raw.Reviews.Nodes = []rawPRComment{approval(900, "Danathar", "", at)}
	if got := stale(raw, "bbb2222"); len(got) != 0 {
		t.Fatalf("an approval with no commit is not judged: got %+v", got)
	}
}

// kubestellar/docs#7886: a person applied the lgtm label (no review at all),
// the hive pushed, and Prow removed lgtm while approved stayed. The person is
// reported once; a /lgtm comment counts the same way; a later withdrawal, an
// lgtm after the head, a present lgtm or a missing approved label stop it.
func TestStaleApprovals_LGTMLabel(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")
	at := time.Date(2026, 12, 10, 18, 0, 55, 0, time.UTC)
	headAt := at.Add(25 * time.Minute)
	ev := func(typ, login, typename, label string, when time.Time) rawLabelEvent {
		e := rawLabelEvent{Typename: typ, CreatedAt: when, Actor: &rawPRCommentAuthor{Typename: typename, Login: login}}
		e.Label.Name = label
		return e
	}
	in := staleApprovalInput{Head: "ccc3333", HeadCommittedAt: headAt, Labels: []string{"approved", "size/XXL"}, LabelEvents: []rawLabelEvent{
		ev("LabeledEvent", "clubanderson", "User", "lgtm", at),
		ev("LabeledEvent", "clubanderson", "User", "approved", at.Add(time.Second)),
		ev("UnlabeledEvent", "kubestellar-prow[bot]", "Bot", "lgtm", headAt.Add(time.Minute)),
	}}
	stale := func(raw rawPRConversation, in staleApprovalInput) []StaleApproval {
		return StaleApprovals(raw, in, c.isHumanFeedbackAuthor, c.isHiveIdentityComment)
	}

	var raw rawPRConversation
	got := stale(raw, in)
	if len(got) != 1 || got[0].Reviewer != "clubanderson" || got[0].Via != StaleApprovalViaLGTM || got[0].Rerequested {
		t.Fatalf("got %+v, want clubanderson's lgtm stale", got)
	}
	note := StaleApprovalNote(got[0], "ccc3333")
	for _, want := range []string{ReviewRerequestedMarker("clubanderson", "ccc3333"), "`lgtm` is no longer on this PR", "never re-applies"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
	}

	raw.Comments.Nodes = []rawPRComment{rawComment(1000, "hive[bot]", "Bot", "NONE", note, headAt.Add(time.Hour))}
	if got := stale(raw, in); len(got) != 1 || !got[0].Rerequested {
		t.Fatalf("marker on the head: got %+v, want Rerequested", got)
	}
	raw.Comments.Nodes = nil

	for name, mod := range map[string]func(staleApprovalInput) staleApprovalInput{
		"lgtm present":     func(in staleApprovalInput) staleApprovalInput { in.Labels = append(in.Labels, "lgtm"); return in },
		"no approved":      func(in staleApprovalInput) staleApprovalInput { in.Labels = []string{"size/XXL"}; return in },
		"no head date":     func(in staleApprovalInput) staleApprovalInput { in.HeadCommittedAt = time.Time{}; return in },
		"lgtm after head":  func(in staleApprovalInput) staleApprovalInput { in.HeadCommittedAt = at.Add(-time.Minute); return in },
		"bot applied lgtm": func(in staleApprovalInput) staleApprovalInput { in.LabelEvents = in.LabelEvents[2:]; return in },
		"person removed it": func(in staleApprovalInput) staleApprovalInput {
			in.LabelEvents = append([]rawLabelEvent{}, in.LabelEvents...)
			in.LabelEvents = append(in.LabelEvents, ev("UnlabeledEvent", "clubanderson", "User", "lgtm", at.Add(time.Minute)))
			return in
		},
	} {
		if got := stale(raw, mod(in)); len(got) != 0 {
			t.Errorf("%s: got %+v, want none", name, got)
		}
	}

	byComment := in
	byComment.LabelEvents = nil
	raw.Comments.Nodes = []rawPRComment{rawComment(1001, "Danathar", "User", "MEMBER", "looks fine\n/lgtm", at)}
	if got := stale(raw, byComment); len(got) != 1 || got[0].Reviewer != "Danathar" || got[0].ReviewURL == "" {
		t.Fatalf("/lgtm comment: got %+v, want Danathar", got)
	}
	raw.Comments.Nodes = append(raw.Comments.Nodes, rawComment(1002, "Danathar", "User", "MEMBER", "/lgtm cancel", at.Add(time.Minute)))
	if got := stale(raw, byComment); len(got) != 0 {
		t.Fatalf("/lgtm cancel withdraws it: got %+v", got)
	}
	raw.Comments.Nodes = []rawPRComment{rawComment(1003, "drive-by", "User", "NONE", "/lgtm", at)}
	if got := stale(raw, byComment); len(got) != 0 {
		t.Fatalf("an untrusted /lgtm is not an approval: got %+v", got)
	}

	raw.Comments.Nodes = nil
	approval := rawComment(900, "clubanderson", "User", "MEMBER", "", at)
	approval.State = "APPROVED"
	approval.Commit = &rawPRReviewCommit{OID: "aaa1111"}
	raw.Reviews.Nodes = []rawPRComment{approval}
	if got := stale(raw, in); len(got) != 1 || got[0].Via != StaleApprovalViaReview {
		t.Fatalf("review and lgtm by one person report once, as the review: got %+v", got)
	}
}

// LGTMCancelCommandIn is the one matcher for a person's `/lgtm cancel`: the
// automerge `lgtm` restore pass reads the same withdrawal the stale-approval
// sweep honours instead of growing a second pattern that can drift.
func TestLGTMCancelCommandIn(t *testing.T) {
	tests := []struct {
		body string
		want bool
	}{
		{body: "/lgtm cancel", want: true},
		{body: "  /lgtm cancel  ", want: true},
		{body: "looks good\n/lgtm cancel\nthanks", want: true},
		{body: "/LGTM CANCEL", want: true},
		{body: "/lgtm", want: false},
		{body: "/lgtm cancel please", want: false},
		{body: "please /lgtm cancel", want: false},
		{body: "/lgtm-cancel", want: false},
		{body: "", want: false},
	}
	for _, tc := range tests {
		if got := LGTMCancelCommandIn(tc.body); got != tc.want {
			t.Errorf("LGTMCancelCommandIn(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}
