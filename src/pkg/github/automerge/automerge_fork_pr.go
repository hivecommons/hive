package automerge

// Fork-PR automation (operator plan P0-2).
//
// Two stalls happened repeatedly on fork pull requests and both needed a
// person:
//
//   - Prow's trigger plugin runs presubmits only for a trusted user or a PR
//     wearing `ok-to-test`. Sixteen fork PRs arrived in two weeks and eleven
//     waited for someone to add the label by hand. Part A applies it
//     automatically, once per head, after a short soak and only on a PR that
//     is not a draft, not held and not authored by a bot.
//   - `native-queue-policy` validates a hive-posted `verify PR contents`
//     status against a creator login read from a repository variable. A
//     fork-originated `pull_request` run cannot read repository variables,
//     so the check fails structurally on some fork heads no matter how good
//     the code is. Six PRs were re-authored by hand because of it. Part B
//     re-homes such a PR onto a same-repository branch with the existing
//     supersede/adoption machinery, preserving the contributor's commits and
//     sign-off, and never touches the fork.
//
// Both actions consult the write-back gate: Part A asks it for the label
// (writeback.KindCIRerun) and Part B's close-first note/close asks it for the
// adoption (writeback.KindContributorAdopt). A refused write is logged and
// skipped, never forced.

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

const (
	// forkPRReasonOKToTest is the audit reason for an automatic label.
	forkPRReasonOKToTest = "fork-pr:ok-to-test"
	// AdoptReasonForkGateRehome is the adoption reason for a structural
	// fork-head re-home. It is recorded on the store and in the supersede
	// marker.
	AdoptReasonForkGateRehome = "fork-gate-rehome"
	// forkPRRehomeLane names the synthetic lane observation.
	forkPRRehomeLane = "fork-pr"
	// forkPRAnnotationRuns bounds how many failing runs contribute to the
	// excerpt the fork-guard classifier reads.
	forkPRAnnotationRuns = 8
	// forkPRAnnotationLines bounds the excerpt lines.
	forkPRAnnotationLines = 8
	// forkPRAnnotationChars bounds the excerpt characters.
	forkPRAnnotationChars = 1800
	// forkPRAnnotationMsgChars truncates one annotation message.
	forkPRAnnotationMsgChars = 300
)

// ForkPRAutomationPolicy is the live auto_merge.fork_prs.* policy. The zero
// value is OFF, so a hive that does not wire it sees no behaviour change.
type ForkPRAutomationPolicy struct {
	OKToTestEnabled  bool
	OKToTestMinAge   time.Duration
	OKToTestRepos    map[string]bool
	RehomeEnabled    bool
	RehomeMaxPerPass int
}

