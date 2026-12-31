package github

import (
	"context"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issueshape"
	"github.com/hivecommons/hive/pkg/redmain"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Shared-CI tracking issues: the deterministic half of the shared-CI
// detector.
//
// The `[shared-ci] <check> failing across <owner/repo>` incident issue is
// what the red-main breaker, the PR-request refusal, the kick builders and
// the rerun sweep all key on, but until now only an agent filed it: the
// fix-lane policy tells an agent to run hive-baseline-check.sh on a red PR
// it is repairing and file the incident on a DEFER_TO_INCIDENT verdict.
// When no agent picked one of the red PRs up, nothing was filed. On the
// projectbluefin hive (2026-11-08..10) `zizmor` sat red on ten
// projectbluefin/server PRs and `validate` on nine projectbluefin/finpilot
// PRs for more than a day each: the scanner's kick listed every one of
// them (most as fork PRs it may only comment on) and it moved on, and the
// red-main breaker never saw either check, because zizmor's newest run on
// main predated the cause and finpilot's validate does not run on main.
//
// SweepSharedCIIssues closes that gap from the governor's own snapshot, at
// no extra cost per PR: when one check is failing with the same failure
// signature on MinPRs or more open PRs in a repository, or has tripped the
// red-main breaker, it files one tracking issue under the same title the
// agents use, or keeps the one it filed earlier up to date. The signature
// is the error the annotations print (askpolicy.FailureSignature), so the
// tracker lists only the PRs failing the dominant error, and after one
// error's tracker closes a different error in the same check files at
// once. A check that is also red on the PRs' base branch needs neither the
// threshold nor one signature. An incident someone else opened is left
// alone: it has already reached the triage queue. It never comments on the
// PRs.

const (
	// SharedCIIssueMarker marks a tracking issue this sweep filed; only
	// such an issue's body is ever edited.
	SharedCIIssueMarker = "<!-- hive-shared-ci-tracker -->"

	// SharedCIIssueLane is the lane the tracking issue is routed to: CI is
	// the ci-maintainer's work. The Flow panel's Start a fix button kicks
	// the agent of this lane (hivecommons/hive#28743).
	SharedCIIssueLane = "ci-maintainer"

	// DefaultSharedCIIssueMaxWrites caps the issue creates and body edits
	// one pass makes.
	DefaultSharedCIIssueMaxWrites = 5

	// sharedCIIssueSettle is how long a PR cluster must persist before an
	// issue is filed for it, so one burst of runner errors that reds a few
	// PRs at once and clears on the next run does not file an incident.
	// A red-main fact needs no settling: the breaker already waited hours.
	sharedCIIssueSettle = 30 * time.Minute

	// After an incident for the same check closes, the sweep waits this
	// long before filing a new one: a completed close gives the rerun
	// sweep and branch updates time to turn the PRs green; a "not
	// planned" close is a maintainer saying no.
	sharedCIIssueRefileAfterCompleted  = 24 * time.Hour
	sharedCIIssueRefileAfterNotPlanned = 7 * 24 * time.Hour

	// sharedCIIssueMaxListedPRs caps how many pull requests the tracker
	// body lists. The rerun sweep re-runs every PR the body names over
	// successive passes, so this bound is the whole difference between a
	// waiting PR recovering and never being looked at again; 200 refs keep
	// the line well inside an issue body (hivecommons/hive#27773).
	sharedCIIssueMaxListedPRs    = 200
	sharedCIIssueMaxExcerptLines = 10
	// sharedCIIssueMaxIssuePages bounds each issue listing (newest first,
	// 100 per page); the red-main sweep's tracking lookup shares it.
	sharedCIIssueMaxIssuePages = 3
)

// sharedCIIssueLabels are applied to a new tracking issue.
var sharedCIIssueLabels = []string{config.AgentLaneLabel(SharedCIIssueLane), "kind/bug"}

// SharedCIIssueTitle is the incident title for check in fullRepo, the
// form SharedCITrackingCheck parses.
func SharedCIIssueTitle(check, fullRepo string) string {
	return fmt.Sprintf("%s %s failing across %s", sharedCIIncidentTitlePrefix, strings.TrimSpace(check), fullRepo)
}

// SharedCICluster is one check failing across a repository: on PRs open
// PRs at once, on the default branch past the red-main threshold (Main),
// or both.
type SharedCICluster struct {
	// Repo is "owner/repo".
	Repo string
	// Check is the check-run name as GitHub reports it.
	Check string
	// Signature is the error signature the cluster's dominant group of PRs
	// shares (askpolicy.FailureSignature over their failure annotations);
	// "" when no annotation was read, and always "" on a red-main or
	// base-red cluster, which matches by check name. The tracker body records it in a hidden
	// marker so a later, different error in the same check is a new
	// incident, not the refile wait.
	Signature string
	// PRs are the open PRs failing Check the same way — the dominant
	// signature's group plus the PRs with no signature — ascending. A
	// red-main or base-red cluster lists every PR failing the check.
	PRs []int
	// BaseRed is set when Check is also red on the base branch of one of
	// those PRs (PullRequest.BaseRedChecks): by a run read on the base, or
	// by the signature or derived rule without one.
	BaseRed bool
	// BaseRedRunRead is set when that base red was read from a run on the
	// base branch (PullRequest.BaseRedChecksRunRead), not only inferred
	// from the PRs' shared failure. The tracker body may call the base
	// branch red only then (hivecommons/hive#29016).
	BaseRedRunRead bool
	// Main is the red-main fact when the breaker tripped on Check.
	Main *redmain.Fact
	// Excerpt are the distinct annotation lines the failing runs of the
	// listed PRs carry for Check, without the "<check>: " prefix.
	Excerpt []string
}

func (cl SharedCICluster) key() string {
	return strings.ToLower(cl.Repo) + "\x00" + strings.ToLower(cl.Check)
}

// sharedCIClusterBuilder accumulates one check's red PRs across the pass,
// each PR's error signature kept apart until the dominant group is known.
type sharedCIClusterBuilder struct {
	cl     SharedCICluster
	main   *redmain.Fact
	allPRs map[int]bool
	// perSig maps an error signature (askpolicy.FailureSignature; "" when
	// no annotation was read) to the PRs whose check printed it.
	perSig map[string]map[int]bool
	// excerpt maps an error signature to its distinct annotation messages;
	// anyExcerpt is every distinct message the check printed, for a
	// red-main or base-red cluster, which is the check's incident, not one
	// error's.
	excerpt    map[string][]string
	anyExcerpt []string
}

// observe records one red PR's evidence for one check under sig.
func (b *sharedCIClusterBuilder) observe(pr PullRequest, check, sig string) {
	b.allPRs[pr.Number] = true
	if b.perSig[sig] == nil {
		b.perSig[sig] = map[int]bool{}
	}
	b.perSig[sig][pr.Number] = true
	for _, name := range pr.BaseRedChecks {
		if strings.EqualFold(name, check) {
			b.cl.BaseRed = true
		}
	}
	for _, name := range pr.BaseRedChecksRunRead {
		if strings.EqualFold(name, check) {
			b.cl.BaseRedRunRead = true
		}
	}
	for _, line := range strings.Split(pr.CIFailureExcerpt, "\n") {
		msg, ok := strings.CutPrefix(strings.TrimSpace(line), check+": ")
		msg = strings.TrimSpace(msg)
		if !ok || msg == "" {
			continue
		}
		if len(b.anyExcerpt) < sharedCIIssueMaxExcerptLines && !slices.Contains(b.anyExcerpt, msg) {
			b.anyExcerpt = append(b.anyExcerpt, msg)
		}
		if len(b.excerpt[sig]) < sharedCIIssueMaxExcerptLines && !slices.Contains(b.excerpt[sig], msg) {
			b.excerpt[sig] = append(b.excerpt[sig], msg)
		}
	}
}

// finish picks the cluster's group. A red-main fact or a check red on the
// PRs' base branch keeps the check-name rule: every red PR is listed, every
// excerpt line kept, and no signature recorded. Otherwise the dominant signature — the one the most PRs carry,
// the smallest winning a tie — names the group, and only the PRs that
// carry it are listed, plus the PRs with no signature, which count with
// that group.
func (b *sharedCIClusterBuilder) finish() SharedCICluster {
	cl := b.cl
	cl.PRs = make([]int, 0, len(b.allPRs))
	for n := range b.allPRs {
		cl.PRs = append(cl.PRs, n)
	}
	sort.Ints(cl.PRs)
	if b.main != nil || cl.BaseRed {
		cl.Main = b.main
		cl.Excerpt = b.anyExcerpt
		return cl
	}
	noSig := len(b.perSig[""])
	best, bestSig := 0, ""
	for _, sig := range slices.Sorted(maps.Keys(b.perSig)) {
		if sig == "" {
			continue
		}
		if n := len(b.perSig[sig]); n > best {
			best, bestSig = n, sig
		}
	}
	cl.Signature = bestSig
	cl.Excerpt = b.excerpt[bestSig]
	if bestSig == "" {
		return cl // no annotation on any PR: the check's name is the group
	}
	group := make([]int, 0, best+noSig)
	for n := range b.perSig[bestSig] {
		group = append(group, n)
	}
	for n := range b.perSig[""] {
		group = append(group, n)
	}
	sort.Ints(group)
	cl.PRs = group
	return cl
}

// SharedCIClusters groups red PRs by repository and failing check, and in
// one check by error signature (askpolicy.FailureSignature over each PR's
// failure annotations), keeping each group of at least minPRs PRs that
// fail the same way, plus every tripped red-main fact. A check also red on
// its PRs' base branch (BaseRedChecks) is kept with fewer PRs too — one is
// enough, since the base itself proves the failure is shared — and dedupes
// into the same tracker as the threshold and red-main paths. repoKey
// normalizes a PR's repo to "owner/repo" (facts are keyed that way). A
// failing check that only refuses fork PRs (ForkGuardChecksFor) is not
// counted: it is red on every fork PR by design. Nor is one that says its red
// is the PR's own (CheckRedIsOwnVerdict). The result is sorted by PR
// count, then repo and check, so a capped pass handles the widest failure
// first.
func SharedCIClusters(prs []PullRequest, facts map[string]*redmain.Fact, repoKey func(string) string, minPRs int) []SharedCICluster {
	if minPRs < 2 {
		minPRs = 2
	}
	if repoKey == nil {
		repoKey = func(s string) string { return s }
	}
	newBuilder := func(repo, check string) *sharedCIClusterBuilder {
		return &sharedCIClusterBuilder{
			cl:      SharedCICluster{Repo: repo, Check: check},
			allPRs:  map[int]bool{},
			perSig:  map[string]map[int]bool{},
			excerpt: map[string][]string{},
		}
	}
	byKey := map[string]*sharedCIClusterBuilder{}
	ordered := append([]PullRequest(nil), prs...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Number < ordered[j].Number })
	for _, pr := range ordered {
		if pr.Number <= 0 || pr.CIStatus != "failure" {
			continue
		}
		repo := repoKey(pr.Repo)
		for _, check := range pr.FailingChecks {
			if strings.TrimSpace(check) == "" || ForkGuardChecksFor(pr.FromFork, []string{check}, pr.CIFailureExcerpt) != nil || pr.CheckRedIsOwnVerdict(check) {
				continue
			}
			// A credit line sits in each PR's own commit messages: no
			// change to the base or a workflow clears it, so it is never
			// a shared failure (hivecommons/hive#29016). The AI credit
			// check fails only for that; the squash sign-off check fails
			// for other reasons too, so only the PRs whose own commits
			// carry the line are skipped.
			if IsAICreditCheck(check) || pr.FailsOnAICreditLine(check) {
				continue
			}
			k := (SharedCICluster{Repo: repo, Check: check}).key()
			if byKey[k] == nil {
				byKey[k] = newBuilder(repo, check)
			}
			// Two different errors in one check are two groups: the
			// signature is the error the annotations print, with runs of
			// digits collapsed, so one cause is one group however it
			// names itself (hivecommons/hive#23206).
			byKey[k].observe(pr, check, askpolicy.FailureSignature(check, pr.CIFailureAnnotations))
		}
	}
	// Red-main facts keep matching by check name: the breaker already
	// waited, so the check is the incident whatever error each PR prints.
	for repo, fact := range facts {
		if fact == nil || strings.TrimSpace(fact.Check) == "" {
			continue
		}
		k := (SharedCICluster{Repo: repoKey(repo), Check: fact.Check}).key()
		if byKey[k] == nil {
			byKey[k] = newBuilder(repoKey(repo), fact.Check)
		}
		if byKey[k].main == nil {
			byKey[k].main = fact
		}
	}
	var out []SharedCICluster
	for _, b := range byKey {
		cl := b.finish()
		// minPRs PRs failing one check the same way, or a tripped
		// red-main fact (fewer PRs are still worth naming beside it). A
		// base-red check is shared on the base's own evidence: one PR is
		// enough and no signature agreement is required.
		if cl.Main != nil || cl.BaseRed || len(cl.PRs) >= minPRs {
			out = append(out, cl)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].PRs) != len(out[j].PRs) {
			return len(out[i].PRs) > len(out[j].PRs)
		}
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Check < out[j].Check
	})
	return out
}

