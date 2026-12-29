package github

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Stale approvals (hivecommons/hive#22901).
//
// A person approves a hive-authored PR, then the hive pushes. The approval
// may no longer cover what the PR holds: Prow's lgtm plugin strips `lgtm` on
// new changes, and nothing asked the approver to look again, so a green
// approved PR sat unmergeable until a person re-labelled it by hand. A person
// approves in one of two ways, and StaleApprovals reads both:
//
//   - a GitHub APPROVED review, submitted on a commit other than the head;
//   - Prow's `lgtm`, applied as a label or by a `/lgtm` comment before the
//     head was committed, and gone from the PR now (kubestellar/docs#7886,
//     where the PR had no review at all).
//
// The review-feedback sweep re-requests each such person's review once per
// head and posts one short note. The hive never approves or re-labels on a
// person's behalf.

const (
	// StaleApprovalViaReview marks an approval given as a GitHub review.
	StaleApprovalViaReview = "review"
	// StaleApprovalViaLGTM marks an approval given as Prow's `lgtm`.
	StaleApprovalViaLGTM = "lgtm"
)

// lgtmCommandPattern matches a `/lgtm` or `/lgtm cancel` command line.
var lgtmCommandPattern = regexp.MustCompile(`(?im)^\s*/lgtm(\s+cancel)?\s*$`)

// LGTMCancelCommandIn reports whether body carries a `/lgtm cancel` command
// line — a person withdrawing Prow's `lgtm`. It is the command
// lgtmCommandPattern and staleLGTMs honour, shared with the automerge
// package's `lgtm` restore pass, which must read the same withdrawal the
// same way instead of growing a second pattern that can drift.
func LGTMCancelCommandIn(body string) bool {
	for _, m := range lgtmCommandPattern.FindAllStringSubmatch(body, -1) {
		if strings.TrimSpace(m[1]) != "" {
			return true
		}
	}
	return false
}

// StaleApproval is a person's approval that predates the PR's head.
type StaleApproval struct {
	// Reviewer is the person whose approval is stale.
	Reviewer string
	// Via is StaleApprovalViaReview or StaleApprovalViaLGTM.
	Via string
	// ReviewID is the review's feedback id ("review:<id>"); "" for lgtm.
	ReviewID string
	// ReviewURL links the review, or the `/lgtm` comment; "" when the lgtm
	// was applied as a label.
	ReviewURL string
	// ApprovedSHA is the commit a review approved; "" for lgtm, which is not
	// bound to a commit.
	ApprovedSHA string
	// Rerequested is true when the sweep's marker for this reviewer on the
	// current head is already on the PR.
	Rerequested bool
}

// rawLabelEvent is one LabeledEvent or UnlabeledEvent on the PR's timeline.
type rawLabelEvent struct {
	Typename  string              `json:"__typename"`
	CreatedAt time.Time           `json:"createdAt"`
	Actor     *rawPRCommentAuthor `json:"actor"`
	Label     struct {
		Name string `json:"name"`
	} `json:"label"`
}

// staleApprovalInput is what StaleApprovals reads beyond the conversation.
type staleApprovalInput struct {
	// Head is the PR's head commit.
	Head string
	// HeadCommittedAt is when the head was committed; zero disables the
	// lgtm path.
	HeadCommittedAt time.Time
	// Labels are the PR's current labels.
	Labels []string
	// LabelEvents are the PR's label timeline events; nil when the read did
	// not fetch them (the REST fallback).
	LabelEvents []rawLabelEvent
}

// StaleApprovals returns each trusted person's approval that predates the
// head, reviews first, one entry per person, sorted by reviewer. isHive must
// accept only the hive's own identity; it reads the once-per-(reviewer,
// head) marker.
func StaleApprovals(raw rawPRConversation, in staleApprovalInput, isHuman func(*rawPRCommentAuthor) bool, isHive func(*rawPRCommentAuthor, string) bool) []StaleApproval {
	head := strings.ToLower(strings.TrimSpace(in.Head))
	if head == "" || isHuman == nil {
		return nil
	}
	lgtmOn := issueHasLabel(in.Labels, prowLgtmLabel)
	var out []StaleApproval
	seen := map[string]bool{}
	if !lgtmOn {
		// A present `lgtm` means Prow kept the approval (a pure rebase keeps
		// it, lgtm.store_tree_hash): the PR is still approved.
		for _, sa := range staleReviewApprovals(raw, head, isHuman) {
			seen[strings.ToLower(sa.Reviewer)] = true
			out = append(out, sa)
		}
		for _, sa := range staleLGTMs(raw, in, isHuman) {
			if !seen[strings.ToLower(sa.Reviewer)] {
				out = append(out, sa)
			}
		}
	}
	rerequested := rerequestedMarkers(raw, isHive)
	for i := range out {
		out[i].Rerequested = rerequested[strings.ToLower(out[i].Reviewer)+"@"+head]
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Reviewer) < strings.ToLower(out[j].Reviewer) })
	return out
}