// forkOKToTestRepoAllowed reports whether repo (owner/name) may be labelled.
// An empty allow-list means every watched repository.
func (p ForkPRAutomationPolicy) forkOKToTestRepoAllowed(repo string) bool {
	if !p.OKToTestEnabled {
		return false
	}
	if len(p.OKToTestRepos) == 0 {
		return true
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	if p.OKToTestRepos[repo] {
		return true
	}
	_, name, ok := strings.Cut(repo, "/")
	return ok && p.OKToTestRepos[name]
}

func (p ForkPRAutomationPolicy) rehomeMaxPerPass() int {
	if p.RehomeMaxPerPass <= 0 {
		return 1
	}
	return p.RehomeMaxPerPass
}

func (c *Engine) currentForkPRAutomationPolicy() ForkPRAutomationPolicy {
	if c == nil || c.forkPRAutomation == nil {
		return ForkPRAutomationPolicy{}
	}
	return c.forkPRAutomation()
}

// ForkPRAutomationResult counts one pass.
type ForkPRAutomationResult struct {
	Seen     int
	OKToTest int
	Rehomed  int
	Skipped  int
}

// SweepForkPRAutomation runs both fork-PR actions over every watched
// repository. It is independent of the merge lanes: a fork PR that cannot
// merge yet still deserves its presubmits and its structural re-home.
//
// A repository whose open-PR listing fails is skipped for this pass so it
// cannot stop the others (one repo timing out used to abort the whole pass);
// the first such error is still returned once every repository was visited
// so the caller's warning and transient classification keep seeing it.
func (c *Engine) SweepForkPRAutomation(ctx context.Context, targets SweepTargets) (ForkPRAutomationResult, error) {
	var result ForkPRAutomationResult
	if !c.ready() {
		return result, hgithub.ErrNoGitHubClient
	}
	var firstErr error
	policy := c.currentForkPRAutomationPolicy()
	if !policy.OKToTestEnabled && !policy.RehomeEnabled {
		return result, nil
	}
	for _, displayRepo := range c.activeRepos() {
		owner, repo := c.transport.SplitRepo(displayRepo)
		if !targets.selectsRepo(owner + "/" + repo) {
			continue
		}
		prs, skipReason, err := c.openPullRequests(ctx, owner, repo, targets)
		if err != nil {
			if isGitHubStatus(err, http.StatusNotFound) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if skipReason != "" {
			c.info("fork-pr automation skipped repo", "repo", displayRepo, "reason", skipReason)
			continue
		}
		for _, pr := range prs {
			if pr == nil || !c.isForkPR(pr) {
				continue
			}
			if !targets.selects(owner+"/"+repo, pr.GetNumber()) {
				continue
			}
			result.Seen++
			if policy.forkOKToTestRepoAllowed(displayRepo) {
				applied, err := c.reconcileForkOKToTest(ctx, displayRepo, owner, repo, pr, policy)
				switch {
				case err != nil:
					c.warn("fork-pr ok-to-test failed", "repo", displayRepo, "pr", pr.GetNumber(), "error", err)
					result.Skipped++
				case applied:
					result.OKToTest++
				default:
					result.Skipped++
				}
			}
			if policy.RehomeEnabled && result.Rehomed < policy.rehomeMaxPerPass() {
				rehomed, err := c.maybeRehomeForkPR(ctx, displayRepo, owner, repo, pr)
				if err != nil {
					c.warn("fork-pr re-home failed", "repo", displayRepo, "pr", pr.GetNumber(), "error", err)
					result.Skipped++
				} else if rehomed {
					result.Rehomed++
				}
			}
		}
	}
	return result, firstErr
}

// forkOKToTestInput is the eligibility picture for one PR. It is separated
// from the GitHub payload so the matrix is a table test.
type forkOKToTestInput struct {
	FromFork    bool
	Draft       bool
	State       string
	HeadSHA     string
	Author      string
	AuthorType  string
	AppLogin    string
	Labels      []string
	Title       string
	CreatedAt   time.Time
	AppliedHead string
	Now         time.Time
	MinAge      time.Duration
}

// forkOKToTestEligible reports whether the label may be applied and, when
// not, a short stable reason for the log.
func forkOKToTestEligible(in forkOKToTestInput) (bool, string) {
	if !in.FromFork {
		return false, "not-fork"
	}
	if in.Draft {
		return false, "draft"
	}
	if state := strings.ToLower(strings.TrimSpace(in.State)); state != "" && state != "open" {
		return false, "not-open"
	}
	if strings.TrimSpace(in.HeadSHA) == "" {
		return false, "head-unknown"
	}
	if forkBotAuthor(in.Author, in.AuthorType, in.AppLogin) {
		return false, "bot-author"
	}
	if label := forkHoldLabel(in.Labels); label != "" {
		return false, "held:" + label
	}
	if forkWIPTitle(in.Title) {
		return false, "wip-title"
	}
	if hasLabel(in.Labels, prowOkToTestLabel) {
		return false, "already-labelled"
	}
	if in.AppliedHead != "" && strings.EqualFold(in.AppliedHead, in.HeadSHA) {
		return false, "already-applied-head"
	}
	if in.CreatedAt.IsZero() {
		return false, "age-unknown"
	}
	if in.Now.Sub(in.CreatedAt) < in.MinAge {
		return false, "soaking"
	}
	return true, ""
}

// forkBotAuthor reports whether login is a bot: GitHub's Bot type, the
// `[bot]` suffix REST reports, or this hive's App.
func forkBotAuthor(login, userType, appLogin string) bool {
	login = strings.TrimSpace(login)
	if strings.EqualFold(strings.TrimSpace(userType), "Bot") {
		return true
	}
	if strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return true
	}
	return appLogin != "" && normalizeBotLogin(login) == normalizeBotLogin(appLogin)
}

// forkHoldLabel returns the label that holds the PR, "" when none does.
func forkHoldLabel(labels []string) string {
	for _, label := range labels {
		key := strings.ToLower(strings.TrimSpace(label))
		switch {
		case key == "hold", key == "needs-human", key == "wip", key == "do-not-merge/wip",
			strings.HasPrefix(key, "do-not-merge/"):
			return key
		}
	}
	return ""
}

// forkWIPTitle reports a title GitHub does not treat as draft but a
// maintainer marked as work in progress.
func forkWIPTitle(title string) bool {
	t := strings.ToUpper(strings.TrimSpace(title))
	return strings.HasPrefix(t, "WIP") || strings.HasPrefix(t, "[WIP]") || strings.HasPrefix(t, "DRAFT:")
}

// reconcileForkOKToTest applies `ok-to-test` when eligible. The head is
// remembered only after a successful write, so a failed API call retries.
func (c *Engine) reconcileForkOKToTest(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, policy ForkPRAutomationPolicy) (bool, error) {
	number := pr.GetNumber()
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	in := forkOKToTestInput{
		FromFork:    true,
		Draft:       pr.GetDraft(),
		State:       pr.GetState(),
		HeadSHA:     head,
		Author:      hgithub.SafeGetLogin(pr.GetUser()),
		AuthorType:  pr.GetUser().GetType(),
		AppLogin:    c.transport.AppBotLogin(),
		Labels:      labelNames(pr.Labels),
		Title:       pr.GetTitle(),
		CreatedAt:   pr.GetCreatedAt().Time,
		AppliedHead: c.forkOKToTestHead(owner, repo, number),
		Now:         c.now(),
		MinAge:      policy.OKToTestMinAge,
	}
	eligible, reason := forkOKToTestEligible(in)
	if !eligible {
		c.debug("fork-pr ok-to-test skipped", "repo", displayRepo, "pr", number, "head", head, "reason", reason)
		return false, nil
	}
	item := writeback.Item{
		Number:    number,
		IsPR:      true,
		Author:    in.Author,
		Labels:    in.Labels,
		CreatedAt: in.CreatedAt,
	}
	if d := c.writebackAllowed(displayRepo, item, writeback.KindCIRerun, prowOkToTestLabel); !d.Allowed {
		c.info("fork-pr ok-to-test withheld by the write-back gate", "repo", displayRepo, "pr", number, "head", head, "reason", d.Reason, "detail", d.Detail)
		return false, nil
	}
	_, err := effects.Execute(ctx, c.mutation, effects.Claim{
		Repo:   owner + "/" + repo,
		Kind:   effects.KindLabelMutation,
		Target: strconv.Itoa(number),
		Actor:  "automerge",
		Inputs: map[string]string{
			"label":    prowOkToTestLabel,
			"head_sha": head,
			"action":   "fork_ok_to_test",
		},
	}, func(ctx context.Context) (effects.Result, error) {
		_, _, apiErr := c.gh.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{prowOkToTestLabel}) // writeback:gated
		if apiErr != nil {
			return effects.Result{}, effects.NotApplied(apiErr)
		}
		return effects.Result{Provenance: prowOkToTestLabel + "@" + head}, nil
	})
	if err != nil {
		return false, err
	}
	c.rememberForkOKToTestHead(owner, repo, number, head)
	c.info("fork-pr ok-to-test label applied", "repo", displayRepo, "pr", number, "head", head, "author", in.Author, "reason", forkPRReasonOKToTest)
	return true, nil
}