// sharedCIIssueExcerptLine makes one CI annotation line safe for the issue
// body: no code-fence breakout, and no `<two words>` span that the issue
// template guard would refuse as an unfilled placeholder.
func sharedCIIssueExcerptLine(s string) string {
	s = strings.ReplaceAll(s, "```", "'''")
	s = strings.ReplaceAll(s, "<", "‹")
	return strings.ReplaceAll(s, ">", "›")
}

// sharedCIIssuePRCount is "1 open pull request" or "N open pull requests".
func sharedCIIssuePRCount(n int) string {
	if n == 1 {
		return "1 open pull request"
	}
	return fmt.Sprintf("%d open pull requests", n)
}

// RenderSharedCIIssueBody is the tracking issue body for cl. It carries no
// timestamp of its own, so an unchanged failure renders the same body and
// costs no edit.
func RenderSharedCIIssueBody(cl SharedCICluster) string {
	var b strings.Builder
	b.WriteString(SharedCIIssueMarker + "\n")
	b.WriteString(sharedCISignatureMarker(cl.Signature) + "\n")
	branch := "the default branch"
	if cl.Main != nil && cl.Main.Branch != "" {
		branch = "`" + cl.Main.Branch + "`"
	}
	switch {
	case cl.Main != nil:
		fmt.Fprintf(&b, "**Summary:** The required check `%s` has been red on %s of %s since %s, so pull requests "+
			"opened against it are red too", cl.Check, branch, cl.Repo, cl.Main.Since.UTC().Format("2006-01-02 15:04 UTC"))
		if n := len(cl.PRs); n > 0 {
			fmt.Fprintf(&b, " (%s failing it now)", sharedCIIssuePRCount(n))
		}
		b.WriteString(". The hive opened this issue so the failure is looked at once, here, instead of once per pull request.\n\n")
	case cl.BaseRed && cl.BaseRedRunRead:
		fmt.Fprintf(&b, "**Summary:** The `%s` check is red on the base branch, so pull requests opened against it are "+
			"red too (%s failing it now). The hive opened this issue so the failure is looked at once, here, instead of "+
			"once per pull request.\n\n", cl.Check, sharedCIIssuePRCount(len(cl.PRs)))
	default:
		fmt.Fprintf(&b, "**Summary:** The `%s` check is failing on %s in %s at the same time. "+
			"When one check fails on this many pull requests, the cause is usually shared (the base branch, a workflow, "+
			"a pinned action or the runner image), not any single change. The hive opened this issue so the failure is "+
			"looked at once, here, instead of once per pull request.\n\n", cl.Check, sharedCIIssuePRCount(len(cl.PRs)), cl.Repo)
	}
	b.WriteString("### Evidence\n\n")
	fmt.Fprintf(&b, "- Check: `%s`\n", cl.Check)
	if len(cl.PRs) > 0 {
		refs := make([]string, 0, len(cl.PRs))
		for i, n := range cl.PRs {
			if i == sharedCIIssueMaxListedPRs {
				refs = append(refs, fmt.Sprintf("and %d more", len(cl.PRs)-i))
				break
			}
			refs = append(refs, fmt.Sprintf("#%d", n))
		}
		fmt.Fprintf(&b, "- Open pull requests failing it (%d): %s\n", len(cl.PRs), strings.Join(refs, ", "))
	}
	switch {
	case cl.Main != nil:
		fmt.Fprintf(&b, "- Default branch: red on %s since %s", branch, cl.Main.Since.UTC().Format("2006-01-02 15:04 UTC"))
		if cl.Main.RunURL != "" {
			fmt.Fprintf(&b, " (failing run: %s)", cl.Main.RunURL)
		}
		b.WriteString("\n")
	case cl.BaseRed && cl.BaseRedRunRead:
		b.WriteString("- Default branch: the newest run of this check on the pull requests' base branch is red too.\n")
	case cl.BaseRed:
		b.WriteString("- Default branch: no run of this check was read on the base branch, so none says it is red there; " +
			"the pull requests' shared base commit is the evidence.\n")
	default:
		b.WriteString("- Default branch: the newest run of this check on the base branch is not red. Either these pull " +
			"requests are behind their base, or something outside the branch changed since that run (a moved action " +
			"tag, a new runner image, an upstream outage).\n")
	}
	if len(cl.Excerpt) > 0 {
		b.WriteString("\nLog excerpt from the failing runs:\n\n```text\n")
		for _, line := range cl.Excerpt {
			b.WriteString(sharedCIIssueExcerptLine(line) + "\n")
		}
		b.WriteString("```\n")
	}
	b.WriteString("\n### Next step\n\n")
	b.WriteString("Repair the shared cause once, usually with one pull request against the base branch or the shared " +
		"workflow, then close this issue. Pull requests that are only behind their base may also need their branch updated.\n\n")
	b.WriteString("_The hive keeps this description in step with the failing pull requests while the failure lasts " +
		"(edits do not notify) and does not comment on the pull requests listed here._\n")
	return b.String()
}

