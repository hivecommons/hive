package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/forgesweep"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issueclaim"
	"github.com/hivecommons/hive/pkg/review"
)

// Work discovery for a forge-only hive (hivecommons/hive#19669, #19494 item 3).
//
// A hive whose repos all live on GitLab, Gitea or Forgejo boots with no GitHub
// client (#19497), so github.Client.EnumerateActionable has nothing to call.
// enumerateForgeActionable lists each active repo through its forge.Forge
// adapter and builds the same github.ActionableResult the GitHub path builds,
// so the governor, scheduler and dashboard downstream run unchanged.
//
// Only gates that need nothing beyond the list payload are applied: hold,
// exempt and hard-suppress labels, project.issue_filter, and reporter trust.
// On Gitea, Forgejo and GitLab each listed pull request's CI status and
// mergeability are also read (fillForgePRState, hivecommons/hive#20364;
// GitLab: #22107, Gitea: #22079); the GitHub-only enrichments (review
// signals, dependency links) stay at their "unknown" zero values.
//
// A GitHub-only hive never reaches this file. A hive that mixes GitHub and
// another forge (hivecommons/hive#19703) enumerates through the GitHub client
// first; mergeForgeIntoGitHubResult then replaces each non-GitHub repo's share
// of that result with the share its own forge reports.

// forgeLister is the read half of forge.Forge that work discovery needs.
type forgeLister interface {
	ListOpenIssues(ctx context.Context, repo string) ([]forge.Issue, error)
	ListOpenChangeRequests(ctx context.Context, repo string) ([]forge.ChangeRequest, error)
}

// errForgeNotOffGitHub is returned by forgeListerForRepo for a repo that
// resolves to GitHub; the forge-only enumeration must never be handed one.
var errForgeNotOffGitHub = errors.New("forge enumeration: repo is on GitHub")

// forgeListerForRepo builds the read adapter for a repo on a non-GitHub forge,
// from the same config forgeForRepo and forgeMergerForRepo read: the instance
// URL and the env var named by the block's token_env. A token goes only to its
// own block's host (CheckForgeTokenHost). It is a variable so tests can
// substitute a fake.
var forgeListerForRepo = func(cfg *config.Config, repo string) (forgeLister, error) {
	return nonGitHubForgeForRepo(cfg, repo)
}

func nonGitHubForgeForRepo(cfg *config.Config, repo string) (forge.Forge, error) {
	var kind forge.Kind
	var gov cruxconfig.TokenSource
	switch cfg.ForgeKindForRepo(repo) {
	case config.ForgeGitLab:
		kind, gov = forge.KindGitLab, cfg.GitLab.Credentials().Governor()
	case config.ForgeGitea:
		kind, gov = forge.KindGitea, cfg.Gitea.Credentials().Governor()
	case config.ForgeForgejo:
		kind, gov = forge.KindForgejo, cfg.Forgejo.Credentials().Governor()
	default:
		return nil, errForgeNotOffGitHub
	}
	if err := cfg.CheckForgeTokenHost(repo); err != nil {
		return nil, err
	}
	token, source, err := resolveForgeRESTToken(cfg, kind, gov)
	if err != nil {
		return nil, fmt.Errorf("forge %s: %w", kind, err)
	}
	if err := requireForgeToken(kind, source, token); err != nil {
		return nil, err
	}
	return forge.NewForge(kind, token, forge.Options{
		BaseURL: cfg.ForgeURLForRepo(repo),
		Org:     cfg.Project.Org,
	})
}

// holdLabelsForConfig is the hive-specific hold label set the GitHub client is
// configured with (boot.githubHoldLabels): the hive's own pause label, the
// sentinel alert label and the reporter-trust parking labels.
func holdLabelsForConfig(cfg *config.Config) []string {
	return append([]string{github.CanonicalHiveHoldLabel(cfg.HiveID)}, cfg.ConfiguredHoldLabels()...)
}

// forgeEnumerationRepos is the configured repos the forge enumeration walks: a
// paused repo produces no work, as on GitHub (#6203).
func forgeEnumerationRepos(cfg *config.Config) []string {
	out := make([]string, 0, len(cfg.Project.Repos))
	for _, repo := range cfg.Project.Repos {
		if cfg.IsRepoPaused(repo) {
			continue
		}
		out = append(out, repo)
	}
	return out
}

// forgeIssueGate holds the label and filter config that classifyIssue applies.
type forgeIssueGate struct {
	holdExtra []string
	exempt    []string
	filter    config.IssueFilterConfig
}

const (
	forgeGateHold           = "hold"
	forgeGateExempt         = "exempt"
	forgeGateReporterTriage = "reporter-triage"
	forgeGateIssueFilter    = "issue-filter"
)

func newForgeIssueGate(cfg *config.Config) forgeIssueGate {
	return forgeIssueGate{
		holdExtra: holdLabelsForConfig(cfg),
		exempt:    cfg.Governor.Labels.Exempt,
		filter:    cfg.Project.IssueFilter,
	}
}