func forkOKToTestKey(owner, repo string, number int) string {
	return strings.ToLower(owner+"/"+repo) + "#" + strconv.Itoa(number)
}

func (c *Engine) forkOKToTestHead(owner, repo string, number int) string {
	c.forkOKToTestMu.Lock()
	defer c.forkOKToTestMu.Unlock()
	return c.forkOKToTestApplied[forkOKToTestKey(owner, repo, number)]
}

func (c *Engine) rememberForkOKToTestHead(owner, repo string, number int, head string) {
	c.forkOKToTestMu.Lock()
	defer c.forkOKToTestMu.Unlock()
	if c.forkOKToTestApplied == nil {
		c.forkOKToTestApplied = make(map[string]string)
	}
	c.forkOKToTestApplied[forkOKToTestKey(owner, repo, number)] = head
}

// forkRehomeInput is the guardrail picture for one PR. ForkGuardChecks is the
// explicit classifier's answer (nil means at least one failing check is a
// content failure, or no check failed structurally).
type forkRehomeInput struct {
	FromFork                bool
	Draft                   bool
	BotAuthor               bool
	Labels                  []string
	ChangesRequested        bool
	NativeQueuePolicyFailed bool
	ForkGuardChecks         []string
}

// classifyForkRehome decides whether Part B may re-home. Every guardrail is
// checked before the gate classification so a held or bot PR is never even
// read for CI evidence by a caller that follows this order.
func classifyForkRehome(in forkRehomeInput) (bool, string) {
	if !in.FromFork {
		return false, "not-fork"
	}
	if in.BotAuthor {
		return false, "bot-author"
	}
	if in.Draft {
		return false, "draft"
	}
	if label := forkHoldLabel(in.Labels); label != "" {
		return false, "held:" + label
	}
	if in.ChangesRequested {
		return false, "changes-requested"
	}
	if !in.NativeQueuePolicyFailed {
		return false, "gate-not-failing"
	}
	if !slices.Contains(in.ForkGuardChecks, hgithub.NativeQueuePolicyCheck) {
		return false, "gate-not-structural"
	}
	return true, "fork-gate"
}