// SharedCIIssueTracker remembers when each PR cluster was first seen, so a
// cluster is filed only once it has lasted sharedCIIssueSettle. The caller
// owns one per process; a restart only delays a filing.
type SharedCIIssueTracker struct {
	mu        sync.Mutex
	firstSeen map[string]time.Time
}

// NewSharedCIIssueTracker returns an empty tracker.
func NewSharedCIIssueTracker() *SharedCIIssueTracker {
	return &SharedCIIssueTracker{firstSeen: map[string]time.Time{}}
}

// observe records this pass's clusters and forgets the ones that are gone.
func (t *SharedCIIssueTracker) observe(clusters []SharedCICluster, now time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	present := map[string]bool{}
	for _, cl := range clusters {
		k := cl.key()
		present[k] = true
		if _, ok := t.firstSeen[k]; !ok {
			t.firstSeen[k] = now
		}
	}
	for k := range t.firstSeen {
		if !present[k] {
			delete(t.firstSeen, k)
		}
	}
}

// settled reports whether cl may be filed at now.
func (t *SharedCIIssueTracker) settled(cl SharedCICluster, now time.Time) bool {
	if cl.Main != nil || t == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	first, ok := t.firstSeen[cl.key()]
	return ok && now.Sub(first) >= sharedCIIssueSettle
}

