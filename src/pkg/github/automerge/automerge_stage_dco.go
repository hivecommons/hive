package automerge

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Hive-owned DCO signal (hivecommons/hive#12542).
//
// Prow's dco plugin wrote `dco-signoff: yes|no`; the operator wants one green
// `dco` pill (red `no-dco` when a commit is unsigned) and wants a missing
// sign-off to send the PR straight back to its author — no waiting for CI or
// a reviewer verdict. So the stage pass reads the PR's commits itself, once
// per head (cached in the stage store), and:
//   - sets Desired.DCO so Plan writes exactly one of `dco` / `no-dco`
//     (Prow's `dco-signoff: *` pair is foreign and left alone, #13125);
//   - on DCONo overrides the lane's stage with the rework stage (072, or 070
//     when self-authored) under LaneReasonDCOMissing, so the 072 nudge fires
//     with the exact rebase command on the first evaluation of the head.

// stageDCOMaxPages bounds the commits read: GitHub caps the PR commits
// endpoint at 250 commits, three pages of 100 covers it.
const stageDCOMaxPages = 3

// signedOffByRE matches one Signed-off-by trailer line.
var signedOffByRE = regexp.MustCompile(`(?mi)^Signed-off-by: .+`)

type dcoStats struct {
	total         int
	unsigned      int
	unsignedHive  int
	unsignedOther int
	// unsignedCommits are the SHAs counted in unsigned, oldest first.
	unsignedCommits []string
	// unsettled is true while a remediation commit waits for the DCO check
	// (dcoRemediatedCommits): the result must not be cached for the head.
	unsettled        bool
	squashUnsafeHive int
	// squashUnsafeOther counts signed commits the PR author did not
	// certify but their own author did: a maintainer's fix pushed onto
	// someone else's PR (hivecommons/hive#24908). A squash would land them
	// under the PR author's name with someone else's sign-off — the
	// attribution gate's foreign-signoff — and only a merge commit keeps
	// their attribution. The hive's own commits are counted in
	// squashUnsafeHive instead.
	squashUnsafeOther int
	// mismatchedSignoff counts signed commits certified by nobody involved:
	// not the PR author, not the commit's own author. No merge method
	// repairs that shape, so it never elects one.
	mismatchedSignoff int
	// hiveCommits are the SHAs counted in squashUnsafeHive, oldest first;
	// hiveCommitsFirst is true when no other non-merge commit comes before
	// any of them (signoffAuthorCarried).
	hiveCommits      []string
	hiveCommitsFirst bool
	// firstCommitAt is when the earliest commit was authored; zero when the
	// result came from the store.
	firstCommitAt time.Time
}

// earliestAuthoredAt is the oldest author date among commits, which a rebase
// keeps (it rewrites only the committer date); zero when none carries one.
func earliestAuthoredAt(commits []*gh.RepositoryCommit) time.Time {
	var first time.Time
	for _, rc := range commits {
		at := rc.GetCommit().GetAuthor().GetDate().Time
		if !at.IsZero() && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	return first
}

// dcoCommitStats counts the non-merge commits and those without a trailer.
// Merge-from-base commits are skipped, as the DCO App and Prow's plugin do.
func dcoCommitStats(commits []*gh.RepositoryCommit) (total, unsigned int) {
	stats := dcoCommitStatsDetailed(commits, "")
	return stats.total, stats.unsigned
}

func dcoCommitStatsDetailed(commits []*gh.RepositoryCommit, appLogin string) dcoStats {
	return dcoCommitStatsDetailedForAuthor(commits, appLogin, "")
}

func dcoCommitStatsDetailedForAuthor(commits []*gh.RepositoryCommit, appLogin, prAuthor string) dcoStats {
	return dcoCommitStatsForSquashAuthor(commits, appLogin, prAuthor, botSquashAuthor(prAuthor))
}

// dcoCommitStatsForSquashAuthor is dcoCommitStatsDetailedForAuthor with the
// squash-attribution verdict on the PR author made explicit: selfSquash means
// a squash under prAuthor attributes the hive's commits to the hive itself
// (a bot author, or one of this hive's own identities: project.ai_author,
// the App bot), so no signed hive commit is squash-unsafe. Unsigned commits
// are still counted and rejected.
func dcoCommitStatsForSquashAuthor(commits []*gh.RepositoryCommit, appLogin, prAuthor string, selfSquash bool) dcoStats {
	return dcoCommitStatsForHive(commits, appLogin, prAuthor, selfSquash, nil)
}

// dcoCommitStatsForHive is dcoCommitStatsForSquashAuthor with the hive's own
// identities (isHive, StageLabelPolicy.HiveAuthor) counted as the hive's, both
// when splitting unsigned commits and when counting squash-unsafe signed ones
// (hivecommons/hive#16703); a nil isHive counts only the App bot.
func dcoCommitStatsForHive(commits []*gh.RepositoryCommit, appLogin, prAuthor string, selfSquash bool, isHive func(login string) bool) dcoStats {
	var stats dcoStats
	hiveCommitAfterOther := false
	for _, rc := range commits {
		if rc == nil || len(rc.Parents) > 1 {
			continue
		}
		stats.total++
		msg := rc.GetCommit().GetMessage()
		if !signedOffByRE.MatchString(msg) {
			stats.unsigned++
			if dcoCommitOwnedByHive(rc, appLogin, isHive) {
				stats.unsignedHive++
			} else {
				stats.unsignedOther++
			}
		} else if !selfSquash && dcoCommitOwnedByHive(rc, appLogin, isHive) && !commitHasPRAuthorSignoff(rc, prAuthor) {
			hiveCommitAfterOther = hiveCommitAfterOther || stats.total-1 > stats.squashUnsafeHive
			stats.squashUnsafeHive++
			if sha := rc.GetSHA(); sha != "" {
				stats.hiveCommits = append(stats.hiveCommits, sha)
			}
		} else if !selfSquash && !dcoCommitOwnedByHive(rc, appLogin, isHive) && !commitHasPRAuthorSignoff(rc, prAuthor) {
			// Signed, not the hive's, and not certified by the PR author:
			// either the commit's own author signed it (a squash would
			// misattribute it — merge-commit material, hivecommons/hive#24908)
			// or nobody involved did (no merge method repairs it).
			if commitHasAuthorSignoff(rc) {
				stats.squashUnsafeOther++
			} else {
				stats.mismatchedSignoff++
			}
		}
	}
	stats.hiveCommitsFirst = stats.squashUnsafeHive > 0 && !hiveCommitAfterOther
	return stats
}

// dcoCommitByHive reports whether an unsigned commit is the hive's own to
// rewrite with sign-off. Only GitHub's linkage of the commit to the App bot
// counts (commitByApp): git author/committer names and emails are
// contributor-controlled, so a lane-looking address never makes a commit
// hive-owned. Anything else is "other" and re-homes.
func dcoCommitByHive(commit *gh.RepositoryCommit, appLogin string) bool {
	return commitByApp(commit, appLogin)
}

// dcoCommitOwnedByHive is dcoCommitByHive that also counts a commit GitHub
// links (by author login) to one of the hive's own identities (isHive:
// project.ai_author, the login the hive's agents push as). Only GitHub's
// linkage counts here too, never the git author name, so a collaborator's
// unsigned commit under their own email stays "other" and is never signed by
// the App (hivecommons/hive#16685).
//
// Trust assumption (hivecommons/hive#16702): GitHub derives the login from
// the git author email and the hive's agents push plain, unsigned git
// commits (app_signed_commits re-authors only the PR's opening head), so
// neither Commit.Verification nor the committer can tell an agent's commit
// from one a pusher authored with project.ai_author's email. Requiring
// either would stop the hive re-signing its own fix commits. The in-place
// path that acts on this split needs a base-repo head the App can push
// (adoptionDCORepairMode), so only collaborators with push access can
// present such a commit, and they are trusted not to. commitByApp has the
// same property for the App bot login.
func dcoCommitOwnedByHive(commit *gh.RepositoryCommit, appLogin string, isHive func(login string) bool) bool {
	if dcoCommitByHive(commit, appLogin) {
		return true
	}
	if commit == nil || isHive == nil {
		return false
	}
	login := strings.TrimSpace(commit.GetAuthor().GetLogin())
	return login != "" && isHive(login)
}

// stageDCO returns the commit check for the observation's head, reading the
// commits only when the store has no result for this head (the caller
// caches the result, including how many unsigned commits are the App's own,
// with Store.NoteDCO, the sign-off attribution split with
// Store.NoteDCOSignoff and the hive's commits with
// Store.NoteDCOHiveCommits, once the record exists). A read
// failure leaves the state unknown (labels untouched, stage unchanged) and
// is reported, never fatal.
func (c *Engine) stageDCO(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, policy StageLabelPolicy) (dcoStats, error) {
	if obs.HeadSHA == "" {
		return dcoStats{}, nil
	}
	appLogin := c.transport.AppBotLogin()
	selfSquash := botSquashAuthor(obs.Author) || hiveAuthoredPR(obs, policy, appLogin)
	// A split cached before hive identities counted (hivecommons/hive#16701) filed
	// project.ai_author commits as "other"; read the commits once more so
	// a hive-authored head is re-signed rather than left waiting.
	if rec, ok := store.Get(key); ok && (policy.HiveAuthor == nil || rec.DCOSplitHiveIdentity) {
		if t, u, cached := rec.DCOFor(obs.HeadSHA); cached {
			// Records cached before the ownership split existed carry
			// none; an in-place adoption decides repair-vs-rehome on it,
			// so read the commits once more for that case only. The same
			// for the sign-off attribution split (#24908): a record cached
			// before it existed reads as unknown, never as zero, so the
			// maintainer-fix election is not silently skipped. A self-squash
			// head never uses that split, so it needs no re-read.
			other, mismatched, signoffCached := rec.DCOSignoffFor(obs.HeadSHA)
			// A record that counted hive commits before their SHAs were kept
			// (hivecommons/hive#27633) is read again once too.
			hiveCommits, hiveFirst, hiveCommitsCached := rec.DCOHiveCommitsFor(obs.HeadSHA)
			signoffCached = signoffCached && (rec.DCOSquashUnsafeHive == 0 || hiveCommitsCached)
			// Records from before unsigned commits were named are read once
			// more too: their author may have repaired them since
			// (hivecommons/hive#29175).
			unsignedCommits, named := rec.DCOUnsignedCommitsFor(obs.HeadSHA)
			signoffCached = signoffCached && (u == 0 || named)
			if (u > 0 || rec.DCOSquashUnsafeKnown) && (u == 0 || rec.DCOSplitKnown(obs.HeadSHA) || !rec.AdoptedInPlace()) && (signoffCached || (selfSquash && (u == 0 || named))) {
				unsafe := rec.DCOSquashUnsafeHive
				if selfSquash {
					unsafe, other, mismatched = 0, 0, 0
					hiveCommits, hiveFirst = nil, false
				}
				return dcoStats{total: t, unsigned: u, unsignedCommits: unsignedCommits, unsignedHive: rec.DCOUnsignedHive, unsignedOther: u - rec.DCOUnsignedHive, squashUnsafeHive: unsafe, squashUnsafeOther: other, mismatchedSignoff: mismatched, hiveCommits: hiveCommits, hiveCommitsFirst: hiveFirst}, nil
			}
		}
	}
	// A list cut off at GitHub's cap is judged as read, as before.
	all, _, err := hgithub.ListPRRepositoryCommits(ctx, c.gh, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		return dcoStats{}, err
	}
	stats := dcoCommitStatsForHive(all, appLogin, obs.Author, selfSquash, policy.HiveAuthor)
	stats.firstCommitAt = earliestAuthoredAt(all)
	if stats.unsigned == 0 {
		return stats, nil
	}
	repaired, settled, err := c.dcoRemediatedCommits(ctx, obs.Owner, obs.Repo, obs.HeadSHA, all)
	if err != nil {
		return dcoStats{}, err
	}
	stats.unsettled = !settled
	stats.dropRemediated(all, repaired, func(rc *gh.RepositoryCommit) bool { return dcoCommitOwnedByHive(rc, appLogin, policy.HiveAuthor) })
	return stats, nil
}

// dropRemediated takes the repaired commits (dcoRemediatedCommits) out of the
// unsigned counts and names the ones that are left. The squash attribution
// counts do not change.
func (s *dcoStats) dropRemediated(commits []*gh.RepositoryCommit, repaired map[string]bool, ownedByHive func(*gh.RepositoryCommit) bool) {
	s.unsignedCommits = nil
	for _, rc := range commits {
		if rc == nil || len(rc.Parents) > 1 || signedOffByRE.MatchString(rc.GetCommit().GetMessage()) {
			continue
		}
		switch {
		case !repaired[rc.GetSHA()]:
			s.unsignedCommits = append(s.unsignedCommits, rc.GetSHA())
			continue
		case ownedByHive(rc):
			s.unsignedHive--
		default:
			s.unsignedOther--
		}
		s.unsigned--
	}
}

// dcoGateSeen is what the last CI walk of a PR's head saw: whether a DCO
// context was required on the base branch or reported on the head.
type dcoGateSeen struct {
	head string
	gate bool
}

// dcoGateContexts reports whether the required or observed check sets carry
// a DCO context, and whether they carry the squash sign-off check.
func dcoGateContexts(required, observed map[string]bool) (gate, squashGate bool) {
	for _, set := range []map[string]bool{required, observed} {
		for name := range set {
			if hgithub.IsDCOContext(name) {
				gate = true
			}
			if isSquashSignoffCheck(name) {
				squashGate = true
			}
		}
	}
	return gate, squashGate
}

func (c *Engine) rememberDCOGate(owner, repo string, number int, head string, required, observed map[string]bool) {
	if c == nil || number <= 0 || strings.TrimSpace(head) == "" {
		return
	}
	gate, _ := dcoGateContexts(required, observed)
	c.dcoGateHeadsMu.Lock()
	defer c.dcoGateHeadsMu.Unlock()
	if c.dcoGateHeads == nil {
		c.dcoGateHeads = make(map[string]dcoGateSeen)
	}
	c.dcoGateHeads[c.evaluatedHeadKey(owner, repo, number)] = dcoGateSeen{head: head, gate: gate}
}

// contributorDCORequired reports whether the repo requires DCO for this head,
// by the same rule the stage pass routes on (dcoRequired): the per-repo
// governor.labels.stage.dco.required override when set, else a DCO context
// seen by this head's CI walk. A head with no CI walk on record is treated
// as required, so missing evidence never lets an unsigned head merge.
func (c *Engine) contributorDCORequired(owner, repo string, pr *gh.PullRequest) bool {
	if policy := c.stagePolicy(); policy.DCORequired != nil {
		if required, ok := policy.DCORequired(owner + "/" + repo); ok {
			return required
		}
	}
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	c.dcoGateHeadsMu.Lock()
	seen, ok := c.dcoGateHeads[c.evaluatedHeadKey(owner, repo, pr.GetNumber())]
	c.dcoGateHeadsMu.Unlock()
	if !ok || head == "" || seen.head != head {
		return true
	}
	return seen.gate
}

// contributorDCOGate requires author-matching sign-off before any Hive merge
// of a non-Hive PR on a repo that requires DCO (contributorDCORequired). A
// green label cannot authorize the head and the live no-dco label can
// refuse it. On a repo without a DCO requirement the no-dco label is
// informational and the gate passes (hivecommons/hive#24229).
//
// Bot authors are exempt for the same reason the squash attribution check
// skips them: a bot's commits cannot carry a DCO trailer (Renovate and
// Dependabot sign nothing), and a squash under a [bot] author stays
// bot-authored, so there is no person whose certification the gate could
// require. This includes the stage reconciler's own no-dco label, which the
// gate would otherwise read as a refusal (hivecommons/hive#23951).
//
// A commit whose own author signed it off with a later DCO remediation commit
// counts as signed where the repository allows that and the DCO app's check
// passed on the head (dcoRemediatedCommits, hivecommons/hive#29175).
func (c *Engine) contributorDCOGate(ctx context.Context, owner, repo string, pr *gh.PullRequest) (string, error) {
	author := hgithub.SafeGetLogin(pr.GetUser())
	if botSquashAuthor(author) || hiveAuthoredPR(stageObservation{Author: author}, c.stagePolicy(), c.transport.AppBotLogin()) {
		return "", nil
	}
	if !c.contributorDCORequired(owner, repo, pr) {
		return "", nil
	}
	for _, label := range pr.Labels {
		if strings.EqualFold(strings.TrimSpace(label.GetName()), stagelabels.NoDCOLabel) {
			return prstage.ContributorLaneReasonNoDCO, nil
		}
	}
	const checkReason = "contributor-lane:dco-check"
	ctx = hgithub.WithRESTCaller(ctx, "hive:automerge_contributor_dco")
	commits, complete, err := hgithub.ListPRRepositoryCommits(ctx, c.gh, owner, repo, pr.GetNumber())
	if err != nil {
		return checkReason, err
	}
	if !complete || pr.GetCommits() > len(commits) {
		return checkReason, fmt.Errorf("incomplete commit list for %s/%s#%d", owner, repo, pr.GetNumber())
	}
	head := pr.GetHead().GetSHA()
	if len(commits) == 0 || head == "" || commits[len(commits)-1].GetSHA() != head {
		return checkReason, fmt.Errorf("commit list for %s/%s#%d does not match head %s", owner, repo, pr.GetNumber(), head)
	}
	var unsigned []string
	for _, commit := range commits {
		if len(commit.Parents) <= 1 && !commitHasAuthorSignoff(commit) {
			unsigned = append(unsigned, commit.GetSHA())
		}
	}
	if len(unsigned) == 0 {
		return "", nil
	}
	repaired, _, err := c.dcoRemediatedCommits(ctx, owner, repo, head, commits)
	if err != nil {
		return checkReason, err
	}
	if slices.ContainsFunc(unsigned, func(sha string) bool { return !repaired[sha] }) {
		return prstage.ContributorLaneReasonNoDCO, nil
	}
	return "", nil
}

func commitHasAuthorSignoff(commit *gh.RepositoryCommit) bool {
	login := commit.GetAuthor().GetLogin()
	authorEmail := strings.TrimSpace(commit.GetCommit().GetAuthor().GetEmail())
	for line := range strings.Lines(commit.GetCommit().GetMessage()) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && strings.EqualFold(key, "Signed-off-by") {
			if email := signedOffEmail(value); email != "" && (strings.EqualFold(email, authorEmail) || githubNoreplyMatchesLogin(email, login)) {
				return true
			}
		}
	}
	return false
}

// hiveAuthoredPR reports whether the PR is the hive's own: author/hive by
// kind, observed under the self-authored lane, authored by the App bot, or
// authored by one of the identities the policy names as this hive's
// (project.ai_author — the clanker login the hive's agents open PRs as).
// Such a PR is never re-homed for sign-off attribution: a squash under its
// author attributes the hive's commits to the hive (hivecommons/hive#16619).
func hiveAuthoredPR(obs stageObservation, policy StageLabelPolicy, appLogin string) bool {
	if obs.AuthorKind == authorkind.Hive || obs.Lane == stageLaneSelf {
		return true
	}
	author := strings.TrimSpace(obs.Author)
	if author == "" {
		return false
	}
	if appLogin != "" && strings.EqualFold(author, appLogin) {
		return true
	}
	return policy.HiveAuthor != nil && policy.HiveAuthor(author)
}

// Matches the bot-PR policy in check-squash-signoff-attribution.sh: a squash
// remains bot-authored. Unsigned commits are still counted and rejected.
func botSquashAuthor(login string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(login)), "[bot]")
}