// classifyIssue returns "" for an actionable issue, forgeGateHold for a held
// one, and otherwise the reason it is filtered out.
func (g forgeIssueGate) classifyIssue(author string, labels []string) string {
	if github.HasHoldLabelWith(labels, g.holdExtra) {
		return forgeGateHold
	}
	if github.HasExemptLabel(labels, g.exempt) {
		return forgeGateExempt
	}
	if bucket := g.filter.HardSuppressIssueBucket(labels); bucket != "" {
		return bucket
	}
	// The forge list payload carries no author association, so only
	// reporter_trust.trusted_logins can trust an author here: any other
	// reporter's issue needs an untrusted-require label. This fails closed.
	if g.filter.ReporterTrustEnabled() && !g.filter.AdmitsReporter(labels, author, "") {
		return forgeGateReporterTriage
	}
	if !g.filter.Admits(labels) {
		return forgeGateIssueFilter
	}
	return ""
}

// forgeRepoEnumeration is one repo's share of a forge enumeration pass.
type forgeRepoEnumeration struct {
	issues  []github.Issue
	prs     []github.PullRequest
	held    []github.HoldItem
	heldPRs []github.PullRequest
	counts  github.RepoCounts
	// claimedByPR maps an issue number to the open change request whose
	// body or title names it with a closing keyword, gathered from the
	// same list the PR rows are built from.
	claimedByPR map[int]forgePRClaim
}

// forgePRClaim is the closing-keyword linkage for one issue.
type forgePRClaim struct {
	number int
	author string
	url    string
	// neverMerges says the change request is a draft or carries a do-not-merge label and can never deliver
	// the work (hivecommons/hive#25907): it is linked as context, not as a
	// cover.
	neverMerges bool
}