// SharedCIIssueOptions bounds one SweepSharedCIIssues pass.
type SharedCIIssueOptions struct {
	// MinPRs is the PR threshold; non-positive means
	// config.DefaultSharedCIIssuesMinPRs.
	MinPRs int
	// MaxWrites caps creates plus edits; non-positive means
	// DefaultSharedCIIssueMaxWrites.
	MaxWrites int
	// Tracker settles new PR clusters; nil files them on first sight.
	Tracker *SharedCIIssueTracker
	Audit   func(SharedCIIssueEvent)
	// Now overrides the clock in tests.
	Now func() time.Time
}

// SharedCIIssueEvent is one tracking issue filed or updated.
type SharedCIIssueEvent struct {
	Repo   string
	Check  string
	Issue  int
	PRs    []int
	OnMain bool
	// Action is "filed" or "updated".
	Action string
}

// SharedCIIssueResult summarizes one pass.
type SharedCIIssueResult struct {
	Clusters int
	Events   []SharedCIIssueEvent
	Skipped  int
}

// SweepSharedCIIssues files or updates one `[shared-ci]` tracking issue per
// check that is failing across a repository (see the file comment).
// actionable is the governor's latest snapshot; the sweep reads PRs and
// red-main facts from it and makes no per-PR call. Only repositories with a
// cluster are read: one open-issue listing each, plus one closed-issue
// listing before a new issue is filed. A failed lookup files nothing.
func (c *Client) SweepSharedCIIssues(ctx context.Context, actionable *ActionableResult, opts SharedCIIssueOptions) (*SharedCIIssueResult, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	res := &SharedCIIssueResult{}
	if actionable == nil {
		return res, nil
	}
	minPRs := opts.MinPRs
	if minPRs <= 0 {
		minPRs = config.DefaultSharedCIIssuesMinPRs
	}
	maxWrites := opts.MaxWrites
	if maxWrites <= 0 {
		maxWrites = DefaultSharedCIIssueMaxWrites
	}
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	prs := make([]PullRequest, 0, len(actionable.PRs.Items)+len(actionable.PRs.Held))
	prs = append(prs, actionable.PRs.Items...)
	prs = append(prs, actionable.PRs.Held...)
	clusters := SharedCIClusters(prs, actionable.RedMain, c.redMainRepoKey, minPRs)
	opts.Tracker.observe(clusters, now)
	active := map[string]bool{}
	for _, repo := range c.activeRepos() {
		active[strings.ToLower(c.redMainRepoKey(repo))] = true
	}
	ctx = WithRESTCaller(ctx, "hive:shared_ci_issues")
	openByRepo := map[string]map[string]*gh.Issue{}
	var folded []sharedCIOwnedTracker
	writes := 0
	for _, cl := range clusters {
		if ctx.Err() != nil {
			c.rememberSharedCITrackers(openByRepo, folded)
			return res, ctx.Err()
		}
		repoKey := strings.ToLower(cl.Repo)
		if !active[repoKey] {
			continue
		}
		res.Clusters++
		if writes >= maxWrites {
			res.Skipped++
			continue
		}
		owner, name := c.splitRepo(cl.Repo)
		open, known := openByRepo[repoKey]
		if !known {
			var err error
			open, err = c.openSharedCIIncidentIssues(ctx, owner, name)
			if err != nil {
				c.logger.Debug("shared-ci issues: open incident lookup failed; filing nothing for the repo this pass", "repo", cl.Repo, "error", err)
			}
			openByRepo[repoKey] = open
		}
		if open == nil {
			res.Skipped++
			continue
		}
		body := advisory.NeutralizeMentions(RenderSharedCIIssueBody(cl))
		if existing := open[strings.ToLower(cl.Check)]; existing != nil {
			ev, wrote, err := c.updateSharedCIIssue(ctx, cl, existing, body)
			if wrote {
				writes++
			}
			if err != nil {
				c.logger.Warn("shared-ci issues: tracking issue update failed", "repo", cl.Repo, "check", cl.Check, "issue", existing.GetNumber(), "error", err)
				res.Skipped++
				continue
			}
			if ev != nil {
				res.Events = append(res.Events, *ev)
				if opts.Audit != nil {
					opts.Audit(*ev)
				}
			}
			continue
		}
		if n := sharedCIOverlappingIncident(open, cl); n != 0 {
			c.logger.Info("shared-ci issues: check folded into the open incident for the same pull requests", "repo", cl.Repo, "check", cl.Check, "issue", n)
			prs := make(map[int]bool, len(cl.PRs))
			for _, pr := range cl.PRs {
				prs[pr] = true
			}
			folded = append(folded, sharedCIOwnedTracker{repo: repoKey, check: strings.ToLower(cl.Check), issue: n, prs: prs})
			res.Skipped++
			continue
		}
		if !opts.Tracker.settled(cl, now) {
			continue
		}
		recent, err := c.sharedCIIssueRecentlyClosed(ctx, owner, name, cl.Check, cl.Signature, now)
		if err != nil || recent {
			if err != nil {
				c.logger.Debug("shared-ci issues: closed incident lookup failed; not filing", "repo", cl.Repo, "check", cl.Check, "error", err)
			}
			res.Skipped++
			continue
		}
		title := SharedCIIssueTitle(cl.Check, owner+"/"+name)
		if d := c.WritebackAllowed(cl.Repo, writeback.Item{HiveAuthored: true}, writeback.KindIssueFile, title); !d.Allowed {
			res.Skipped++
			continue
		}
		writes++
		created, err := c.CreateIssue(ctx, CreateIssueRequest{Repo: owner + "/" + name, Title: title, Body: body, Labels: sharedCIIssueLabels, Origin: config.OriginSourceGovernor}) // writeback:gated, WritebackAllowed consulted above
		if err != nil {
			c.logger.Warn("shared-ci issues: filing the tracking issue failed", "repo", cl.Repo, "check", cl.Check, "error", err)
			res.Skipped++
			continue
		}
		open[strings.ToLower(cl.Check)] = &gh.Issue{Number: gh.Ptr(created.Number), Title: gh.Ptr(title), Body: gh.Ptr(body)}
		if created.AlreadyExisted || created.Consolidated || created.RejectedTwin {
			// An open twin already tracks it, or a maintainer rejected the
			// same finding: nothing new was filed.
			continue
		}
		if cl.Main != nil {
			c.redMainTracker().SetTrackingIssue(c.redMainRepoKey(cl.Repo), cl.Main.Check, created.Number)
		}
		ev := SharedCIIssueEvent{Repo: owner + "/" + name, Check: cl.Check, Issue: created.Number, PRs: cl.PRs, OnMain: cl.Main != nil, Action: "filed"}
		c.logger.Info("shared-ci issues: tracking issue filed", "repo", ev.Repo, "check", ev.Check, "issue", ev.Issue, "prs", len(ev.PRs), "on_main", ev.OnMain)
		res.Events = append(res.Events, ev)
		if opts.Audit != nil {
			opts.Audit(ev)
		}
	}
	c.rememberSharedCITrackers(openByRepo, folded)
	return res, nil
}

