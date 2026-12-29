package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// An ended hive task's draft is unfinished work (hivecommons/hive#26549).
//
// Since hivecommons/hive#25907 a draft pull request withholds nothing: its
// ledger claim is marked NeverMerges and the issue is offered again. For a
// person's own draft that is right. For a draft a hive task opened on a
// branch of the managed repository it is not: the next worker did the work
// again and was refused at `gh pr create`, because the draft still covers
// the issue (bin/gh-wrapper.sh, _contributor_pr_create_cover_check). The
// relay's issue hand-out therefore reads such a draft once and either tells
// the worker to finish it on its branch, or does not hand the issue out.

const (
	// unfinishedDraftQuietFor is how long an ended task's draft must go
	// without an update before the issue is handed out as "finish this pull
	// request" work. It is twice the draft-first settle default.
	unfinishedDraftQuietFor = 30 * time.Minute
	// forkDraftMaxWithhold is the longest a fork's draft withholds its issue
	// for a takeover, counted from when the draft was opened. The draft's
	// author can move updated_at at will, but not this.
	forkDraftMaxWithhold = 24 * time.Hour
	// unfinishedDraftRESTCaller tags the one pull request read.
	unfinishedDraftRESTCaller = "hive:contribute_unfinished_draft"
	// unfinishedDraftPromptHeading opens the section the assignment prompt
	// gets; tests look for it.
	unfinishedDraftPromptHeading = "UNFINISHED DRAFT PULL REQUEST"
)