func enumerateForgeRepo(ctx context.Context, lister forgeLister, repo string, gate forgeIssueGate, now time.Time, logger *slog.Logger) (forgeRepoEnumeration, error) {
	var enum forgeRepoEnumeration
	issues, err := lister.ListOpenIssues(ctx, repo)
	if err != nil {
		return enum, fmt.Errorf("listing issues for %s: %w", repo, err)
	}
	crs, err := lister.ListOpenChangeRequests(ctx, repo)
	if err != nil {
		return enum, fmt.Errorf("listing change requests for %s: %w", repo, err)
	}
	enum.counts = github.RepoCounts{Issues: len(issues), PRs: len(crs)}
	// The Gitea, Forgejo and GitLab adapters serve the per-PR reads
	// (forge.ReadAPI; GitLab: hivecommons/hive#22107, Gitea:
	// hivecommons/hive#22079).
	reader, _ := lister.(forge.ReadAPI)

	for _, is := range issues {
		switch gate.classifyIssue(is.Author, is.Labels) {
		case "":
			issue := github.Issue{
				Repo:   repo,
				Number: is.Number,
				Title:  is.Title,
				Body:   is.Body,
				Author: is.Author,
				// The forge payload cannot tell a person from a bot, so every
				// author is treated as a person: the injection scan and the
				// clarity gate then judge the text instead of trusting it.
				AuthorIsHuman: true,
				Labels:        is.Labels,
				Assignees:     is.Assignees,
				State:         is.State,
				CreatedAt:     is.CreatedAt,
				UpdatedAt:     is.UpdatedAt,
				AgeMinutes:    int(now.Sub(is.CreatedAt).Minutes()),
				URL:           is.URL,
			}
			// Claim facts, the forge spelling of what the GitHub claim scan
			// reads from marker comments: the forge request relay is the one
			// writer of `hive/claimed-by-*` labels on a forge-only hive
			// (cmd/hive/forge_request_relay.go), so the label IS the claim
			// record there. Both sources are TTL-bounded off the issue's
			// last activity the way issueclaim.FromAssignees bounds its
			// inference: a claim whose expiry cannot be computed from a zero
			// UpdatedAt is not asserted, and an expired one is released
			// rather than pinning the issue at claimed forever. An issue
			// with neither a claim label nor an assignee keeps the empty
			// claim fields it always had.
			claimExpires := claimExpiryFrom(is.UpdatedAt, now)
			claimLive := claimExpires != nil && claimExpires.After(now)
			if holder, kind := forgeClaimFromLabels(is.Labels); holder != "" {
				if claimLive {
					issue.ClaimedBy = holder
					issue.ClaimKind = kind
					issue.ClaimSource = issueclaim.SourceLabel
					issue.ClaimExpiresAt = claimExpires
					issue.ClaimStartedAt = &is.UpdatedAt
				}
			} else if len(is.Assignees) > 0 && claimLive {
				issue.ClaimedBy = is.Assignees[0]
				issue.ClaimSource = issueclaim.SourceAssignee
				issue.ClaimExpiresAt = claimExpires
				issue.ClaimStartedAt = &is.UpdatedAt
			}
			enum.issues = append(enum.issues, issue)
		case forgeGateHold:
			enum.held = append(enum.held, github.HoldItem{
				Number:    is.Number,
				Repo:      repo,
				Title:     is.Title,
				Type:      "issue",
				CreatedAt: is.CreatedAt,
				URL:       is.URL,
				Labels:    is.Labels,
				Assignees: is.Assignees,
			})
		}
	}

	for _, cr := range crs {
		// Closing-keyword linkage, the forge spelling of what the GitHub
		// duplicate-PR guard computes: an open change request whose body or
		// title names an issue with a closing keyword ("Fixes #12") gives
		// that issue covered-by-open-PR context, so the stage engine can
		// walk it past actionable while the change is open. Collected from
		// every open change request including drafts, the same input the
		// GitHub claim scan reads (drafts are marked NeverMerges there, not
		// dropped); the PR row's own offer path keeps skipping drafts below.
		for _, num := range forgesweep.ClosingRefs(cr.Title + "\n" + cr.Body) {
			if enum.claimedByPR == nil {
				enum.claimedByPR = map[int]forgePRClaim{}
			}
			// A ready change request wins the slot over a never-merge one,
			// matching the GitHub ledger (#25907).
			nm := cr.Draft || forgeNeverMergeLabel(cr.Labels)
			if prev, seen := enum.claimedByPR[num]; !seen || (prev.neverMerges && !nm) {
				enum.claimedByPR[num] = forgePRClaim{number: cr.Number, author: cr.Author, url: cr.URL, neverMerges: nm}
			}
		}
		// A draft is someone's work in progress and is not offered, as on
		// GitHub.
		if cr.Draft {
			continue
		}
		pr := github.PullRequest{
			Repo:        repo,
			Number:      cr.Number,
			Title:       cr.Title,
			Author:      cr.Author,
			Labels:      cr.Labels,
			CreatedAt:   cr.CreatedAt,
			State:       cr.State,
			URL:         cr.URL,
			HeadSHA:     cr.HeadSHA,
			HeadRef:     cr.SourceBranch,
			BaseRef:     cr.TargetBranch,
			ReviewClass: github.ClassifyReviewClass(cr.Title, cr.Labels),
		}
		if reader != nil {
			if err := fillForgePRState(ctx, reader, &pr); err != nil {
				// The PR stays at "CI unknown", which the merge
				// classifier fails closed on (hivecommons/hive#20360).
				logger.Warn("forge enumeration: could not read pull request CI or mergeability; leaving it unknown",
					"repo", repo, "pr", cr.Number, "error", err)
			}
		}
		if github.HasHoldLabelWith(cr.Labels, gate.holdExtra) {
			enum.held = append(enum.held, github.HoldItem{
				Number:      cr.Number,
				Repo:        repo,
				Title:       cr.Title,
				Type:        "pr",
				HeadSHA:     cr.HeadSHA,
				Author:      cr.Author,
				CreatedAt:   cr.CreatedAt,
				ReviewClass: pr.ReviewClass,
				URL:         cr.URL,
				Labels:      cr.Labels,
			})
			enum.heldPRs = append(enum.heldPRs, pr)
			continue
		}
		if github.HasExemptLabel(cr.Labels, gate.exempt) {
			continue
		}
		enum.prs = append(enum.prs, pr)
	}
	// Closing-keyword linkage lands on the actionable issues the same way
	// the GitHub duplicate-PR guard leaves its verdict on them: as
	// IssueClaimContext the stage engine and the kick prompts read. It is
	// context, not a suppression — the issue stays in its bucket and the
	// engine decides the stage (#13747).
	for i := range enum.issues {
		c, ok := enum.claimedByPR[enum.issues[i].Number]
		if !ok {
			continue
		}
		// The same shape annotateIssueWithClaim leaves for an open claim:
		// the covered-by-PR label is synthesised (this is the in-memory
		// copy; the stage sweep owns the forge label) and the decision is
		// the covered-by-open-PR key the stage engine's bucket reads
		// (pkg/github/issue_stage_facts.go), so the issue walks past
		// actionable exactly as its GitHub twin does. A draft change request
		// never merges (hivecommons/hive#25907), so it earns no covered
		// label: the engine reads NeverMerges and keeps the issue at its
		// unclaimed stage, the claim linked as context only.
		link := github.IssueLinkedPR{Number: c.number, Repo: repo, URL: c.url, State: "open", Closing: true}
		enum.issues[i].LinkedPRs = append(enum.issues[i].LinkedPRs, link)
		if !c.neverMerges {
			enum.issues[i].Labels = addForgeCoveredByPRLabel(enum.issues[i].Labels)
		}
		enum.issues[i].ClaimContext = &github.IssueClaimContext{
			PRNumber:                c.number,
			PRRepo:                  repo,
			PRURL:                   c.url,
			PRAuthor:                c.author,
			Closing:                 true,
			NeverMerges:             c.neverMerges,
			Decision:                github.ClaimDecisionCoveredByOpenPR,
			CoveredLabelSynthesized: !c.neverMerges,
		}
	}
	return enum, nil
}