// commitHasPRAuthorSignoff mirrors signoff_is_pr_author in
// check-squash-signoff-attribution.sh: a sign-off certifies the PR author
// when it is that account's GitHub noreply, or when GitHub links the commit
// AUTHOR to the PR author and the sign-off is that author's own git email
// (or noreply). The committer is not consulted, so a hive rebase that makes
// the App the committer of the author's own signed commit does not file it
// as the hive's to re-sign (hivecommons/hive#17789).
func commitHasPRAuthorSignoff(commit *gh.RepositoryCommit, prAuthor string) bool {
	msg := commit.GetCommit().GetMessage()
	if messageHasPRAuthorSignoff(msg, prAuthor) {
		return true
	}
	want := normalizeBotLogin(prAuthor)
	if want == "" || normalizeBotLogin(commit.GetAuthor().GetLogin()) != want {
		return false
	}
	authorEmail := strings.ToLower(strings.TrimSpace(commit.GetCommit().GetAuthor().GetEmail()))
	for _, line := range strings.Split(msg, "\n") {
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "signed-off-by:") {
			continue
		}
		if email := signedOffEmail(line); email != "" && email == authorEmail {
			return true
		}
	}
	return false
}

func messageHasPRAuthorSignoff(message, prAuthor string) bool {
	login := strings.ToLower(strings.TrimSpace(prAuthor))
	if login == "" {
		return false
	}
	for _, line := range strings.Split(message, "\n") {
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "signed-off-by:") {
			continue
		}
		email := signedOffEmail(line)
		if githubNoreplyMatchesLogin(email, login) {
			return true
		}
	}
	return false
}

