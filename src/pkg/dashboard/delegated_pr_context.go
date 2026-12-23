package dashboard

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// errDelegatedNoSnapshot fails a delegated PR decision closed when the
// dashboard has not enumerated the repo yet: without link evidence a hive
// duplicate would be released against competitors nobody has seen.
var errDelegatedNoSnapshot = errors.New("no dashboard snapshot yet; competing PRs unknown")

// delegatedCompetingNumbers reuses the tracker's issue/PR pairing, including
// claim (dibs) links and sidelined PRs. Never infer competition from captions.
func delegatedCompetingNumbers(items []StageTrackerItem, repo string, pr *gh.PullRequest) []int {
	items = append([]StageTrackerItem(nil), items...)
	// The requested head may be newer than the enumeration's link evidence.
	refs := github.PRReferencedIssues(pr.GetTitle(), pr.GetBody(), repo, pr.GetNumber())
	livePR := github.PullRequest{Repo: repo, Number: pr.GetNumber(), ReferencedIssues: refs}
	live := StageTrackerItem{Repo: repo, Kind: "pr", Number: pr.GetNumber(), LinkedIssues: stageTrackerPRLinkedIssues(livePR, repo, "")}
	found := false
	for i := range items {
		if items[i].Repo == repo && items[i].Kind == "pr" && items[i].Number == live.Number {
			items[i].LinkedIssues = append(append([]StageTrackerLinkedIssue(nil), items[i].LinkedIssues...), live.LinkedIssues...)
			found = true
		} else {
			items[i].LinkedIssues = append([]StageTrackerLinkedIssue(nil), items[i].LinkedIssues...)
		}
		items[i].LinkedPRs = append([]StageTrackerLinkedPR(nil), items[i].LinkedPRs...)
	}
	if !found {
		items = append(items, live)
	}
	// The items are a tracker response already filtered to open PRs; a
	// link the response kept is kept here too.
	stageTrackerResolveLinkedPRs(items, func(string, int) bool { return true })
	seen := map[int]bool{}
	for _, issue := range items {
		if issue.Repo != repo || issue.Kind != "issue" {
			continue
		}
		covers := false
		for _, p := range issue.LinkedPRs {
			if p.Number == live.Number {
				covers = true
			}
		}
		if covers {
			for _, p := range issue.LinkedPRs {
				if p.Number != live.Number {
					seen[p.Number] = true
				}
			}
		}
	}
	numbers := make([]int, 0, len(seen))
	for n := range seen {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	return numbers
}

func (s *Server) gatherDelegatedPRContext(ctx context.Context, repo string, pr *gh.PullRequest, in *delegatedecision.Input, trackerMaxAge time.Duration) error {
	owner, name, _ := strings.Cut(repo, "/")
	now := time.Now().UTC()
	in.HumanAuthor = s.delegatedHumanAuthor(in.Labels)
	in.OwnerAuthor = s.delegatedOwnerLogin(in.Author)
	// A person's PR is never a contributor with an expected connected hive;
	// "offline" has no meaning for it (hivecommons/hive#15202). The author's
	// activity and the competing PRs are separate forge reads, so they run
	// side by side; the activity error is still reported first.
	online, onlineErr, activity := true, error(nil), make(chan struct{})
	needOnline := !in.HiveAuthored && !in.PersonAuthored()
	if needOnline {
		window := config.DefaultPresenceWindow
		if s.deps.Config != nil {
			window = s.deps.Config.Governor.Labels.Stage.EffectivePresenceWindow()
		}
		go func() {
			defer close(activity)
			online, onlineErr = s.delegatedContributorOnline(ctx, owner, name, pr, now.Add(-window))
		}()
	} else {
		close(activity)
	}
	competing, competingErr := s.delegatedCompeting(ctx, repo, pr, now, trackerMaxAge)
	<-activity
	if onlineErr != nil {
		return fmt.Errorf("reading contributor activity: %w", onlineErr)
	}
	if needOnline {
		in.ContributorOnline = online
	}
	if competingErr != nil {
		return competingErr
	}
	in.Competing = append(in.Competing, competing...)
	in.IssueClaimHolder, in.IssueClaimIssue = s.delegatedIssueClaimHolder(repo, pr)
	in.TrainDuplicateOf, in.TrainDuplicateIssue = delegatedTrainDuplicate(s.stageStoreOrShared(), repo, pr.GetNumber())
	in.ClaimConflictWith, in.ClaimConflictIssue = delegatedClaimConflict(s.stageStoreOrShared(), repo, pr.GetNumber())
	return nil
}

// delegatedCompeting reads the open PRs that cover the same issue as pr: the
// board's own issue/PR pairing names them, and each is read live for its
// mergeability. trackerMaxAge is how old the published pairing may be
// (delegatedTrackerItems).
func (s *Server) delegatedCompeting(ctx context.Context, repo string, pr *gh.PullRequest, now time.Time, trackerMaxAge time.Duration) ([]delegatedecision.CompetingPR, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var out []delegatedecision.CompetingPR
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return nil, errDelegatedNoSnapshot
	}
	items := s.delegatedTrackerItems(status, now, trackerMaxAge)
	api := s.deps.GHClient.GoGitHub()
	for _, number := range delegatedCompetingNumbers(items, repo, pr) {
		other, _, err := api.PullRequests.Get(ctx, owner, name, number)
		if err != nil {
			return nil, fmt.Errorf("reading competing PR %s#%d: %w", repo, number, err)
		}
		// Enumeration can lag a close/merge; release-line siblings are not duplicates.
		if other.GetState() != "open" || other.GetMerged() || other.GetBase().GetRef() != pr.GetBase().GetRef() {
			continue
		}
		state := strings.ToLower(other.GetMergeableState())
		mergeable := other.GetMergeable() && !other.GetDraft() && (state == "clean" || state == "has_hooks")
		if other.GetMergeable() && !other.GetDraft() && state == "blocked" {
			// GitHub says "blocked" for a missing review and for red required
			// checks alike; only the former is a mergeable competitor. A head
			// whose checks never ran (an untrusted fork awaiting ok-to-test)
			// or are still pending has not proven anything yet.
			summary, err := github.SummarizeCommitChecks(ctx, api, owner, name, other.GetHead().GetSHA())
			if err != nil {
				return nil, fmt.Errorf("reading checks for competing PR %s#%d: %w", repo, number, err)
			}
			mergeable = len(summary.Red) == 0 && summary.Pending == 0 && summary.Green > 0
		}
		winner, _ := delegatedTrainDuplicate(s.stageStoreOrShared(), repo, number)
		out = append(out, delegatedecision.CompetingPR{
			Number: number, HiveAuthored: s.deps.GHClient.IsHiveAuthorLogin(other.GetUser().GetLogin()),
			PersonAuthored: s.delegatedPersonAuthoredCompetitor(other),
			Mergeable:      mergeable,
			Current:        state != "behind" && state != "unknown" && state != "" && !other.GetDraft(),
			HeldDuplicate:  winner == pr.GetNumber(),
		})
	}
	return out, nil
}