// rerequestedMarkers is the set of "reviewer@head" keys the hive's own
// comments carry.
func rerequestedMarkers(raw rawPRConversation, isHive func(*rawPRCommentAuthor, string) bool) map[string]bool {
	out := map[string]bool{}
	if isHive == nil {
		return out
	}
	for _, rc := range raw.Comments.Nodes {
		if rc.Author == nil || !isHive(rc.Author, rc.Body) {
			continue
		}
		for _, m := range reviewRerequestedPattern.FindAllStringSubmatch(rc.Body, -1) {
			out[strings.ToLower(m[1])+"@"+strings.ToLower(m[2])] = true
		}
	}
	return out
}

// staleReviewApprovals returns each trusted person's standing APPROVED review
// submitted on a commit other than head. A standing review is the reviewer's
// latest APPROVED / CHANGES_REQUESTED / DISMISSED one, as in
// AddressedChangeRequests. Nothing is returned when some trusted person
// approved head: the PR then holds a current approval. A review that does
// not say which commit it approved is not judged.
func staleReviewApprovals(raw rawPRConversation, head string, isHuman func(*rawPRCommentAuthor) bool) []StaleApproval {
	standing := map[string]rawPRComment{}
	for _, rv := range raw.Reviews.Nodes {
		if rv.Author == nil || !opinionatedReviewStates[strings.ToUpper(rv.State)] {
			continue
		}
		login := strings.ToLower(strings.TrimSpace(rv.Author.Login))
		if login == "" {
			continue
		}
		if prev, ok := standing[login]; !ok || !rv.CreatedAt.Before(prev.CreatedAt) {
			standing[login] = rv
		}
	}
	var out []StaleApproval
	for _, rv := range standing {
		approved := trustedApprovalCommit(rv, isHuman)
		if approved == "" {
			continue
		}
		if approved == head {
			return nil // a current approval stands
		}
		out = append(out, StaleApproval{
			Reviewer:    rv.Author.Login,
			Via:         StaleApprovalViaReview,
			ReviewID:    string(PRCommentReview) + ":" + strconv.FormatInt(rv.DatabaseID, 10),
			ReviewURL:   rv.URL,
			ApprovedSHA: approved,
		})
	}
	return out
}

// trustedApprovalCommit is the commit a trusted person's APPROVED review was
// submitted on, lower-cased, or "" when rv is not one or names no commit.
func trustedApprovalCommit(rv rawPRComment, isHuman func(*rawPRCommentAuthor) bool) string {
	if !strings.EqualFold(rv.State, "APPROVED") || !isHuman(rv.Author) {
		return ""
	}
	if !feedbackTrustedAssociations[strings.ToUpper(rv.AuthorAssociation)] || HasAttributionTrailer(rv.Body) || rv.Commit == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(rv.Commit.OID))
}

// lgtmAction is one person's lgtm give or take.
type lgtmAction struct {
	login, url string
	at         time.Time
	give       bool
}

