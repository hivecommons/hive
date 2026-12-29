package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A person's idle draft does not hold its issue (hivecommons/hive#28005).
//
// Any open pull request by the claimant used to keep their claim for as long as
// it was open. For a draft nobody works on that kept every worker off the issue:
// three issues sat behind an owner's drafts for six to eight hours. A draft now
// keeps the claim until governor.claims.idle_draft_release_s (60 minutes) passed
// with no push to it and no comment by the claimant on it or on the issue.
//
// Nobody pushes to the draft. The next worker starts from its commits, on a
// branch and a pull request of their own; the release notice, the worker's
// prompt and the row name the draft and who held the issue.

// idleDraftRESTCaller tags the reads of one draft.
const idleDraftRESTCaller = "hive:contribute_idle_draft"

// draftActivity is what the rule reads about a claimant's pull request.
type draftActivity struct {
	Draft bool
	// MovedAt is the newest of its opening, its head commit, and the
	// claimant's own comments and branch events on it.
	MovedAt time.Time
}

// idleDrafts are the claimant's drafts for an issue that no longer hold it.
type idleDrafts struct {
	// Drafts are the ones for the issue in its own repository, which the next
	// worker starts from.
	Drafts []int
	// Elsewhere names the others: in another repository, or for an issue this
	// one is blocked on (hivecommons/hive#28256).
	Elsewhere []string
	// Next is when the first draft that still holds it becomes idle, zero when
	// none will.
	Next time.Time
}

// draftKey is one pull request of the claimant's.
type draftKey struct {
	repo   string // "owner/name", or as the claim spells it
	number int
	// blocker is true when it is linked only from a blocker of the issue.
	blocker bool
}

// ref is how the release notice names it on an issue of repo.
func (k draftKey) ref(repo string) string {
	if sameRepoSpelling(k.repo, repo) {
		return "#" + strconv.Itoa(k.number)
	}
	return k.repo + "#" + strconv.Itoa(k.number)
}

// claimIdleDraftWindow is governor.claims.idle_draft_release_s with its
// default; 0 means a draft holds the claim as long as it is open.
func (h *ContributeWSHub) claimIdleDraftWindow() time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultClaimIdleDraftRelease
	}
	return h.server.deps.Config.Governor.Claims.EffectiveIdleDraftRelease()
}

// coveringDraft is the claimant's own pull request the ledger records for the
// issue, when it is one that cannot merge as it stands (a draft) and nothing
// else is behind the claim. It reads the ledger itself, as draftCommitAt does:
// issueClaimedByOpenPR drops every open never-merge claim.
func (h *ContributeWSHub) coveringDraft(c claims.Claim) (int, bool) {
	if h.claimIdleDraftWindow() <= 0 || c.PRStarted || c.PRNumber > 0 || c.Holder == "" ||
		h.server == nil || h.server.deps == nil || h.server.deps.IssueClaimed == nil {
		return 0, false
	}
	pr, ok := h.server.deps.IssueClaimed(c.Repo, c.Issue)
	if !ok {
		pr, ok = h.server.deps.IssueClaimed(repoNameOnly(c.Repo), c.Issue)
	}
	return pr.PRNumber, ok && pr.NeverMerges && pr.CoversOpenIssue() &&
		strings.EqualFold(strings.TrimSpace(pr.PRAuthor), c.Holder) && sameRepoSpelling(coveringPRRepo(pr), c.Repo)
}

// idleDraftsOf judges the claimant's open pull requests behind the claim, and
// reports as behind whether one of them still holds it. events is the issue's
// whole timeline: the claimant's own activity there counts for every draft. A
// pull request that is ready for review is never idle.
func (h *ContributeWSHub) idleDraftsOf(ctx context.Context, c claims.Claim, open map[draftKey]bool, events []ghpkg.IssueEvent, now time.Time) (behind bool, out idleDrafts, err error) {
	window, seen := h.claimIdleDraftWindow(), c.ClaimedAt
	for _, e := range events {
		if personWorkSign(c, e) && e.At.After(seen) {
			seen = e.At
		}
	}
	read := h.idleDraftHook
	if read == nil {
		read = h.readDraftActivity
	}
	for key := range open {
		a, err := read(ctx, key.repo, key.number, c.Holder, now.Add(-window))
		if err != nil && !sameRepoSpelling(key.repo, c.Repo) {
			// The hive may have no access there. The issue's timeline says it
			// is open, so it holds the claim.
			behind = true
			continue
		}
		if err != nil {
			return false, idleDrafts{}, fmt.Errorf("draft pull request %s could not be read: %w", key.ref(c.Repo), err)
		}
		if !a.Draft {
			behind = true
			continue
		}
		if a.MovedAt.Before(seen) {
			a.MovedAt = seen
		}
		if at := a.MovedAt.Add(window); !now.Before(at) {
			if key.blocker || !sameRepoSpelling(key.repo, c.Repo) {
				out.Elsewhere = append(out.Elsewhere, key.ref(c.Repo))
			} else {
				out.Drafts = append(out.Drafts, key.number)
			}
		} else {
			behind = true
			if out.Next.IsZero() || at.Before(out.Next) {
				out.Next = at
			}
		}
	}
	slices.Sort(out.Drafts)
	slices.Sort(out.Elsewhere)
	return behind, out, nil
}