// fillForgePRState sets pr's CIStatus, FailingChecks, CIRealCheckRuns and
// Mergeable from the forge's own pull request and commit status reads
// (hivecommons/hive#20364), so the merge classifier gives a Forgejo or Gitea
// pull request a real verdict instead of "CI unknown"; a GitLab merge
// request gets the same from the GitLab adapter, which maps its pipeline
// job statuses onto these states (#22107). On a read failure, or when the
// head moved between the list and the read, pr is left as it was: unknown,
// which the classifier fails closed on.
//
// CIStatus follows the Forgejo sweep's rule (forgesweep.tryMerge): only a
// combined "success" with at least one status is "success"; a "failure" or
// "error" status makes it "failure" and names the failing contexts; anything
// else ("pending", "warning", or no status at all) is "pending".
//
// The Gitea family's mergeable (Gitea and Forgejo) is a bare bool that says
// only whether the branch merges without conflicts; it says nothing about
// CI, which is why the classifier also requires CIStatus "success" off
// GitHub. True is MergeableYes. False on the open, non-draft PR the
// enumeration keeps is a conflict, as forgeReadView reports it to
// `hive-gh pr view` (CONFLICTING); it is recorded as GitHub's "dirty" so the
// classifier routes it to the conflict bucket. A false while the forge is
// still running its own conflict check cannot be told apart from a real
// conflict and is corrected on the next pass.
func fillForgePRState(ctx context.Context, reader forge.ReadAPI, pr *github.PullRequest) error {
	head := strings.TrimSpace(pr.HeadSHA)
	if head == "" {
		return fmt.Errorf("pull request %s#%d has no head sha", pr.Repo, pr.Number)
	}
	view, err := reader.PullView(ctx, pr.Repo, pr.Number)
	if err != nil {
		return err
	}
	if view.HeadSHA != "" && view.HeadSHA != head {
		return fmt.Errorf("pull request %s#%d head moved from %s to %s during enumeration", pr.Repo, pr.Number, head, view.HeadSHA)
	}
	combined, statuses, err := reader.CommitStatuses(ctx, pr.Repo, head)
	if err != nil {
		return err
	}

	var failing []string
	for _, s := range statuses {
		if forgeStatusFailed(s.State) {
			failing = append(failing, s.Context)
		}
	}
	ciStatus := "pending"
	switch {
	case len(failing) > 0 || forgeStatusFailed(combined):
		ciStatus = "failure"
	case strings.EqualFold(combined, "success") && len(statuses) > 0:
		ciStatus = "success"
	}

	pr.CIStatus = ciStatus
	pr.FailingChecks = failing
	pr.CIRealCheckRuns = len(statuses)
	pr.CIRealCheckRunsKnown = true
	if view.Mergeable {
		pr.Mergeable, pr.MergeableState = github.MergeableYes, ""
	} else {
		pr.Mergeable, pr.MergeableState = github.MergeableNo, "dirty"
	}
	return nil
}

// forgeStatusFailed reports whether a Forgejo commit status state is red.
func forgeStatusFailed(state string) bool {
	switch strings.ToLower(state) {
	case "failure", "error":
		return true
	}
	return false
}

// enumerateForgeActionable is EnumerateActionable for a forge-only hive. A
// repo whose listing fails is marked stale without reporting a count; if
// every repo fails the pass returns an error so the cycle keeps its prior
// state instead of reporting an empty queue, the same rule the GitHub path
// follows.
func enumerateForgeActionable(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*github.ActionableResult, error) {
	repos := forgeEnumerationRepos(cfg)
	result, failed, lastErr := enumerateForgeRepos(ctx, cfg, repos, logger)
	if len(repos) > 0 && failed >= len(repos) {
		return nil, fmt.Errorf("all %d repos failed to enumerate on their forge (last error: %w)", len(repos), lastErr)
	}
	return result, nil
}

// enumerateForgeRepos lists repos through their forge adapters. A repo whose
// listing fails has no counts and is marked stale; the caller decides
// what a pass in which every repo failed means. It returns the number of
// failed repos and the last failure.
func enumerateForgeRepos(ctx context.Context, cfg *config.Config, repos []string, logger *slog.Logger) (*github.ActionableResult, int, error) {
	now := time.Now()
	result := &github.ActionableResult{
		GeneratedAt: now,
		TotalByRepo: map[string]github.RepoCounts{},
	}
	gate := newForgeIssueGate(cfg)

	var (
		issues  []github.Issue
		prs     []github.PullRequest
		held    []github.HoldItem
		heldPRs []github.PullRequest
		failed  int
		lastErr error
	)
	for _, repo := range repos {
		lister, err := forgeListerForRepo(cfg, repo)
		if err == nil {
			var enum forgeRepoEnumeration
			enum, err = enumerateForgeRepo(ctx, lister, repo, gate, now, logger)
			if err == nil {
				issues = append(issues, enum.issues...)
				prs = append(prs, enum.prs...)
				held = append(held, enum.held...)
				heldPRs = append(heldPRs, enum.heldPRs...)
				result.TotalByRepo[repo] = enum.counts
				continue
			}
		}
		failed++
		lastErr = err
		result.StaleRepos = append(result.StaleRepos, repo)
		logger.Warn("forge enumeration failed for repo; skipping it this pass (marked stale)",
			"repo", repo, "forge", cfg.ForgeKindForRepo(repo), "error", err)
	}
	if len(result.StaleRepos) > 0 {
		// Nothing was served from a last-good copy: the stale repos have no
		// data at all, current as of this pass.
		result.StaleSince = now
	}

	github.RankActionableIssues(issues)
	github.SortPullRequestsForReview(prs)
	github.SortPullRequestsForReview(heldPRs)
	github.SortHoldItemsForReview(held)

	result.Issues = github.IssueResultFromItems(issues)
	result.PRs = github.PRResult{Count: len(prs), Items: prs, Held: heldPRs}
	setHoldItems(result, held)
	return result, failed, lastErr
}