// staleLGTMs returns each person whose latest lgtm action gave `lgtm` before
// the head was committed, when the PR holds Prow's `approved` but `lgtm` is
// gone (kubestellar/docs#7886). A label event counts only when a person (not
// a bot or the hive) is its actor: applying a label already needs triage
// rights. A `/lgtm` comment counts only from a trusted association. A later
// `/lgtm cancel` or a label removal by that person withdraws their lgtm.
func staleLGTMs(raw rawPRConversation, in staleApprovalInput, isHuman func(*rawPRCommentAuthor) bool) []StaleApproval {
	if in.HeadCommittedAt.IsZero() || !issueHasLabel(in.Labels, prowApprovedLabel) {
		return nil
	}
	latest := map[string]lgtmAction{}
	record := func(a lgtmAction) {
		key := strings.ToLower(a.login)
		if prev, ok := latest[key]; !ok || !a.at.Before(prev.at) {
			latest[key] = a
		}
	}
	for _, ev := range in.LabelEvents {
		if !strings.EqualFold(ev.Label.Name, prowLgtmLabel) || !isHuman(ev.Actor) {
			continue
		}
		record(lgtmAction{login: strings.TrimSpace(ev.Actor.Login), at: ev.CreatedAt, give: ev.Typename == "LabeledEvent"})
	}
	for _, rc := range raw.Comments.Nodes {
		if !isHuman(rc.Author) || !feedbackTrustedAssociations[strings.ToUpper(rc.AuthorAssociation)] || HasAttributionTrailer(rc.Body) {
			continue
		}
		for _, m := range lgtmCommandPattern.FindAllStringSubmatch(rc.Body, -1) {
			record(lgtmAction{login: strings.TrimSpace(rc.Author.Login), url: rc.URL, at: rc.CreatedAt, give: m[1] == ""})
		}
	}
	var out []StaleApproval
	for _, a := range latest {
		if a.give && a.at.Before(in.HeadCommittedAt) {
			out = append(out, StaleApproval{Reviewer: a.login, Via: StaleApprovalViaLGTM, ReviewURL: a.url})
		}
	}
	return out
}

// StaleApprovalNote is the one short note posted when the hive re-requests
// the review of a person whose approval predates the head. It carries the
// same once-per-(reviewer, head) marker as ReviewRerequestedNote and names
// the reviewer in code (the re-request itself is the notification). It says
// only what the hive saw: a review on an earlier commit, or an lgtm that is
// no longer on the PR. Whether a review still counts depends on the repo's
// rules, so the note does not claim it was dropped.
func StaleApprovalNote(sa StaleApproval, head string) string {
	short := func(sha string) string {
		sha = strings.TrimSpace(sha)
		if len(sha) > rerequestNoteShortSHA {
			return sha[:rerequestNoteShortSHA]
		}
		return sha
	}
	var b strings.Builder
	b.WriteString(ReviewRerequestedMarker(sa.Reviewer, head))
	b.WriteString("\n")
	if sa.Via == StaleApprovalViaLGTM {
		lgtm := "`lgtm`"
		if sa.ReviewURL != "" {
			lgtm = "[`lgtm`](" + sa.ReviewURL + ")"
		}
		fmt.Fprintf(&b, "`%s` gave %s before the head moved to `%s`, and `lgtm` is no longer on this PR. The hive re-requested their review of the current head.\n\n", sa.Reviewer, lgtm, short(head))
	} else {
		review := "approval"
		if sa.ReviewURL != "" {
			review = "[approval](" + sa.ReviewURL + ")"
		}
		fmt.Fprintf(&b, "`%s`'s %s was given on `%s`; the head is now `%s`, so the approval predates the latest changes. The hive re-requested their review of the current head.\n\n", sa.Reviewer, review, short(sa.ApprovedSHA), short(head))
	}
	b.WriteString("The hive never re-applies an approval or `lgtm` on a person's behalf.")
	return b.String()
}