// SharedCIIssueEnsureResult is what one EnsureSharedCIIssue call left: the
// tracking issue the cluster now has (0 when none), what the call did with
// it, and — when nothing was filed — why.
type SharedCIIssueEnsureResult struct {
	// Issue is the tracking issue after the call, 0 when none exists.
	Issue int
	// URL is that issue's page, "" when unknown.
	URL string
	// Action is "filed" (a new issue was created), "updated" (an issue this
	// sweep owns was brought up to date), "reused" (an open tracker was
	// found and needed no change, or another check's open tracker already
	// covers these pull requests) or "not-filed" (a gate refused).
	Action string
	// Note says why nothing was filed, when Action is "not-filed".
	Note string
}

// EnsureSharedCIIssue files or reuses the `[shared-ci]` tracking issue for
// one cluster, on a person's click from the Flow panel's Start a fix button
// (hivecommons/hive#28743). It is the sweep's per-cluster path without the
// sweep's pacing: a click is a person's deliberate ask, so the cluster needs
// no settling and no minimum of pull requests — a check red on the base
// branch is shared on the base's own evidence. Every gate the sweep keeps
// still holds: an open tracker is reused and updated rather than
// duplicated, an incident someone else opened is left alone, a check whose
// pull requests another check's open tracker already covers is folded into
// it, a recently closed incident is not re-filed, and the writeback gate is
// consulted. err is set only when a lookup failed and nothing could be
// decided.
func (c *Client) EnsureSharedCIIssue(ctx context.Context, cl SharedCICluster) (*SharedCIIssueEnsureResult, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	if strings.TrimSpace(cl.Check) == "" || strings.TrimSpace(cl.Repo) == "" {
		return nil, fmt.Errorf("shared-ci issue: a cluster needs a repository and a check")
	}
	ctx = WithRESTCaller(ctx, "hive:shared_ci_issues")
	owner, name := c.splitRepo(cl.Repo)
	open, err := c.openSharedCIIncidentIssues(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	body := advisory.NeutralizeMentions(RenderSharedCIIssueBody(cl))
	if existing := open[strings.ToLower(cl.Check)]; existing != nil {
		ev, _, err := c.updateSharedCIIssue(ctx, cl, existing, body)
		if err != nil {
			return &SharedCIIssueEnsureResult{Issue: existing.GetNumber(), URL: existing.GetHTMLURL(), Action: "updated"}, err
		}
		// An incident someone else opened is theirs: never edited, never
		// duplicated.
		if !c.sharedCIIssueOwned(existing) {
			return &SharedCIIssueEnsureResult{Issue: existing.GetNumber(), URL: existing.GetHTMLURL(), Action: "reused",
				Note: "an incident someone else opened already tracks it, so the hive leaves it alone"}, nil
		}
		// Remember it as the sweep would, so the panel hides the button on
		// the next refresh instead of waiting for the sweep's next pass.
		c.rememberSharedCITracker(sharedCIOwnedTracker{repo: strings.ToLower(owner + "/" + name), check: strings.ToLower(cl.Check), issue: existing.GetNumber(), prs: sharedCIIssueListedPRs(existing.GetBody())})
		if ev != nil {
			return &SharedCIIssueEnsureResult{Issue: existing.GetNumber(), URL: existing.GetHTMLURL(), Action: ev.Action}, nil
		}
		return &SharedCIIssueEnsureResult{Issue: existing.GetNumber(), URL: existing.GetHTMLURL(), Action: "reused"}, nil
	}
	if n := sharedCIOverlappingIncident(open, cl); n != 0 {
		return &SharedCIIssueEnsureResult{Issue: n, Action: "reused",
			Note: "another check's open incident already lists these pull requests"}, nil
	}
	if recent, err := c.sharedCIIssueRecentlyClosed(ctx, owner, name, cl.Check, cl.Signature, time.Now()); err != nil {
		return nil, err
	} else if recent {
		return &SharedCIIssueEnsureResult{Action: "not-filed",
			Note: "an incident for this check was closed recently, so the hive does not file another"}, nil
	}
	title := SharedCIIssueTitle(cl.Check, owner+"/"+name)
	if d := c.WritebackAllowed(cl.Repo, writeback.Item{HiveAuthored: true}, writeback.KindIssueFile, title); !d.Allowed {
		return &SharedCIIssueEnsureResult{Action: "not-filed", Note: "the repository's settings refuse issue filing by the hive"}, nil
	}
	created, err := c.CreateIssue(ctx, CreateIssueRequest{Repo: owner + "/" + name, Title: title, Body: body, Labels: sharedCIIssueLabels, Origin: config.OriginSourceGovernor}) // writeback:gated — WritebackAllowed consulted above
	if err != nil {
		return nil, err
	}
	if created.AlreadyExisted || created.Consolidated || created.RejectedTwin {
		// An open twin already tracks it, or a maintainer rejected the same
		// finding: nothing new was filed.
		return &SharedCIIssueEnsureResult{Issue: created.Number, URL: created.URL, Action: "reused"}, nil
	}
	if cl.Main != nil {
		c.redMainTracker().SetTrackingIssue(c.redMainRepoKey(cl.Repo), cl.Main.Check, created.Number)
	}
	// Remember it as the sweep would, so the panel hides the button on the
	// next refresh instead of waiting for the sweep's next pass.
	prs := make(map[int]bool, len(cl.PRs))
	for _, n := range cl.PRs {
		prs[n] = true
	}
	c.rememberSharedCITracker(sharedCIOwnedTracker{repo: strings.ToLower(owner + "/" + name), check: strings.ToLower(cl.Check), issue: created.Number, prs: prs})
	c.logger.Info("shared-ci issues: tracking issue filed on a person's click", "repo", owner+"/"+name, "check", cl.Check, "issue", created.Number, "prs", len(cl.PRs))
	return &SharedCIIssueEnsureResult{Issue: created.Number, URL: created.URL, Action: "filed"}, nil
}

// rememberSharedCITracker upserts one open tracker into the client's memory
// (see rememberSharedCITrackers for the shape). The sweep replaces the whole
// memory each pass; this keeps one a person's click just filed or updated
// readable until then, so the Flow panel knows a fix is under way at once.
func (c *Client) rememberSharedCITracker(t sharedCIOwnedTracker) {
	c.sharedCITrackersMu.Lock()
	defer c.sharedCITrackersMu.Unlock()
	for i, prev := range c.sharedCITrackers {
		if prev.repo == t.repo && prev.check == t.check {
			c.sharedCITrackers[i] = t
			return
		}
	}
	c.sharedCITrackers = append(c.sharedCITrackers, t)
}

// sharedCIIssuePRListPrefix starts the body line RenderSharedCIIssueBody
// writes for the affected pull requests.
const sharedCIIssuePRListPrefix = "- Open pull requests failing it ("

// sharedCISignatureMarkerPrefix starts the hidden body line that records
// the error signature a tracker was filed for. The signature is
// hex-encoded: error text must not break out of the comment, and
// sharedCIMarkerRE (<!-- hive-shared-ci-<n> -->) must not match it.
const sharedCISignatureMarkerPrefix = "<!-- hive-shared-ci-signature: "

// sharedCISignatureMarker records sig in a tracking issue body.
func sharedCISignatureMarker(sig string) string {
	return sharedCISignatureMarkerPrefix + hex.EncodeToString([]byte(sig)) + " -->"
}

// parseSharedCISignatureMarker reads the error signature a tracking issue
// body records; "" when the body carries no marker (a tracker filed before
// signatures, or one this sweep did not write).
func parseSharedCISignatureMarker(body string) string {
	for _, line := range strings.Split(body, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), sharedCISignatureMarkerPrefix)
		if !ok {
			continue
		}
		encoded, ok := strings.CutSuffix(rest, " -->")
		if !ok {
			continue
		}
		raw, err := hex.DecodeString(strings.TrimSpace(encoded))
		if err != nil {
			return ""
		}
		return string(raw)
	}
	return ""
}