// enumerateActionableForCycle is the eval cycle's enumeration step. A
// GitHub-only hive takes the GitHub client path exactly as before; a
// forge-only hive enumerates through pkg/forge; a mixed hive enumerates
// through the GitHub client and then serves its non-GitHub repos from their
// own forge.
func enumerateActionableForCycle(ctx context.Context, cfg *config.Config, ghClient *github.Client, logger *slog.Logger) (*github.ActionableResult, error) {
	if cfg.AllReposOffGitHub() {
		return enumerateForgeActionable(ctx, cfg, logger)
	}
	result, err := ghClient.EnumerateActionable(ctx)
	if err != nil || !hiveMixesForges(cfg) {
		return result, err
	}
	return mergeForgeIntoGitHubResult(ctx, cfg, result, logger), nil
}

// hiveMixesForges reports whether the hive has repos on GitHub and at least one
// configured repo on another forge. It is false for a GitHub-only hive, so
// every mixed-hive step below leaves such a hive untouched.
func hiveMixesForges(cfg *config.Config) bool {
	if cfg == nil || cfg.AllReposOffGitHub() {
		return false
	}
	for _, repo := range cfg.Project.Repos {
		if !cfg.RepoOnGitHub(repo) {
			return true
		}
	}
	return false
}

// mergeForgeIntoGitHubResult replaces every non-GitHub repo's share of a
// mixed hive's GitHub enumeration with the share its own forge reports. The
// GitHub client lists every configured repo, so a Forgejo, Gitea or GitLab
// repo comes back empty, failed or, worse, as a same-named GitHub repo; that
// share is dropped first. A forge repo whose listing fails is marked stale
// without publishing a count; the GitHub share is kept either way.
func mergeForgeIntoGitHubResult(ctx context.Context, cfg *config.Config, result *github.ActionableResult, logger *slog.Logger) *github.ActionableResult {
	if result == nil {
		return nil
	}
	dropOffGitHubRepos(cfg, result)

	var repos []string
	for _, repo := range forgeEnumerationRepos(cfg) {
		if !cfg.RepoOnGitHub(repo) {
			repos = append(repos, repo)
		}
	}
	if len(repos) == 0 {
		return result
	}
	forgeResult, _, _ := enumerateForgeRepos(ctx, cfg, repos, logger)

	issues := append(result.Issues.Items, forgeResult.Issues.Items...)
	prs := append(result.PRs.Items, forgeResult.PRs.Items...)
	heldPRs := append(result.PRs.Held, forgeResult.PRs.Held...)
	held := append(result.Hold.Items, forgeResult.Hold.Items...)
	github.RankActionableIssues(issues)
	github.SortPullRequestsForReview(prs)
	github.SortPullRequestsForReview(heldPRs)
	github.SortHoldItemsForReview(held)

	result.Issues = github.IssueResultFromItems(issues)
	result.PRs.Count, result.PRs.Items, result.PRs.Held = len(prs), prs, heldPRs
	setHoldItems(result, held)

	if result.TotalByRepo == nil {
		result.TotalByRepo = map[string]github.RepoCounts{}
	}
	for repo, counts := range forgeResult.TotalByRepo {
		result.TotalByRepo[repo] = counts
	}
	if len(forgeResult.StaleRepos) > 0 {
		result.StaleRepos = append(result.StaleRepos, forgeResult.StaleRepos...)
		if result.StaleSince.IsZero() || forgeResult.StaleSince.Before(result.StaleSince) {
			result.StaleSince = forgeResult.StaleSince
		}
	}
	return result
}

// dropOffGitHubRepos removes every item, count and stale mark the GitHub
// client reported for a repo that lives on another forge.
func dropOffGitHubRepos(cfg *config.Config, result *github.ActionableResult) {
	onGitHub := cfg.RepoOnGitHub
	result.Issues = github.IssueResultFromItems(keepGitHubItems(result.Issues.Items, func(i github.Issue) string { return i.Repo }, onGitHub))
	prRepo := func(pr github.PullRequest) string { return pr.Repo }
	result.PRs.Items = keepGitHubItems(result.PRs.Items, prRepo, onGitHub)
	result.PRs.Count = len(result.PRs.Items)
	result.PRs.Held = keepGitHubItems(result.PRs.Held, prRepo, onGitHub)
	result.PRs.Attributed = keepGitHubItems(result.PRs.Attributed, prRepo, onGitHub)
	result.PRs.StaleDrafts = keepGitHubItems(result.PRs.StaleDrafts, prRepo, onGitHub)
	result.PRs.DraftFirst = keepGitHubItems(result.PRs.DraftFirst, prRepo, onGitHub)
	setHoldItems(result, keepGitHubItems(result.Hold.Items, func(h github.HoldItem) string { return h.Repo }, onGitHub))

	for repo := range result.TotalByRepo {
		if !onGitHub(repo) {
			delete(result.TotalByRepo, repo)
		}
	}
	for repo := range result.WorkBreakdownByRepo {
		if !onGitHub(repo) {
			delete(result.WorkBreakdownByRepo, repo)
		}
	}
	for repo := range result.WorkDetailsByRepo {
		if !onGitHub(repo) {
			delete(result.WorkDetailsByRepo, repo)
		}
	}
	patchRepoOnGitHub := func(key string) bool {
		repo, _, _ := strings.Cut(key, "#")
		return onGitHub(repo)
	}
	for key := range result.ItemPatches {
		if !patchRepoOnGitHub(key) {
			delete(result.ItemPatches, key)
		}
	}
	for key := range result.WebhookPatches {
		if !patchRepoOnGitHub(key) {
			delete(result.WebhookPatches, key)
		}
	}
	if len(result.StaleRepos) > 0 {
		result.StaleRepos = keepGitHubItems(result.StaleRepos, func(r string) string { return r }, onGitHub)
		if len(result.StaleRepos) == 0 {
			// Only the dropped repos were stale; the GitHub share is current.
			result.StaleRepos = nil
			result.StaleSince = time.Time{}
		}
	}
}