// maybeRehomeForkPR runs the Part B guardrails and classifier, then re-homes
// through the supersede path.
func (c *Engine) maybeRehomeForkPR(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest) (bool, error) {
	number := pr.GetNumber()
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	if head == "" {
		return false, nil
	}
	labels := labelNames(pr.Labels)
	// The cheap guardrails are evaluated before any CI read.
	pre := forkRehomeInput{
		FromFork:  true,
		Draft:     pr.GetDraft(),
		BotAuthor: forkBotAuthor(hgithub.SafeGetLogin(pr.GetUser()), pr.GetUser().GetType(), c.transport.AppBotLogin()),
		Labels:    labels,
	}
	if ok, reason := classifyForkRehome(pre); !ok && reason != "gate-not-failing" {
		c.debug("fork-pr re-home skipped", "repo", displayRepo, "pr", number, "head", head, "reason", reason)
		return false, nil
	}
	// One re-home per head: a copy that another pass already opened (even if
	// the close was refused) must not be opened again. The stage store is the
	// durable record; the label covers a store rebuilt from scratch.
	if hasLabel(labels, hgithub.SupersededLabel) {
		return false, nil
	}
	if rec, ok := c.stageStoreOrShared().Get(stageKey(owner, repo, number)); ok &&
		rec.AdoptedHead == head && rec.AdoptedBy > 0 {
		return false, nil
	}
	changesRequested, err := c.hasOutstandingChangesRequested(ctx, owner, repo, number)
	if err != nil {
		return false, err
	}
	failed, guards, err := c.forkGateEvidence(ctx, owner, repo, head)
	if err != nil {
		return false, err
	}
	post := forkRehomeInput{
		FromFork:                true,
		Draft:                   pr.GetDraft(),
		BotAuthor:               pre.BotAuthor,
		Labels:                  labels,
		ChangesRequested:        changesRequested,
		NativeQueuePolicyFailed: failed,
		ForkGuardChecks:         guards,
	}
	ok, reason := classifyForkRehome(post)
	if !ok {
		c.debug("fork-pr re-home skipped", "repo", displayRepo, "pr", number, "head", head, "reason", reason, "failing", guards)
		return false, nil
	}
	return c.rehomeForkPR(ctx, displayRepo, owner, repo, pr, head, guards)
}