// delegatedTrackerItems are the stage tracker's rows, for the issue/PR
// pairing. Rows published within maxAge are used as they are: the preview must
// not wait for a tracker build, which runs beside it anyway for the board the
// dialog was opened from. With maxAge 0 (the decision itself), or with nothing
// published that recently, the tracker is built here.
//
// The rows are shared with every other reader; callers must not change them.
func (s *Server) delegatedTrackerItems(status *StatusPayload, now time.Time, maxAge time.Duration) []StageTrackerItem {
	if maxAge > 0 {
		s.stageTrackerCacheMu.Lock()
		items, at := s.stageTrackerCache.items, s.stageTrackerCache.generatedAt
		s.stageTrackerCacheMu.Unlock()
		if items != nil && now.Sub(at) < maxAge {
			return items
		}
	}
	// The stage store carries the "covered by PR #N" claim records the
	// snapshot alone does not; the live tracker reads it the same way.
	return s.buildStageTracker(status, s.stageStoreOrShared(), now).Items
}

// delegatedPersonAuthoredCompetitor reports whether a competing PR was
// pushed by a person: author/human, one of this hive's owners, or an
// owner/member/collaborator who is not driving a clanker (a contributor
// relay's PR is a clanker's whoever its login is). The ladder lets only a
// person's or the hive's competitor cover a contributor PR's issue
// (hivecommons/hive#18900).
func (s *Server) delegatedPersonAuthoredCompetitor(other *gh.PullRequest) bool {
	var labels []string
	for _, l := range other.Labels {
		labels = append(labels, l.GetName())
	}
	if s.delegatedHumanAuthor(labels) || s.delegatedOwnerLogin(other.GetUser().GetLogin()) {
		return true
	}
	if s.delegatedClankerAuthor(labels) {
		return false
	}
	switch strings.ToUpper(other.GetAuthorAssociation()) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return false
}