// keepGitHubItems returns the items whose repo is on GitHub, preserving order.
// A nil or empty input is returned as is.
func keepGitHubItems[T any](items []T, repoOf func(T) string, onGitHub func(string) bool) []T {
	if len(items) == 0 {
		return items
	}
	out := make([]T, 0, len(items))
	for _, it := range items {
		if onGitHub(repoOf(it)) {
			out = append(out, it)
		}
	}
	return out
}

// setHoldItems stores held items and recomputes the hold counts from them.
func setHoldItems(result *github.ActionableResult, held []github.HoldItem) {
	issues := 0
	for _, h := range held {
		if h.Type == "issue" {
			issues++
		}
	}
	result.Hold = github.HoldResult{
		Issues: issues,
		PRs:    len(held) - issues,
		Total:  len(held),
		Items:  held,
	}
}

// githubPRView returns the actionable result a GitHub-client step may act on.
// On a GitHub-only hive it is the result itself. On a mixed hive it is a
// shallow copy whose PR lists and held items keep only the repos on GitHub, so
// a step that reads or writes through the GitHub client never applies a forge
// PR's number to a same-named GitHub repo (hivecommons/hive#19709). The copy
// shares the issue lists and maps with the result; steps that mutate those
// must keep taking the result.
func githubPRView(cfg *config.Config, result *github.ActionableResult) *github.ActionableResult {
	if result == nil || !hiveMixesForges(cfg) {
		return result
	}
	view := *result
	onGitHub := cfg.RepoOnGitHub
	prRepo := func(pr github.PullRequest) string { return pr.Repo }
	view.PRs.Items = keepGitHubItems(result.PRs.Items, prRepo, onGitHub)
	view.PRs.Count = len(view.PRs.Items)
	view.PRs.Held = keepGitHubItems(result.PRs.Held, prRepo, onGitHub)
	view.PRs.Attributed = keepGitHubItems(result.PRs.Attributed, prRepo, onGitHub)
	view.PRs.StaleDrafts = keepGitHubItems(result.PRs.StaleDrafts, prRepo, onGitHub)
	view.PRs.DraftFirst = keepGitHubItems(result.PRs.DraftFirst, prRepo, onGitHub)
	setHoldItems(&view, keepGitHubItems(result.Hold.Items, func(h github.HoldItem) string { return h.Repo }, onGitHub))
	return &view
}

// githubClientForRepo returns ghClient for a repo on GitHub and nil for a repo
// a mixed hive serves from another forge, so a per-PR GitHub read is skipped
// rather than answered by a same-named GitHub repo.
func githubClientForRepo(cfg *config.Config, ghClient *github.Client, repo string) *github.Client {
	if hiveMixesForges(cfg) && !cfg.RepoOnGitHub(repo) {
		return nil
	}
	return ghClient
}

// claimScanReposFor is the duplicate-PR guard's claim-scan repo filter: nil
// (every active repo) on a GitHub-only hive, the "repo is on GitHub"
// predicate on a mixed one, so a forge repo's claims are never read from a
// same-named GitHub repo (hivecommons/hive#20690).
func claimScanReposFor(cfg *config.Config) func(repo string) bool {
	if !hiveMixesForges(cfg) {
		return nil
	}
	return cfg.RepoOnGitHub
}

// withholdForgeIssues takes a mixed hive's off-GitHub issues out of
// result.Issues while the duplicate-PR guard's GitHub sweeps label, comment on
// or close them through the GitHub client (hivecommons/hive#20690). The
// returned restore puts them back in their original order, beside the GitHub
// issues the sweeps kept (with whatever the sweeps changed on those). On a
// GitHub-only hive, or with no forge issue in the result, it changes nothing.
func withholdForgeIssues(cfg *config.Config, result *github.ActionableResult) (restore func()) {
	if result == nil || !hiveMixesForges(cfg) {
		return func() {}
	}
	original := result.Issues.Items
	onGitHub := cfg.RepoOnGitHub
	ghIssues := keepGitHubItems(original, func(i github.Issue) string { return i.Repo }, onGitHub)
	if len(ghIssues) == len(original) {
		return func() {}
	}
	result.Issues = github.IssueResultFromItems(ghIssues)
	return func() {
		key := func(i github.Issue) string { return fmt.Sprintf("%s#%d", i.Repo, i.Number) }
		kept := make(map[string]github.Issue, len(result.Issues.Items))
		for _, issue := range result.Issues.Items {
			kept[key(issue)] = issue
		}
		merged := make([]github.Issue, 0, len(result.Issues.Items)+len(original)-len(ghIssues))
		for _, issue := range original {
			if !onGitHub(issue.Repo) {
				merged = append(merged, issue)
				continue
			}
			if swept, ok := kept[key(issue)]; ok {
				merged = append(merged, swept)
				delete(kept, key(issue))
			}
		}
		for _, issue := range result.Issues.Items {
			if _, ok := kept[key(issue)]; ok {
				merged = append(merged, issue)
			}
		}
		result.Issues = github.IssueResultFromItems(merged)
	}
}