// unfinishedDraftFacts is what the hub reads from GitHub about the draft
// pull request that covers an issue.
type unfinishedDraftFacts struct {
	Open      bool
	Draft     bool
	HeadRepo  string
	BaseRepo  string
	HeadRef   string
	Body      string
	Labels    []string
	URL       string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// unfinishedDraft names the draft a worker is told to finish.
type unfinishedDraft struct {
	Number int
	URL    string
	Branch string
	// HeldBy is who is fixing the draft now (unfinishedDraftHeld).
	HeldBy string
	// QuietAt is when a draft that is too fresh goes on offer
	// (unfinishedDraftFresh); zero when its last update is not known.
	QuietAt time.Time
}

// unfinishedDraftVerdict is what the hand-out does with an issue.
type unfinishedDraftVerdict int

const (
	// unfinishedDraftNone: no hive task's draft covers the issue; hand it
	// out as fresh work, as before.
	unfinishedDraftNone unfinishedDraftVerdict = iota
	// unfinishedDraftAdopt: hand the issue out and tell the worker to
	// finish the draft.
	unfinishedDraftAdopt
	// unfinishedDraftFresh: the draft was updated too recently; nobody is
	// handed the issue yet.
	unfinishedDraftFresh
	// unfinishedDraftCannotPush: this relay cannot push to the draft's
	// branch; it is not handed the issue.
	unfinishedDraftCannotPush
	// unfinishedDraftHeld: another worker was handed the draft itself as
	// rework; nobody is handed the issue meanwhile.
	unfinishedDraftHeld
	// unfinishedDraftTakeover: a contributor's hive task left the draft on a
	// branch of its fork, and the hive's takeover clock still runs on it.
	// Nobody is handed the issue as fresh work meanwhile.
	unfinishedDraftTakeover
)

// isUnfinishedTaskDraft reports whether f is a hive task's draft
// (isHiveTaskDraft) on a branch of repoFull itself, which another worker can
// be told to finish.
func isUnfinishedTaskDraft(repoFull string, f unfinishedDraftFacts) bool {
	return strings.EqualFold(strings.TrimSpace(f.HeadRepo), strings.TrimSpace(repoFull)) && isHiveTaskDraft(repoFull, f)
}

// isHiveTaskDraft reports whether f is a hive task's own unfinished draft
// into repoFull (owner/name), on a branch of repoFull or of a fork: open, a
// draft, with the hive's identity footer or attribution trailer in its body,
// not a draft-first draft, with no do-not-merge label other than prow's
// work-in-progress label, and not held. A person's own draft has no hive
// mark in its body and is never one.
func isHiveTaskDraft(repoFull string, f unfinishedDraftFacts) bool {
	if !f.Open || !f.Draft || strings.TrimSpace(f.HeadRef) == "" {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(f.BaseRepo), strings.TrimSpace(repoFull)) {
		return false
	}
	if ghpkg.HasDraftFirstMarker(f.Body) {
		return false
	}
	if _, marked := ghpkg.HiveMarkerAgent(f.Body); !marked {
		return false
	}
	for _, label := range f.Labels {
		name := strings.TrimSpace(label)
		if strings.EqualFold(name, prowWIPLabel) {
			continue
		}
		if ghpkg.IsNeverMergeLabel(name) {
			return false
		}
	}
	return !ghpkg.HasHoldLabel(f.Labels)
}

// unfinishedDraftFactsFromPR copies the fields the draft check needs.
func unfinishedDraftFactsFromPR(pr *gh.PullRequest) unfinishedDraftFacts {
	if pr == nil {
		return unfinishedDraftFacts{}
	}
	f := unfinishedDraftFacts{
		Open:      strings.EqualFold(pr.GetState(), "open") && !pr.GetMerged(),
		Draft:     pr.GetDraft(),
		HeadRepo:  pr.GetHead().GetRepo().GetFullName(),
		BaseRepo:  pr.GetBase().GetRepo().GetFullName(),
		HeadRef:   pr.GetHead().GetRef(),
		Body:      pr.GetBody(),
		URL:       pr.GetHTMLURL(),
		CreatedAt: pr.GetCreatedAt().Time,
		UpdatedAt: pr.GetUpdatedAt().Time,
	}
	for _, label := range pr.Labels {
		f.Labels = append(f.Labels, label.GetName())
	}
	return f
}

// readUnfinishedDraftFacts reads pull request repoFull#number. read is false,
// with a nil error, when the hub has no GitHub client: the caller then keeps
// the fresh-work behaviour.
func (h *ContributeWSHub) readUnfinishedDraftFacts(ctx context.Context, repoFull string, number int) (facts unfinishedDraftFacts, read bool, err error) {
	if h.unfinishedDraftHook != nil {
		facts, err = h.unfinishedDraftHook(ctx, repoFull, number)
		return facts, err == nil, err
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return unfinishedDraftFacts{}, false, nil
	}
	client := h.server.deps.GHClient.GoGitHub()
	owner, name, ok := strings.Cut(strings.TrimSpace(repoFull), "/")
	if client == nil || !ok || owner == "" || name == "" {
		return unfinishedDraftFacts{}, false, nil
	}
	pr, _, err := client.PullRequests.Get(ghpkg.WithRESTCaller(ctx, unfinishedDraftRESTCaller), owner, name, number)
	if err != nil {
		return unfinishedDraftFacts{}, false, err
	}
	return unfinishedDraftFactsFromPR(pr), true, nil
}

// unfinishedDraftFor decides, for one issue the relay hand-out is about to
// assign to username, whether an ended hive task's draft covers it. It makes
// at most one pull request read, and only for an issue whose ledger claim is
// an open never-merge claim in the same repository. A failed read is an
// error: the caller does not assign on an unknown answer.
func (h *ContributeWSHub) unfinishedDraftFor(ctx context.Context, repoFull string, number int, forge, username string, now time.Time) (*unfinishedDraft, unfinishedDraftVerdict, error) {
	if forge != "" && forge != config.ForgeGitHub {
		return nil, unfinishedDraftNone, nil
	}
	claim, ok := h.neverMergePRClaim(repoFull, number)
	if !ok {
		return nil, unfinishedDraftNone, nil
	}
	// Asked before the draft is read and whoever owns its branch: a draft on
	// a contributor's fork is finished from the fix queue too.
	if holder, held := h.draftFixHolder(h.draftFixStores(now), repoFull, claim.PRNumber); held {
		return &unfinishedDraft{Number: claim.PRNumber, URL: claim.PRURL, HeldBy: holder.Holder}, unfinishedDraftHeld, nil
	}
	facts, read, err := h.readUnfinishedDraftFacts(ctx, repoFull, claim.PRNumber)
	if err != nil {
		return nil, unfinishedDraftNone, fmt.Errorf("draft pull request #%d that covers the issue could not be read: %w", claim.PRNumber, err)
	}
	if !read || !isHiveTaskDraft(repoFull, facts) || h.server.deps.GHClient.IsHeldLabels(facts.Labels) {
		return nil, unfinishedDraftNone, nil
	}
	prURL := strings.TrimSpace(facts.URL)
	if prURL == "" {
		prURL = claim.PRURL
	}
	draft := &unfinishedDraft{Number: claim.PRNumber, URL: prURL, Branch: strings.TrimSpace(facts.HeadRef)}
	if !isUnfinishedTaskDraft(repoFull, facts) {
		// The sweep takes over no draft that is parked for a person.
		if !hasLabelFold(facts.Labels, config.DefaultNeedsHumanLabel) && h.server.draftTakeoverPending(facts.CreatedAt, facts.UpdatedAt, now) {
			return draft, unfinishedDraftTakeover, nil
		}
		return nil, unfinishedDraftNone, nil
	}
	if facts.UpdatedAt.IsZero() || now.Sub(facts.UpdatedAt) < unfinishedDraftQuietFor {
		if !facts.UpdatedAt.IsZero() {
			draft.QuietAt = facts.UpdatedAt.Add(unfinishedDraftQuietFor)
		}
		return draft, unfinishedDraftFresh, nil
	}
	if !h.contributorCanPush(repoFull, username) {
		return draft, unfinishedDraftCannotPush, nil
	}
	return draft, unfinishedDraftAdopt, nil
}

// draftTakeoverPending reports whether the hive may still take over a
// contributor's draft that was opened at createdAt and last moved at movedAt:
// the longest wait of automerge.DraftAdoption, plus unfinishedDraftQuietFor for
// the sweep to stage it and a worker to be given it. After that the issue is
// handed out again, so a draft the hive never takes over cannot keep its issue
// from everybody. Neither can one that its author keeps moving:
// forkDraftMaxWithhold, or that window when an operator set longer waits, ends
// the hold however recent movedAt is. It is false when the hive takes no draft
// over.
func (s *Server) draftTakeoverPending(createdAt, movedAt, now time.Time) bool {
	if s == nil || s.deps == nil || s.deps.Config == nil || movedAt.IsZero() {
		return false
	}
	clock := s.stageTrackerAdoptionClock()
	if !clock.Enabled || !s.deps.Config.HubView().DraftTakeoverEnabled() {
		return false
	}
	// A heartbeat extends the offline wait by at most one more window.
	wait := max(clock.GraceOnline, clock.GraceOffline, 2*clock.AdoptAfterOffline, clock.AdoptAfterUnregistered)
	window := wait + unfinishedDraftQuietFor
	if !createdAt.IsZero() && now.Sub(createdAt) >= max(forkDraftMaxWithhold, window) {
		return false
	}
	return now.Sub(movedAt) < window
}

// unfinishedDraftTakeoverReason is the live-check refusal for an issue whose
// draft is on a contributor's fork and still has its takeover clock running.
func unfinishedDraftTakeoverReason(d unfinishedDraft) string {
	return fmt.Sprintf("draft pull request #%d from a contributor's fork covers the issue; the hive hands that draft to a worker when nobody moves it, so the issue is not handed out as fresh work meanwhile", d.Number)
}

// unfinishedDraftFreshReason is the live-check refusal for an issue whose
// task draft was updated too recently.
func unfinishedDraftFreshReason(d unfinishedDraft) string {
	return fmt.Sprintf("unfinished draft pull request #%d from an ended hive task was updated less than %s ago; the issue is handed out as finish-this-pull-request work once the draft has been quiet that long", d.Number, unfinishedDraftQuietFor)
}

// unfinishedDraftHeldReason is the live-check refusal for an issue whose task
// draft another worker is fixing.
func unfinishedDraftHeldReason(d unfinishedDraft) string {
	return fmt.Sprintf("draft pull request #%d that covers the issue is being finished by %s", d.Number, d.HeldBy)
}

// unfinishedDraftPromptSection is appended to the assignment prompt of an
// issue whose only cover is an ended hive task's draft. It is a pure
// function of non-credential metadata, like the rest of the prompt.
func unfinishedDraftPromptSection(repoFull string, d unfinishedDraft) string {
	return fmt.Sprintf("\n\n"+unfinishedDraftPromptHeading+" - READ THIS BEFORE YOU START. "+
		"An earlier hive task on this issue ended and left draft pull request #%[1]d (%[2]s) on branch '%[3]s' of %[4]s. "+
		"That draft is unfinished work, and finishing it is this task. "+
		"Do NOT start a new branch and do NOT open a second pull request: 'gh pr create' is refused while #%[1]d is open. "+
		"Run 'gh pr checkout %[1]d --repo %[4]s' in your checkout of %[4]s and work on that branch. "+
		"Keep every commit that is already on it: never force-push, rebase or reset it. "+
		"Read the pull request's body and its commits to see which of the issue's steps are already done, then do the steps that are missing and push to that same branch. "+
		"Where the issue's own steps tell you to start a new branch, to leave another agent's branch alone, or to open a pull request, this section replaces those steps: the existing branch and pull request #%[1]d are yours now. "+
		"When the issue's steps say the pull request may be opened or marked ready, put the results in the existing pull request's body with 'gh pr edit %[1]d --repo %[4]s --body-file <file>' and then run 'gh pr ready %[1]d --repo %[4]s'. "+
		"Never leave it as a draft when the work is done: a draft is not reviewed or merged. "+
		"The one exception is a draft your own GitHub login did not open ('gh pr view %[1]d --repo %[4]s --json author' names who did): 'gh pr ready' is refused for it. Push the missing work, leave its description and its draft state alone, post the results and what is still owed in one comment on #%[1]d, and print 'HIVE_VERDICT: blocked — a person has to mark %[4]s#%[1]d ready' as the final line. "+
		"If a gh command is refused with a message that tells you to stop and print no_work_needed because pull request #%[1]d already covers the issue, that message is about opening a second pull request and does not apply to finishing #%[1]d: do not print no_work_needed for it. "+
		"If you cannot push to that branch (a permission or credential error), do not open another pull request: say what failed and end the task the way these instructions tell you to for a failure of your own environment.",
		d.Number, d.URL, d.Branch, repoFull)
}