// forkFailureConclusion reports the completed conclusions that count as a
// failed check for this feature. Cancelled and stale runs are ignored: a
// newer push cancels old runs and that is not evidence about the head.
func forkFailureConclusion(conclusion string) bool {
	switch strings.ToLower(strings.TrimSpace(conclusion)) {
	case "failure", "timed_out", "startup_failure", "action_required":
		return true
	}
	return false
}

// forkGateEvidence reads the head's failing checks, then applies the shared
// fork-guard classifier to them. It returns failed=true when the
// native-queue-policy check itself is red on this head. guards is non-nil
// only when EVERY failing check is a fork guard (the classifier's contract).
func (c *Engine) forkGateEvidence(ctx context.Context, owner, repo, head string) (failed bool, guards []string, err error) {
	runs, err := c.listForkCheckRuns(ctx, owner, repo, head)
	if err != nil {
		return false, nil, err
	}
	var failing []string
	var annotations []forkFailingRun
	for _, run := range runs {
		if run == nil || !strings.EqualFold(run.GetStatus(), "completed") {
			continue
		}
		if !forkFailureConclusion(run.GetConclusion()) {
			continue
		}
		name := strings.TrimSpace(run.GetName())
		if name == "" {
			continue
		}
		failing = append(failing, name)
		annotations = append(annotations, forkFailingRun{name: name, id: run.GetID()})
		if strings.EqualFold(name, hgithub.NativeQueuePolicyCheck) {
			failed = true
		}
	}
	if !failed {
		return false, nil, nil
	}
	excerpt := c.forkFailureExcerpt(ctx, owner, repo, annotations)
	return true, hgithub.ForkGuardChecksFor(true, failing, excerpt), nil
}

type forkFailingRun struct {
	name string
	id   int64
}