// sharedCIOwnedTracker is one open [shared-ci] tracking issue this sweep
// owns, as the last SweepSharedCIIssues pass read it: the repo (lower-cased
// "owner/repo") and check (lower-cased) it tracks, its issue number and the
// pull requests its body lists. The red-PR enrichment holds a listed pull
// request on it without a deferral marker (sharedCIOwnedTrackerForPR).
type sharedCIOwnedTracker struct {
	repo  string
	check string
	issue int
	prs   map[int]bool
}

// sharedCIIssueListedPRs reads the pull-request numbers a tracker body's
// affected-PR line names (RenderSharedCIIssueBody). The "and N more" tail of
// a list capped at sharedCIIssueMaxListedPRs names no numbers, so those pull
// requests are simply not returned: the hold fails open, towards the repair
// lists, like every other unread answer.
func sharedCIIssueListedPRs(body string) map[int]bool {
	out := map[int]bool{}
	for _, line := range strings.Split(body, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), sharedCIIssuePRListPrefix)
		if !ok {
			continue
		}
		_, list, ok := strings.Cut(rest, "): ")
		if !ok {
			continue
		}
		for _, ref := range strings.Split(list, ", ") {
			n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(ref), "#"))
			if err == nil && n > 0 {
				out[n] = true
			}
		}
	}
	return out
}