func signedOffEmail(line string) string {
	start := strings.LastIndex(line, "<")
	end := strings.LastIndex(line, ">")
	if start < 0 || end <= start {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(line[start+1 : end]))
}

func githubNoreplyMatchesLogin(email, login string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	login = strings.ToLower(strings.TrimSpace(login))
	const suffix = "@users.noreply.github.com"
	if email == "" || login == "" || !strings.HasSuffix(email, suffix) {
		return false
	}
	local := strings.TrimSuffix(email, suffix)
	if local == login {
		return true
	}
	parts := strings.SplitN(local, "+", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] != login {
		return false
	}
	for _, r := range parts[0] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// dcoState folds the commit counts into the label state. A PR with no
// non-merge commits (nothing to sign) is unknown, not green.
func dcoState(total, unsigned int) stagelabels.DCOState {
	switch {
	case total == 0:
		return stagelabels.DCOUnknown
	case unsigned > 0:
		return stagelabels.DCONo
	}
	return stagelabels.DCOYes
}

// dcoRebaseCommand is the exact fix handed to the author: sign every commit
// on the branch in place and force-push the same branch.
func dcoRebaseCommand(total int) string {
	if total <= 0 {
		total = 1
	}
	return fmt.Sprintf("git rebase --signoff HEAD~%d && git push --force-with-lease", total)
}

// dcoAsk is the review ask rendered in the 072 nudge for a missing sign-off.
func dcoAsk(d stageDetail) string {
	n := d.DCOUnsigned
	plural := "s are"
	if n == 1 {
		plural = " is"
	}
	if n <= 0 {
		return "a commit is missing its `Signed-off-by` trailer (DCO) — run `" + dcoRebaseCommand(d.DCOTotal) + "`"
	}
	which := hiveCommitList(d.DCOUnsignedCommits)
	if which != "" {
		which = " (not signed off: " + which + ")"
	}
	return fmt.Sprintf("%d commit%s missing the `Signed-off-by` trailer (DCO) — run `%s`%s", n, plural, dcoRebaseCommand(d.DCOTotal), which)
}

// signoffResetCommand is the exact fix handed to the author whose commits
// carry a Signed-off-by naming the App: re-author and re-sign them in place
// under the author's own git identity and force-push the same branch.
func signoffResetCommand(total int) string {
	if total <= 1 {
		return "git commit --amend --reset-author -s && git push --force-with-lease"
	}
	return fmt.Sprintf("git rebase --exec 'git commit --amend --no-edit --reset-author -s' HEAD~%d && git push --force-with-lease", total)
}

// hiveCommitListMax caps how many commits a sign-off note names.
const hiveCommitListMax = 10

// hiveCommitList names commits as short SHAs in backticks, or "" for none.
func hiveCommitList(commits []string) string {
	var names []string
	for _, sha := range commits[:min(len(commits), hiveCommitListMax)] {
		names = append(names, "`"+shortSHA(sha)+"`")
	}
	list := strings.Join(names, ", ")
	if more := len(commits) - hiveCommitListMax; more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return list
}

// resignHiveCommitCommand makes the checked-out commit the author's own:
// authored and signed off by them, with a bot's sign-off on it turned into
// credit. A person's sign-off is their own DCO certification and stays.
const resignHiveCommitCommand = `git log -1 --format=%B | sed '/\[bot\]/s/^Signed-off-by:/Co-authored-by:/' | git commit --amend --reset-author -s -F -`

// signoffResignSteps is signoffResetCommand for known commits: it rewrites
// only the hive's, so the rest of the branch keeps its authorship.
func signoffResignSteps(commits []string, total int) string {
	if total <= 1 {
		return "run `" + resignHiveCommitCommand + " && git push --force-with-lease`"
	}
	return fmt.Sprintf("run `git rebase -i %s^`, change `pick` to `edit` for %s, run `%s && git rebase --continue` at each stop, then `git push --force-with-lease`",
		shortSHA(commits[0]), hiveCommitList(commits), resignHiveCommitCommand)
}

// signoffAttributionAsk is the review ask rendered for
// LaneReasonHiveSignoffAttribution: the commits are signed, but as the hive
// App, so a squash merge would misattribute them and the attribution gate
// stays red. Only the branch owner can rewrite them.
func signoffAttributionAsk(d stageDetail) string {
	n := d.DCOSquashUnsafeHive
	if n <= 0 {
		n = 1
	}
	plural, pronoun := "s are", "them"
	if n == 1 {
		plural, pronoun = " is", "it"
	}
	if commits := d.DCOHiveCommits; len(commits) > 0 {
		return fmt.Sprintf("%d commit%s signed off by a hive agent, not by you (%s), so a squash merge would misattribute %s: make %s yours and keep the agent as `Co-authored-by`. Set `git config user.email` to your own address, then %s",
			n, plural, hiveCommitList(commits), pronoun, pronoun, signoffResignSteps(commits, max(d.DCOTotal, n)))
	}
	return fmt.Sprintf("%d commit%s signed off by a hive agent, not by you, so a squash merge would misattribute %s: set `git config user.email` to your own address, then run `%s`",
		n, plural, pronoun, signoffResetCommand(max(d.DCOTotal, n)))
}