func (c *Engine) listForkCheckRuns(ctx context.Context, owner, repo, ref string) ([]*gh.CheckRun, error) {
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	var out []*gh.CheckRun
	for {
		page, resp, err := c.gh.Checks.ListCheckRunsForRef(ctx, owner, repo, ref, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, page.CheckRuns...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return out, nil
}

// forkFailureExcerpt mirrors hgithub's excerpt rules closely enough for the
// fork-guard classifier: one "<check>: <message>" line per annotation, in
// run order, bounded so a noisy shard cannot crowd every check out.
func (c *Engine) forkFailureExcerpt(ctx context.Context, owner, repo string, runs []forkFailingRun) string {
	seen := map[string]bool{}
	var lines []string
	total := 0
	for idx, run := range runs {
		if idx >= forkPRAnnotationRuns || len(lines) >= forkPRAnnotationLines {
			break
		}
		anns, _, err := c.gh.Checks.ListCheckRunAnnotations(ctx, owner, repo, run.id, &gh.ListOptions{PerPage: 20})
		if err != nil {
			continue
		}
		added := 0
		for _, a := range anns {
			level := strings.ToLower(strings.TrimSpace(a.GetAnnotationLevel()))
			if level != "failure" && level != "warning" {
				continue
			}
			msg := strings.TrimSpace(a.GetMessage())
			if msg == "" || seen[msg] {
				continue
			}
			seen[msg] = true
			if nl := strings.IndexByte(msg, '\n'); nl > 0 {
				msg = msg[:nl]
			}
			if len(msg) > forkPRAnnotationMsgChars {
				msg = msg[:forkPRAnnotationMsgChars]
			}
			line := run.name + ": " + msg
			if total+len(line) > forkPRAnnotationChars || len(lines) >= forkPRAnnotationLines {
				return strings.Join(lines, "\n")
			}
			lines = append(lines, line)
			total += len(line)
			added++
			if added >= 2 {
				break
			}
		}
	}
	return strings.Join(lines, "\n")
}

// rehomeForkPR pushes the fork head to `hive/adopt-<n>` in the base
// repository, opens a superseding App PR with the same commits and sign-off,
// and lets the close-first supersession path comment on and close the
// original (subject to the write-back gate). Nothing is pushed to or edited
// on the fork.
func (c *Engine) rehomeForkPR(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, head string, guards []string) (bool, error) {
	number := pr.GetNumber()
	obs := stageObservation{
		Lane:       forkPRRehomeLane,
		Display:    displayRepo,
		Owner:      owner,
		Repo:       repo,
		Number:     number,
		HeadSHA:    head,
		Labels:     labelNames(pr.Labels),
		Reason:     AdoptReasonForkGateRehome,
		LaneReason: "fork-guard:" + strings.Join(guards, ","),
		Author:     hgithub.SafeGetLogin(pr.GetUser()),
		AuthorKind: authorkind.Human,
		Title:      pr.GetTitle(),
		URL:        pr.GetHTMLURL(),
		Body:       pr.GetBody(),
		OpenedAt:   pr.GetCreatedAt().Time,
		BaseRef:    pr.GetBase().GetRef(),
	}
	if pr.GetHead().GetRepo() != nil {
		obs.HeadRepo = pr.GetHead().GetRepo().GetFullName()
	}
	if pr.GetHead() != nil {
		obs.HeadRef = pr.GetHead().GetRef()
	}
	if obs.BaseRef == "" {
		return false, nil
	}
	// The action writes on a PR the hive did not author (the supersede note
	// and the close), so it is refusable by the write-back gate. A refusal
	// writes nothing at all: opening the copy behind a refused note would
	// leave two active PRs with no explanation on the original.
	if !c.forkRehomeCloseAllowed(displayRepo, obs) {
		c.info("fork-pr re-home withheld by the write-back gate", "repo", displayRepo, "pr", number, "head", head)
		return false, nil
	}
	store := c.stageStoreOrShared()
	key := stageKey(owner, repo, number)
	// MarkAdopted only updates an existing record.
	store.Observe(key, stagelabels.AdoptedByHive, AdoptReasonForkGateRehome)
	policy := c.stagePolicy()
	policy.AdoptSupersedeCloseFirst = true
	if strings.TrimSpace(policy.HiveID) == "" {
		policy.HiveID = "hive"
	}
	comments, err := c.supersedeAdoptedPR(ctx, store, key, obs, stagelabels.Record{}, policy, AdoptReasonForkGateRehome, 0, false, false, c.now())
	if saveErr := store.Save(); saveErr != nil {
		c.warn("fork-pr re-home: persisting adoption record failed", "repo", displayRepo, "pr", number, "error", saveErr)
	}
	if err != nil {
		return false, err
	}
	if comments == 0 {
		return false, nil
	}
	c.info("fork-pr re-homed from fork head", "repo", displayRepo, "pr", number, "head", head, "guards", guards, "reason", AdoptReasonForkGateRehome)
	return true, nil
}

// forkRehomeCloseAllowed asks the write-back gate whether the original may
// be commented on and closed as superseded. A refused close still allows the
// keep-open note.
func (c *Engine) forkRehomeCloseAllowed(displayRepo string, obs stageObservation) bool {
	return c.writebackAllowed(displayRepo, writebackItemForObservation(obs), writeback.KindContributorAdopt, "").Allowed
}