// githubIssueSweepView is the result the guard's stage and blocked sweeps
// read: the result itself on a GitHub-only hive, and on a mixed one a shallow
// copy whose held items and work-detail rows keep only the repos on GitHub
// (the sweeps only read it). Call it with the forge issues withheld.
func githubIssueSweepView(cfg *config.Config, result *github.ActionableResult) *github.ActionableResult {
	if result == nil || !hiveMixesForges(cfg) {
		return result
	}
	view := githubPRView(cfg, result)
	if result.WorkDetailsByRepo != nil {
		view.WorkDetailsByRepo = make(map[string]github.RepoWorkDetails, len(result.WorkDetailsByRepo))
		for repo, details := range result.WorkDetailsByRepo {
			if cfg.RepoOnGitHub(repo) {
				view.WorkDetailsByRepo[repo] = details
			}
		}
	}
	return view
}

// errRepoNotOnGitHub is what a mixed hive's GitHub-only read returns for a repo
// it serves from another forge.
var errRepoNotOnGitHub = errors.New("repo is served from another forge, not GitHub")

// reviewForgeRouter is the review lane's forge seam on a mixed hive
// (hivecommons/hive#19709). Forge PRs still get reviewed, so it does not drop
// them: the no-findings acknowledgement goes out through the repo's own forge
// writer, and the planner's diff reads report "unknown" (no trivial-delta or
// same-patch skip, so the head is reviewed in full) instead of asking a
// same-named GitHub repo. GitHub repos take the GitHub client exactly as before.
type reviewForgeRouter struct {
	cfg    *config.Config
	gh     *github.Client
	logger *slog.Logger
}

func (r *reviewForgeRouter) onGitHub(repo string) bool {
	return githubClientForRepo(r.cfg, r.gh, repo) != nil
}

func (r *reviewForgeRouter) ReviewPRChangedFiles(ctx context.Context, repo string, number int) ([]string, bool) {
	if !r.onGitHub(repo) {
		return nil, false
	}
	return r.gh.ReviewPRChangedFiles(ctx, repo, number)
}

func (r *reviewForgeRouter) ReviewDeltaDiff(ctx context.Context, repo, baseRef, previousHead, head string) review.DeltaDiff {
	if !r.onGitHub(repo) {
		return review.DeltaDiff{PreviousHead: strings.TrimSpace(previousHead)}
	}
	return r.gh.ReviewDeltaDiff(ctx, repo, baseRef, previousHead, head)
}

func (r *reviewForgeRouter) ReviewHeadsSamePatch(ctx context.Context, repo, base, h1, h2 string) bool {
	if !r.onGitHub(repo) {
		return false
	}
	return r.gh.ReviewHeadsSamePatch(ctx, repo, base, h1, h2)
}

func (r *reviewForgeRouter) RequestedChanges(ctx context.Context, pr github.PullRequest) (review.RequestedChanges, error) {
	if !r.onGitHub(pr.Repo) {
		return nil, nil
	}
	return r.gh.RequestedChanges(ctx, pr)
}

// ReviewRepoWriter answers for GitHub repos only: another forge's
// collaborators are not read here, so a decider on one is unknown and is not
// @-mentioned (hivecommons/hive#22716).
func (r *reviewForgeRouter) ReviewRepoWriter(ctx context.Context, repo, login string) (bool, bool) {
	if !r.onGitHub(repo) {
		return false, false
	}
	return r.gh.ReviewRepoWriter(ctx, repo, login)
}

func (r *reviewForgeRouter) CreateIssueCommentBudgeted(ctx context.Context, repo string, number int, body string) error {
	if r.onGitHub(repo) {
		return r.gh.CreateIssueCommentBudgeted(ctx, repo, number, body)
	}
	w := forgeForRepo(r.cfg, repo, r.gh, r.logger)
	if w == nil {
		return errRepoNotOnGitHub
	}
	return w.CreateIssueComment(ctx, repo, number, body)
}

// reviewPlannerReadsFor is the planner's diff reader: the GitHub client on a
// GitHub-only hive, the forge router on a mixed one, nil without a client.
func reviewPlannerReadsFor(cfg *config.Config, ghClient *github.Client, logger *slog.Logger) reviewPlannerGitHub {
	if ghClient == nil {
		return nil
	}
	if hiveMixesForges(cfg) {
		return &reviewForgeRouter{cfg: cfg, gh: ghClient, logger: logger}
	}
	return ghClient
}

// reviewAckPosterFor is postReviewAcknowledgements' writer, routed the same way.
func reviewAckPosterFor(cfg *config.Config, ghClient *github.Client, logger *slog.Logger) reviewCommentPoster {
	if ghClient == nil {
		return nil
	}
	if hiveMixesForges(cfg) {
		return &reviewForgeRouter{cfg: cfg, gh: ghClient, logger: logger}
	}
	return ghClient
}

// githubOnlyPRStates resolves a vanished PR's state through GitHub only for a
// repo on GitHub; a forge repo's PR stays unresolved rather than taking a
// same-named GitHub repo's state.
type githubOnlyPRStates struct {
	cfg *config.Config
	gh  *github.Client
}