// rememberSharedCITrackers rebuilds the client's memory of the open
// [shared-ci] trackers this sweep owns from the issue listings this pass
// read (openByRepo, lower-cased repo key to lower-cased check to issue).
// Only a tracker this sweep filed counts (sharedCIIssueOwned): anyone can
// open an issue with that title, so an agent-filed or person-filed incident
// keeps holding pull requests through the deferral marker an agent stamped
// only. The memory is replaced, not merged: a tracker a failed or skipped
// listing did not read is forgotten until a later pass reads it again, which
// releases its pull requests to the repair lists for one cycle rather than
// holding them on an incident nobody has seen this pass.
//
// folded are the checks this pass folded into another check's tracker
// (sharedCIOverlappingIncident). An owned tracker covers them too, for the
// pull requests it lists that are also in the folded check's cluster
// (hivecommons/hive#27711).
func (c *Client) rememberSharedCITrackers(openByRepo map[string]map[string]*gh.Issue, folded []sharedCIOwnedTracker) {
	remembered := make([]sharedCIOwnedTracker, 0, len(openByRepo))
	for repoKey, open := range openByRepo {
		if len(open) == 0 {
			continue
		}
		for check, issue := range open {
			if issue == nil || !c.sharedCIIssueOwned(issue) {
				continue
			}
			remembered = append(remembered, sharedCIOwnedTracker{
				repo:  repoKey,
				check: check,
				issue: issue.GetNumber(),
				prs:   sharedCIIssueListedPRs(issue.GetBody()),
			})
		}
	}
	for _, f := range folded {
		for _, t := range remembered {
			if t.repo != f.repo || t.issue != f.issue {
				continue
			}
			maps.DeleteFunc(f.prs, func(pr int, _ bool) bool { return !t.prs[pr] })
			remembered = append(remembered, f)
			break
		}
	}
	sort.Slice(remembered, func(i, j int) bool {
		if remembered[i].repo != remembered[j].repo {
			return remembered[i].repo < remembered[j].repo
		}
		if remembered[i].issue != remembered[j].issue {
			return remembered[i].issue < remembered[j].issue
		}
		return remembered[i].check < remembered[j].check
	})
	c.sharedCITrackersMu.Lock()
	c.sharedCITrackers = remembered
	c.sharedCITrackersMu.Unlock()
}

// OpenSharedCITracker reports the open `[shared-ci]` tracking issue this
// sweep remembers for repo's check ("owner/repo", matched without case),
// 0 when none is open or nothing was read yet. The Flow panel reads it to
// know a fix is already under way before the red-main breaker trips
// (hivecommons/hive#28743); it makes no GitHub call.
func (c *Client) OpenSharedCITracker(repo, check string) int {
	if c == nil {
		return 0
	}
	key := strings.ToLower(strings.TrimSpace(repo))
	owner, name := c.splitRepo(key)
	if owner != "" {
		key = owner + "/" + name
	}
	check = strings.ToLower(strings.TrimSpace(check))
	c.sharedCITrackersMu.RLock()
	defer c.sharedCITrackersMu.RUnlock()
	for _, t := range c.sharedCITrackers {
		if t.repo == key && t.check == check {
			return t.issue
		}
	}
	return 0
}

// sharedCIOverlappingIncident returns the lowest-numbered open tracking
// issue of this sweep (it carries SharedCIIssueMarker) for another check
// whose affected-PR line names one of cl's pull requests, 0 when none does.
// One outage that turns several checks red on the same pull requests is one
// incident (hivecommons/hive#21334), so the caller files nothing for cl. A
// red-main cluster is never folded: the red-main breaker looks its tracking
// issue up by check name.
func sharedCIOverlappingIncident(open map[string]*gh.Issue, cl SharedCICluster) int {
	if cl.Main != nil || len(cl.PRs) == 0 {
		return 0
	}
	mine := make(map[string]bool, len(cl.PRs))
	for _, n := range cl.PRs {
		mine[fmt.Sprintf("#%d", n)] = true
	}
	best := 0
	for check, issue := range open {
		if issue == nil || check == strings.ToLower(cl.Check) || !strings.Contains(issue.GetBody(), SharedCIIssueMarker) {
			continue
		}
		for _, line := range strings.Split(issue.GetBody(), "\n") {
			rest, ok := strings.CutPrefix(strings.TrimSpace(line), sharedCIIssuePRListPrefix)
			if !ok {
				continue
			}
			_, list, ok := strings.Cut(rest, "): ")
			if !ok {
				continue
			}
			for _, ref := range strings.Split(list, ", ") {
				if mine[strings.TrimSpace(ref)] && (best == 0 || issue.GetNumber() < best) {
					best = issue.GetNumber()
				}
			}
		}
	}
	return best
}