// delegatedIssueClaimHolder names the person or hive agent holding a live
// claim in the issue ledger on an issue pr closes, with that issue; "" when
// none. Contributor and external claims are not a person's or the hive's.
func (s *Server) delegatedIssueClaimHolder(repo string, pr *gh.PullRequest) (string, int) {
	l := s.claimsLedger()
	if l == nil {
		return "", 0
	}
	for _, ref := range github.ParseClaimedIssues(pr.GetTitle()+"\n"+pr.GetBody(), repo) {
		if ref.Issue <= 0 || (ref.Repo != "" && !strings.EqualFold(ref.Repo, repo)) {
			continue
		}
		if c, ok := l.Lookup(repo, ref.Issue); ok && (c.Kind == claims.KindHuman || c.Kind == claims.KindAgent) {
			return c.Holder, ref.Issue
		}
	}
	return "", 0
}

// delegatedClaimConflict reads the stage store for the cross-lane
// same-issue hold the merge queue recorded on a PR
// (hivecommons/hive#15810): the other claimant and the shared issue, 0
// when it is not held.
func delegatedClaimConflict(store *stagelabels.Store, repo string, number int) (other, issue int) {
	return delegatedTrainState(store, repo, number, prstage.MergeTrainStateClaimConflict)
}

// delegatedTrainDuplicate reads the stage store for the one-PR-per-issue
// hold the merge queue recorded on a PR (hivecommons/hive#15395): the PR
// it yields to and the shared issue, 0 when it is not held.
func delegatedTrainDuplicate(store *stagelabels.Store, repo string, number int) (winner, issue int) {
	return delegatedTrainState(store, repo, number, prstage.MergeTrainStateDuplicateOf)
}

// delegatedTrainState is the front and position of the merge-train reason
// recorded on a PR when its state is state, 0,0 otherwise.
func delegatedTrainState(store *stagelabels.Store, repo string, number int, state string) (int, int) {
	if store == nil {
		return 0, 0
	}
	rec, ok := store.Get(stagelabels.Key(repo, number))
	if !ok {
		return 0, 0
	}
	mt, ok := prstage.ParseMergeTrain(rec.Reason)
	if !ok || mt.State != state {
		return 0, 0
	}
	return mt.Front, mt.Position
}

// delegatedActivity is one author-attributed event on a PR.
type delegatedActivity struct {
	Login string
	At    time.Time
}

// Only the author's own activity proves presence: bot nudges and other people's
// reviews must not keep an absent contributor online. Read every page before
// declaring absence; API failures abort gathering rather than authorizing adoption.
// delegatedHumanAuthor reads the author-kind label (author/human by default,
// renamed via governor.labels.author) from the PR's labels. hive beats
// clanker beats human when labels disagree, as in pkg/authorkind.
func (s *Server) delegatedHumanAuthor(labels []string) bool {
	human, clanker, hive := authorKindLabelPfx+authorKindHuman, authorKindLabelPfx+authorKindClanker, authorKindLabelPfx+authorKindHive
	if s != nil && s.deps != nil && s.deps.Config != nil {
		a := s.deps.Config.Governor.Labels.Author
		if strings.TrimSpace(a.Human) != "" {
			human = a.Human
		}
		if strings.TrimSpace(a.Clanker) != "" {
			clanker = a.Clanker
		}
		if strings.TrimSpace(a.Hive) != "" {
			hive = a.Hive
		}
	}
	isHuman := false
	for _, l := range labels {
		switch l = strings.TrimSpace(l); {
		case strings.EqualFold(l, hive), strings.EqualFold(l, clanker):
			return false
		case strings.EqualFold(l, human):
			isHuman = true
		}
	}
	return isHuman
}

// delegatedClankerAuthor: the labels carry the configured author/clanker
// label, i.e. a contributor relay drove the PR.
func (s *Server) delegatedClankerAuthor(labels []string) bool {
	clanker := authorKindLabelPfx + authorKindClanker
	if s != nil && s.deps != nil && s.deps.Config != nil {
		if c := strings.TrimSpace(s.deps.Config.Governor.Labels.Author.Clanker); c != "" {
			clanker = c
		}
	}
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), clanker) {
			return true
		}
	}
	return false
}

// delegatedOwnerLogin is the delegated-decision path's owner check
// (Input.OwnerAuthor and the competing-PR person check): the injected
// grace-aware check when the composition root wired one
// (Dependencies.OwnerLogin), so a hub access list that came back short cannot
// turn an owner's PR into a non-owner's here either (hivecommons/hive#25018);
// else the bare dashboard.authorized_users check.
func (s *Server) delegatedOwnerLogin(login string) bool {
	if s != nil && s.deps != nil && s.deps.OwnerLogin != nil {
		return s.deps.OwnerLogin(login)
	}
	return s.isAuthorizedUserLogin(login)
}