func (g githubOnlyPRStates) GetPRState(ctx context.Context, repo string, number int) (github.PRState, error) {
	if githubClientForRepo(g.cfg, g.gh, repo) == nil {
		return github.PRState{}, errRepoNotOnGitHub
	}
	return g.gh.GetPRState(ctx, repo, number)
}

func (g githubOnlyPRStates) RecordReviewEvidenceOutcome(repo string, number int, st github.PRState, now time.Time) {
	g.gh.RecordReviewEvidenceOutcome(repo, number, st, now)
}

// reviewOutcomeStatesFor is recordReviewOutcomes' state reader.
func reviewOutcomeStatesFor(cfg *config.Config, ghClient *github.Client) prStateGetter {
	if ghClient != nil && hiveMixesForges(cfg) {
		return githubOnlyPRStates{cfg: cfg, gh: ghClient}
	}
	return ghClient
}

// githubReviewQueue keeps the review-queue entries whose PR lives on GitHub,
// for the priority-label mirror (labels are mirrored on GitHub only).
func githubReviewQueue(cfg *config.Config, queue []github.ReviewQueueEntry) []github.ReviewQueueEntry {
	if !hiveMixesForges(cfg) {
		return queue
	}
	return keepGitHubItems(queue, func(e github.ReviewQueueEntry) string { return e.Repo }, cfg.RepoOnGitHub)
}

// enrichGitHubPRs runs a GitHub enrichment step (CI status, workflow
// approvals) on the PRs that live on GitHub. On a GitHub-only hive it hands
// enrich the slice itself, exactly as before. On a mixed hive it passes only
// the GitHub PRs and writes the enriched copies back in place, so a PR on
// another forge keeps its "unknown" CI and mergeability instead of a GitHub
// lookup of a repo that is not there.
func enrichGitHubPRs(cfg *config.Config, prs []github.PullRequest, enrich func([]github.PullRequest)) {
	// Every listed PR, whatever its forge, gets the time its head was first
	// seen: the wait for its checks is measured from it.
	github.StampReviewHeadSeen(prs, time.Now())
	if !hiveMixesForges(cfg) {
		enrich(prs)
		return
	}
	idx := make([]int, 0, len(prs))
	sub := make([]github.PullRequest, 0, len(prs))
	for i, pr := range prs {
		if cfg.RepoOnGitHub(pr.Repo) {
			idx = append(idx, i)
			sub = append(sub, pr)
		}
	}
	if len(sub) == 0 {
		return
	}
	enrich(sub)
	for j, i := range idx {
		prs[i] = sub[j]
	}
}

// forgeClaimFromLabels reads the live claim a forge issue's labels carry,
// the forge relay's own record (cmd/hive/forge_request_relay.go applies
// hive/claimed-by-<lane> as its claim; there is no marker comment to scan
// on a forge-only hive). The holder and kind follow the claims package's
// suffix rule: an agent-named suffix is an agent claim collapsed to its
// lane, the generic "human" suffix is a person, a backend name or the
// fallback suffix holds as the anonymous agent, and every other non-empty
// suffix is read as an agent claim by that name. Divergence, named: the
// claims package also documents a retired per-login spelling that it reads
// as a HUMAN claim; the relay never writes that shape on a forge-only hive
// and a login cannot be told from an agent name off the label alone, so it
// is read as an agent claim here.
func forgeClaimFromLabels(labels []string) (holder, kind string) {
	for _, label := range labels {
		if !strings.HasPrefix(label, claims.ClaimedByPrefix) {
			continue
		}
		who := strings.TrimPrefix(label, claims.ClaimedByPrefix)
		if who == "" {
			continue
		}
		if who == claims.ClaimedByHuman {
			return claims.ClaimedByHuman, string(claims.KindHuman)
		}
		if claims.IsBackendName(who) || who == claims.ClaimedByFallback {
			return claims.ClaimedByFallback, string(claims.KindAgent)
		}
		return claims.ReplicaBase(who), string(claims.KindAgent)
	}
	return "", ""
}

// claimExpiryFrom bounds a forge claim the way issueclaim.FromAssignees
// bounds its inference: last activity plus the default TTL. A zero
// activity time yields no expiry, and no claim is asserted without one.
func claimExpiryFrom(updatedAt, now time.Time) *time.Time {
	if updatedAt.IsZero() {
		return nil
	}
	at := updatedAt.Add(issueclaim.DefaultTTL)
	return &at
}

// addForgeCoveredByPRLabel is the enumeration's in-memory copy of the
// covered-by-PR label synthesis annotateIssueWithClaim performs: the row
// the dashboard and the kicks read says covered while an open change
// request names the issue with a closing keyword. The stage sweep owns
// writing the forge label itself.
func addForgeCoveredByPRLabel(labels []string) []string {
	for _, l := range labels {
		if strings.EqualFold(l, github.CoveredByPRLabel) {
			return labels
		}
	}
	return append(labels, github.CoveredByPRLabel)
}

// forgeNeverMergeLabel reports whether a change request carries a never-merge
// marker label (hivecommons/hive#25907), the same vocabulary the GitHub claim
// scan reads.
func forgeNeverMergeLabel(labels []string) bool {
	for _, l := range labels {
		if github.IsNeverMergeLabel(l) {
			return true
		}
	}
	return false
}