// sharedCIIssueOwned reports whether issue is a tracking issue this sweep
// filed: it carries the marker and, when the hive knows its own accounts,
// one of them wrote it.
func (c *Client) sharedCIIssueOwned(issue *gh.Issue) bool {
	if issue == nil || !strings.Contains(issue.GetBody(), SharedCIIssueMarker) {
		return false
	}
	return !c.knowsOwnAccounts() || c.isHiveAccount(issue.GetUser())
}

// updateSharedCIIssue edits the body of a tracking issue this sweep filed
// when the failure it describes changed. Any other open incident for the
// check is left alone. wrote reports an attempted GitHub write.
func (c *Client) updateSharedCIIssue(ctx context.Context, cl SharedCICluster, existing *gh.Issue, body string) (ev *SharedCIIssueEvent, wrote bool, err error) {
	if !c.sharedCIIssueOwned(existing) {
		return nil, false, nil
	}
	owner, name := c.splitRepo(cl.Repo)
	if leak, ok := c.scanCanaryText(body, "hive-shared-ci-issue:"+owner+"/"+name); ok && c.canaryFailClosed {
		return nil, false, fmt.Errorf("ioscan canary leak detected: agent=%s source=%s", leak.Agent, leak.Source)
	}
	body = logscrub.ScrubString(body)
	if strings.TrimSpace(existing.GetBody()) == strings.TrimSpace(body) {
		return nil, false, nil
	}
	item := writeback.Item{HiveAuthored: true, Number: existing.GetNumber(), Author: safeGetLogin(existing.GetUser()), Labels: issueLabelNames(existing.Labels)}
	if d := c.WritebackAllowed(cl.Repo, item, writeback.KindIssueFile, existing.GetTitle()); !d.Allowed {
		return nil, false, nil
	}
	var resp *gh.Response
	_, resp, err = c.client.Issues.Edit(ctx, owner, name, existing.GetNumber(), &gh.IssueRequest{Body: gh.Ptr(body)}) // writeback:gated — WritebackAllowed consulted above
	c.noteWritebackOutcome(owner+"/"+name, resp, err)
	if err != nil {
		return nil, true, err
	}
	existing.Body = gh.Ptr(body)
	return &SharedCIIssueEvent{Repo: owner + "/" + name, Check: cl.Check, Issue: existing.GetNumber(), PRs: cl.PRs, OnMain: cl.Main != nil, Action: "updated"}, true, nil
}

// sharedCIIncidentCheck is SharedCITrackingCheck that also accepts an
// incident an agent titled with its own tag in front
// (`[scanner] [shared-ci] lint failing across o/r`), so the sweep never
// files a second incident beside it.
func sharedCIIncidentCheck(title, fullRepo string) (string, bool) {
	if check, ok := SharedCITrackingCheck(title, fullRepo); ok {
		return check, true
	}
	if tag := issueshape.AgentPrefix(title); tag != "" && tag != "shared-ci" {
		return SharedCITrackingCheck(issueshape.StripAgentPrefix(title), fullRepo)
	}
	return "", false
}

// openSharedCIIncidentIssues maps a lower-cased check name to the open
// `[shared-ci] <check> failing across <owner/repo>` issue in owner/repo
// (the lowest number when several are open).
func (c *Client) openSharedCIIncidentIssues(ctx context.Context, owner, repo string) (map[string]*gh.Issue, error) {
	opts := &gh.IssueListByRepoOptions{
		State:       "open",
		Sort:        "created",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	out := map[string]*gh.Issue{}
	for page := 0; page < sharedCIIssueMaxIssuePages; page++ {
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return nil, fmt.Errorf("listing open shared-CI incidents in %s/%s: %w", owner, repo, err)
		}
		for _, issue := range issues {
			if issue == nil || issue.IsPullRequest() {
				continue
			}
			check, ok := sharedCIIncidentCheck(issue.GetTitle(), owner+"/"+repo)
			if !ok {
				continue
			}
			if prev, seen := out[check]; !seen || issue.GetNumber() < prev.GetNumber() {
				out[check] = issue
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}
	return out, nil
}

// sharedCIIssueRecentlyClosed reports whether an incident for check in
// owner/repo closed recently enough that a new one must wait: within
// sharedCIIssueRefileAfterCompleted of a completed close, or
// sharedCIIssueRefileAfterNotPlanned of a "not planned" one. The wait
// holds only when the closed tracker was filed for the same error
// signature, or when either side recorded none — a different error in the
// same check is a new incident and files at once.
func (c *Client) sharedCIIssueRecentlyClosed(ctx context.Context, owner, repo, check, signature string, now time.Time) (bool, error) {
	want := strings.ToLower(strings.TrimSpace(check))
	since := now.Add(-sharedCIIssueRefileAfterNotPlanned)
	opts := &gh.IssueListByRepoOptions{
		State:       "closed",
		Sort:        "updated",
		Direction:   "desc",
		Since:       cacheableSince(since),
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	for page := 0; page < sharedCIIssueMaxIssuePages; page++ {
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return false, fmt.Errorf("listing closed shared-CI incidents in %s/%s: %w", owner, repo, err)
		}
		for _, issue := range issues {
			if issue == nil || issue.IsPullRequest() || issue.ClosedAt == nil {
				continue
			}
			if got, ok := sharedCIIncidentCheck(issue.GetTitle(), owner+"/"+repo); !ok || got != want {
				continue
			}
			wait := sharedCIIssueRefileAfterCompleted
			if strings.EqualFold(issue.GetStateReason(), "not_planned") {
				wait = sharedCIIssueRefileAfterNotPlanned
			}
			if now.Sub(issue.GetClosedAt().Time) < wait {
				if old := parseSharedCISignatureMarker(issue.GetBody()); old == "" || signature == "" || old == signature {
					return true, nil
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}
	return false, nil
}