// isAuthorizedUserLogin: login is one of this hive's dashboard.authorized_users.
func (s *Server) isAuthorizedUserLogin(login string) bool {
	login = strings.TrimSpace(strings.TrimPrefix(login, "@"))
	if login == "" || s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	for _, entry := range s.deps.Config.Dashboard.AuthorizedUsers {
		name, _ := dashboardAuthorizedUserEntry(entry)
		if name != "" && strings.EqualFold(name, login) {
			return true
		}
	}
	return false
}

func (s *Server) delegatedContributorOnline(ctx context.Context, owner, repo string, pr *gh.PullRequest, cutoff time.Time) (bool, error) {
	author := pr.GetUser().GetLogin()
	// Unknown identity is not evidence of absence.
	if author == "" {
		return true, nil
	}
	latest := time.Now().UTC().Add(5 * time.Minute)
	recent := func(login string, at time.Time) bool {
		return strings.EqualFold(login, author) && !at.IsZero() && !at.Before(cutoff) && !at.After(latest)
	}
	if recent(author, pr.GetCreatedAt().Time) {
		return true, nil
	}
	// A commit whose email is not linked to any GitHub account has no login;
	// on the author's own branch it is still the author pushing.
	commitLogin := func(u *gh.User) string {
		if login := u.GetLogin(); login != "" {
			return login
		}
		return author
	}
	api := s.deps.GHClient.GoGitHub()
	number := pr.GetNumber()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	sources := []func(page int) ([]delegatedActivity, *gh.Response, error){
		func(page int) ([]delegatedActivity, *gh.Response, error) {
			commits, resp, err := api.PullRequests.ListCommits(ctx, owner, repo, number, &gh.ListOptions{PerPage: 100, Page: page})
			var out []delegatedActivity
			for _, c := range commits {
				out = append(out,
					delegatedActivity{commitLogin(c.GetAuthor()), c.GetCommit().GetAuthor().GetDate().Time},
					delegatedActivity{commitLogin(c.GetCommitter()), c.GetCommit().GetCommitter().GetDate().Time})
			}
			return out, resp, err
		},
		func(page int) ([]delegatedActivity, *gh.Response, error) {
			comments, resp, err := api.Issues.ListComments(ctx, owner, repo, number, &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100, Page: page}})
			var out []delegatedActivity
			for _, c := range comments {
				out = append(out, delegatedActivity{c.GetUser().GetLogin(), c.GetUpdatedAt().Time})
			}
			return out, resp, err
		},
		func(page int) ([]delegatedActivity, *gh.Response, error) {
			reviews, resp, err := api.PullRequests.ListReviews(ctx, owner, repo, number, &gh.ListOptions{PerPage: 100, Page: page})
			var out []delegatedActivity
			for _, r := range reviews {
				out = append(out, delegatedActivity{r.GetUser().GetLogin(), r.GetSubmittedAt().Time})
			}
			return out, resp, err
		},
		// Inline review comments can be posted after the review was submitted.
		func(page int) ([]delegatedActivity, *gh.Response, error) {
			comments, resp, err := api.PullRequests.ListComments(ctx, owner, repo, number, &gh.PullRequestListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100, Page: page}})
			var out []delegatedActivity
			for _, c := range comments {
				out = append(out, delegatedActivity{c.GetUser().GetLogin(), c.GetUpdatedAt().Time})
			}
			return out, resp, err
		},
	}
	// The four listings are independent; the first one that shows the
	// author stops the others. Every listing is waited for, so none outlives
	// the call.
	type result struct {
		online bool
		err    error
	}
	results := make(chan result, len(sources))
	for _, fetch := range sources {
		go func() {
			for page := 1; ; page++ {
				events, resp, err := fetch(page)
				if err != nil {
					results <- result{err: err}
					return
				}
				for _, e := range events {
					if recent(e.Login, e.At) {
						results <- result{online: true}
						return
					}
				}
				if resp == nil || resp.NextPage == 0 {
					results <- result{}
					return
				}
			}
		}()
	}
	online := false
	var firstErr error
	for range sources {
		r := <-results
		switch {
		case r.online:
			online = true
			stop()
		case r.err != nil && firstErr == nil && !online:
			firstErr = r.err
		}
	}
	if online {
		return true, nil
	}
	return false, firstErr
}