// readDraftActivity reads pull request repo#number: its state, its head commit
// and, when nothing newer than since is known yet, its timeline after since.
func (h *ContributeWSHub) readDraftActivity(ctx context.Context, repo string, number int, login string, since time.Time) (draftActivity, error) {
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		// Nothing can be read, so nothing is called idle: it counts as an
		// open pull request.
		return draftActivity{}, nil
	}
	gh := h.server.deps.GHClient
	client := gh.GoGitHub()
	owner, name, ok := strings.Cut(h.canonicalRepoKey(repo), "/")
	if client == nil || !ok {
		return draftActivity{}, ghpkg.ErrNoGitHubClient
	}
	ctx = ghpkg.WithRESTCaller(ctx, idleDraftRESTCaller)
	pr, _, err := client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return draftActivity{}, err
	}
	out := draftActivity{Draft: pr.GetDraft(), MovedAt: pr.GetCreatedAt().Time}
	if !out.Draft || !pr.GetUpdatedAt().Time.After(since) {
		// Nothing at all happened on it since, whoever did it.
		return out, nil
	}
	commit, _, err := client.Repositories.GetCommit(ctx, owner, name, pr.GetHead().GetSHA(), nil)
	if err != nil {
		return draftActivity{}, err
	}
	if at := commit.GetCommit().GetCommitter().GetDate().Time; at.After(out.MovedAt) {
		out.MovedAt = at
	}
	if out.MovedAt.After(since) {
		return out, nil
	}
	events, err := gh.IssueTimelineSince(ctx, owner+"/"+name, number, since)
	if err != nil {
		return draftActivity{}, err
	}
	for _, e := range events {
		if draftWorkSign(e, login) && e.At.After(out.MovedAt) {
			out.MovedAt = e.At
		}
	}
	return out, nil
}

// draftWorkSign reports an event on a draft that is login's own work on it: a
// comment in their words, or a branch or draft state they changed.
func draftWorkSign(e ghpkg.IssueEvent, login string) bool {
	if !strings.EqualFold(e.Actor, login) {
		return false
	}
	switch e.Event {
	case "commented":
		return !strings.Contains(e.Body, hiveCommentMarkerPrefix)
	case "head_ref_force_pushed", "converted_to_draft":
		return true
	}
	return false
}

// draftRefs is "draft #7" or "drafts #7 and #9".
func draftRefs(drafts []int) string {
	refs := make([]string, len(drafts))
	for i, n := range drafts {
		refs[i] = "#" + strconv.Itoa(n)
	}
	if len(refs) == 1 {
		return "draft " + refs[0]
	}
	return "drafts " + strings.Join(refs, " and ")
}

// releasedDraftPromptSection tells the worker who is handed such an issue where
// to start. Like the rest of the prompt it holds no credential. The drafts it names
// go out with the task as well (WSMessage.ReleasedDrafts, the lane claim's
// released_drafts), which is what the worker's pre-create cover check reads.
func releasedDraftPromptSection(repo string, issue int, rel claims.HandedBack) string {
	first := rel.Drafts[0]
	return fmt.Sprintf("\n\nSTART FROM AN IDLE DRAFT. %[1]s held this issue and left %[2]s, which nobody has moved since. "+
		"Read it first ('gh pr view %[3]d --repo %[4]s', 'gh pr diff %[3]d --repo %[4]s'). "+
		"If the work is usable, start your own branch from its commits ('git fetch origin pull/%[3]d/head', then 'git switch -c <your branch> FETCH_HEAD'), keep those commits and their authors, bring the branch up to date with its base and finish the work. "+
		"Never push to the branch of the draft and do not close it: it belongs to %[1]s. "+
		"Open a pull request of your own that closes #%[5]d, and name the draft you started from in its description. 'gh pr create' is not refused for that draft.",
		rel.Holder, draftRefs(rel.Drafts), first, repo, issue)
}

// stageTrackerSayReleasedDrafts makes the rows of an issue released from an idle
// draft, and of the draft, say who held it. It runs last, on rows nobody works on.
func (s *Server) stageTrackerSayReleasedDrafts(items []StageTrackerItem) {
	if s == nil || s.contributeHub == nil {
		return
	}
	ledger, said := s.contributeHub.claimsLedger(), map[string]string{}
	key := func(repo string, number int) string { return strings.ToLower(repo) + "#" + strconv.Itoa(number) }
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" || it.Simple == nil {
			continue
		}
		rel, ok := ledger.IdleDraftRelease(it.Repo, it.Number)
		if !ok {
			continue
		}
		line := fmt.Sprintf("Released from %s: %s had no push or comment for %s. A worker may start from there.", rel.Holder, draftRefs(rel.Drafts), stageTrackerShortDuration(rel.Idle))
		stageTrackerSayOnRow(it, line)
		for _, n := range rel.Drafts {
			said[key(it.Repo, n)] = line
		}
	}
	for i := range items {
		if it := &items[i]; it.Kind == "pr" && it.Simple != nil && it.Simple.Word == simpleFactDraft {
			if line := said[key(it.Repo, it.Number)]; line != "" {
				stageTrackerSayOnRow(it, line)
			}
		}
	}
}

// stageTrackerSayOnRow adds line to what the row's hover says, unless a worker is
// on the row or it asks something.
func stageTrackerSayOnRow(it *StageTrackerItem, line string) {
	row := it.Simple
	if row.NeedsDecision || it.Work != nil && it.Work.Active {
		return
	}
	if row.Word != "" {
		row.Owed = strings.TrimSpace(row.Owed + " " + line)
		return
	}
	if row.Outcome != nil {
		row.Outcome.Line = line
	}
	row.Why = line
}
