package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/review"
)

// DecisionCarriedOverBaseRefreshMessage is the one INFO line the carry logs
// when a recorded operator decision follows the PR onto a base-refreshed
// head (hivecommons/hive#15649).
const DecisionCarriedOverBaseRefreshMessage = "decision carried over base refresh"

// baseRefreshCacheLimit bounds the per-process (pr, head) memo so a long
// run never grows it without limit; a reset simply re-asks GitHub.
const baseRefreshCacheLimit = 4096

// baseRefreshMergeParents is the parent count of a merge commit.
const baseRefreshMergeParents = 2

// baseRefreshMaxHops bounds how many consecutive hive base refreshes the
// carry walks back through to reach the decided head (hivecommons/hive#15766).
const baseRefreshMaxHops = 5

// baseRefreshCompareFileCap is the most files GitHub lists for a compare,
// however it is paginated; a compare that reaches it may be truncated.
const baseRefreshCompareFileCap = 300

// baseRefreshWebFlowLogin is the committer login GitHub puts on commits it
// creates and signs itself, such as the update-branch merge.
const baseRefreshWebFlowLogin = "web-flow"

// ErrCompareFileCap reports a compare whose file list reached GitHub's
// 300-file cap, so the diff cannot be verified file for file.
var ErrCompareFileCap = errors.New("compare file list reached GitHub's 300-file cap")

// BaseRefreshRepos is the slice of the repositories API the base-refresh
// check reads: one commit lookup and two three-dot compares per new head.
type BaseRefreshRepos interface {
	GetCommit(ctx context.Context, owner, repo, sha string, opts *gh.ListOptions) (*gh.RepositoryCommit, *gh.Response, error)
	CompareCommits(ctx context.Context, owner, repo, base, head string, opts *gh.ListOptions) (*gh.CommitsComparison, *gh.Response, error)
}

// BaseRefreshChecker answers whether a PR's new head is nothing but the
// hive's own refresh of the base branch onto the old head, memoised per
// (repo, pr, newHead, oldHead) because the answer for two fixed SHAs never
// changes and every merge lane asks it on every tick.
type BaseRefreshChecker struct {
	mu    sync.Mutex
	cache map[string]bool
	// hiveCache memoises CheckHiveBaseMerge, the attribution-only answer
	// that may only keep a hold. It is kept apart from cache so a merge
	// that answers true there never reads as a verified refresh here.
	hiveCache map[string]bool
}

// HeadIsBaseRefreshOf reports whether newHead on owner/repo#number is a
// GitHub-verified merge commit created by the App (appBotLogin, see
// CommitIsVerifiedAppMerge) whose parents are oldHead
// and a commit on baseRef, and whose three-dot diff against baseRef is
// file-for-file identical to oldHead's (sameChangedFiles: hunks that only
// moved to other line numbers in a file outside `.github/` still count as
// identical; a compare at GitHub's 300-file cap cannot show any of that and
// is false). That is exactly the head the
// require_current_base gate produces when it merges the base into the
// branch: the PR's content is unchanged, only its base moved. Any other
// head change — a content commit (even one that also merged the base), a
// merge by anyone but the App, a rebase, a diff that differs — is false.
// Lookup failures are false: the caller falls back to asking the person.
// Only a definite answer is memoised: a failed commit or compare read is
// asked again next time instead of standing as "not a refresh" for good.
func (b *BaseRefreshChecker) HeadIsBaseRefreshOf(ctx context.Context, api BaseRefreshRepos, owner, repo string, number int, baseRef, oldHead, newHead, appBotLogin string) bool {
	ok, _ := b.CheckBaseRefresh(ctx, api, owner, repo, number, baseRef, oldHead, newHead, appBotLogin)
	return ok
}

// CheckBaseRefresh is HeadIsBaseRefreshOf that also reports whether the
// answer is definite: false with definite false means a read failed, so the
// caller cannot treat the answer as settled.
func (b *BaseRefreshChecker) CheckBaseRefresh(ctx context.Context, api BaseRefreshRepos, owner, repo string, number int, baseRef, oldHead, newHead, appBotLogin string) (ok, definite bool) {
	oldHead, newHead, baseRef = strings.TrimSpace(oldHead), strings.TrimSpace(newHead), strings.TrimSpace(baseRef)
	if b == nil || api == nil || oldHead == "" || newHead == "" || baseRef == "" || oldHead == newHead || strings.TrimSpace(appBotLogin) == "" {
		return false, true
	}
	if got, seen := b.Known(owner, repo, number, oldHead, newHead); seen {
		return got, true
	}
	ok, definite = headIsBaseRefreshChainOf(ctx, api, owner, repo, baseRef, oldHead, newHead, appBotLogin)
	if !definite {
		return false, false
	}
	b.mu.Lock()
	if b.cache == nil || len(b.cache) >= baseRefreshCacheLimit {
		b.cache = map[string]bool{}
	}
	b.cache[baseRefreshKey(owner, repo, number, oldHead, newHead)] = ok
	b.mu.Unlock()
	return ok, true
}

// CheckHiveBaseMerge reports whether newHead on owner/repo#number is
// nothing but the hive's own merges of baseRef into oldHead, walking back at
// most baseRefreshMaxHops hops the way CheckBaseRefresh does. Each hop must
// have exactly two parents, one of them the previous head and the other the
// compare's merge-base with baseRef (the base commit that was merged in),
// and must be made by the hive: a GitHub-verified App merge
// (CommitIsVerifiedAppMerge), or a commit whose GitHub-linked author is the
// App or a login isHive names (project.ai_author, commitAuthoredByHive).
// That second form is how a hive agent's own `git merge` of the base looks
// once pushed: it commits under the App's noreply address, unsigned
// (crux/gitidentity). Unlike CheckBaseRefresh it does not compare the PR's
// diff: a merge that resolved conflicts, and so changed the PR's hunks,
// still counts. A single-parent commit, a merge of anything but the base,
// or a commit the hive did not author is false.
//
// GitHub derives the author login from the commit email, so this is
// attribution, not proof (hivecommons/hive#16860): anyone can write such a
// commit, and a conflict resolution can carry any change. Use it only where
// a true answer keeps a hold: keeping a person's change request standing on
// the new head. Never use it to carry an approval or a decision onto a
// head: that is CheckBaseRefresh. The two answers are memoised apart, so
// neither ever reads the other's. Only a definite answer is memoised.
func (b *BaseRefreshChecker) CheckHiveBaseMerge(ctx context.Context, api BaseRefreshRepos, owner, repo string, number int, baseRef, oldHead, newHead, appBotLogin string, isHive func(login string) bool) (ok, definite bool) {
	oldHead, newHead, baseRef = strings.TrimSpace(oldHead), strings.TrimSpace(newHead), strings.TrimSpace(baseRef)
	if b == nil || api == nil || oldHead == "" || newHead == "" || baseRef == "" || oldHead == newHead || strings.TrimSpace(appBotLogin) == "" {
		return false, true
	}
	if got, seen := b.KnownHiveBaseMerge(owner, repo, number, oldHead, newHead); seen {
		return got, true
	}
	ok, definite = headIsHiveBaseMergeChainOf(ctx, api, owner, repo, baseRef, oldHead, newHead, appBotLogin, isHive)
	if !definite {
		return false, false
	}
	// The key leaves out the identity (appBotLogin, isHive), as the verified
	// memo leaves out appBotLogin: a change to the App or project.ai_author
	// takes effect at the next restart, or when the memo starts over at
	// baseRefreshCacheLimit.
	b.mu.Lock()
	if b.hiveCache == nil || len(b.hiveCache) >= baseRefreshCacheLimit {
		b.hiveCache = map[string]bool{}
	}
	b.hiveCache[baseRefreshKey(owner, repo, number, oldHead, newHead)] = ok
	b.mu.Unlock()
	return ok, true
}

// KnownHiveBaseMerge is Known for CheckHiveBaseMerge's memo.
func (b *BaseRefreshChecker) KnownHiveBaseMerge(owner, repo string, number int, oldHead, newHead string) (ok, seen bool) {
	if b == nil {
		return false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	ok, seen = b.hiveCache[baseRefreshKey(owner, repo, number, strings.TrimSpace(oldHead), strings.TrimSpace(newHead))]
	return ok, seen
}

// headIsHiveBaseMergeChainOf is headIsBaseRefreshChainOf for
// CheckHiveBaseMerge: the same first-parent walk with the same per-hop
// parent tolerance, each hop checked by mergeIsHiveBaseMergeOf instead.
// definite is false when a commit or compare read failed.
func headIsHiveBaseMergeChainOf(ctx context.Context, api BaseRefreshRepos, owner, repo, baseRef, oldHead, newHead, appBotLogin string, isHive func(login string) bool) (ok, definite bool) {
	ctx = WithRESTCaller(ctx, "hive:decision_base_refresh")
	cur := newHead
	for hop := 0; hop < baseRefreshMaxHops; hop++ {
		commit, _, err := api.GetCommit(ctx, owner, repo, cur, nil)
		if err != nil {
			return false, false
		}
		if commit == nil || len(commit.Parents) != baseRefreshMergeParents {
			return false, true
		}
		first, second := strings.TrimSpace(commit.Parents[0].GetSHA()), strings.TrimSpace(commit.Parents[1].GetSHA())
		prev := first
		if oldHead == first || oldHead == second {
			prev = oldHead
		}
		if prev == "" || prev == cur {
			return false, true
		}
		if merge, sure := mergeIsHiveBaseMergeOf(ctx, api, owner, repo, baseRef, commit, prev, cur, appBotLogin, isHive); !merge {
			return false, sure
		}
		if prev == oldHead {
			return true, true
		}
		cur = prev
	}
	return false, true
}

// mergeIsHiveBaseMergeOf is the single-hop check over an already-fetched
// commit (the merge commit at newHead): the hive made it
// (CommitIsVerifiedAppMerge or commitAuthoredByHive), oldHead is one parent
// and the other parent is the merge-base of baseRef and newHead. The PR's
// diff is not read. The second result is false only when the compare read
// failed.
func mergeIsHiveBaseMergeOf(ctx context.Context, api BaseRefreshRepos, owner, repo, baseRef string, commit *gh.RepositoryCommit, oldHead, newHead, appBotLogin string, isHive func(login string) bool) (bool, bool) {
	if commit == nil || len(commit.Parents) != baseRefreshMergeParents {
		return false, true
	}
	if !CommitIsVerifiedAppMerge(commit, appBotLogin) && !commitAuthoredByHive(commit, appBotLogin, isHive) {
		return false, true
	}
	first, second := strings.TrimSpace(commit.Parents[0].GetSHA()), strings.TrimSpace(commit.Parents[1].GetSHA())
	baseParent := ""
	switch oldHead {
	case first:
		baseParent = second
	case second:
		baseParent = first
	}
	if baseParent == "" || baseParent == oldHead {
		return false, true
	}
	// One page is enough: only the merge-base is read, never the files.
	cmp, _, err := api.CompareCommits(ctx, owner, repo, baseRef, newHead, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return false, false
	}
	if cmp == nil {
		return false, true
	}
	return strings.TrimSpace(cmp.GetMergeBaseCommit().GetSHA()) == baseParent, true
}

// commitAuthoredByHive reports whether GitHub links the commit's author to
// the App (appBotLogin, "[bot]" suffix tolerated) or to a login isHive
// names. Only the author is read here, not the committer: whoever made a
// merge is its author. CheckHiveBaseMerge also accepts a commit
// CommitIsVerifiedAppMerge accepts, which matches the App as the author or
// as the committer of a GitHub-verified commit. Attribution only; see
// CheckHiveBaseMerge.
func commitAuthoredByHive(commit *gh.RepositoryCommit, appBotLogin string, isHive func(login string) bool) bool {
	if commit == nil {
		return false
	}
	login := strings.TrimSpace(commit.GetAuthor().GetLogin())
	if login == "" {
		return false
	}
	if app := normalizeGitHubLogin(appBotLogin); app != "" && normalizeGitHubLogin(login) == app {
		return true
	}
	return isHive != nil && isHive(login)
}

// Known returns the memoised answer for (repo, pr, newHead, oldHead) and
// whether there is one, so callers can skip resolving inputs GitHub would
// otherwise have to be asked for.
func (b *BaseRefreshChecker) Known(owner, repo string, number int, oldHead, newHead string) (ok, seen bool) {
	if b == nil {
		return false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	ok, seen = b.cache[baseRefreshKey(owner, repo, number, strings.TrimSpace(oldHead), strings.TrimSpace(newHead))]
	return ok, seen
}

func baseRefreshKey(owner, repo string, number int, oldHead, newHead string) string {
	return owner + "/" + repo + "#" + strconv.Itoa(number) + "@" + newHead + "<-" + oldHead
}

// headIsBaseRefreshChainOf walks back from newHead along the first-parent
// chain for at most baseRefreshMaxHops hops. Each commit is fetched exactly
// once and must itself be a hive base refresh of its first parent
// (App-authored merge, base parent on the base branch, diff unchanged); the
// walk succeeds when a hop's non-base parent is oldHead. Each hop allows
// oldHead in either parent position (per-hop tolerance). definite is false
// when a commit or compare read failed.
func headIsBaseRefreshChainOf(ctx context.Context, api BaseRefreshRepos, owner, repo, baseRef, oldHead, newHead, appBotLogin string) (ok, definite bool) {
	ctx = WithRESTCaller(ctx, "hive:decision_base_refresh")
	cur := newHead
	for hop := 0; hop < baseRefreshMaxHops; hop++ {
		commit, _, err := api.GetCommit(ctx, owner, repo, cur, nil)
		if err != nil {
			return false, false
		}
		if commit == nil || len(commit.Parents) != baseRefreshMergeParents {
			return false, true
		}
		first, second := strings.TrimSpace(commit.Parents[0].GetSHA()), strings.TrimSpace(commit.Parents[1].GetSHA())
		prev := first
		if oldHead == first || oldHead == second {
			prev = oldHead
		}
		if prev == "" || prev == cur {
			return false, true
		}
		if refresh, sure := mergeIsBaseRefreshOf(ctx, api, owner, repo, baseRef, commit, prev, cur, appBotLogin); !refresh {
			return false, sure
		}
		if prev == oldHead {
			return true, true
		}
		cur = prev
	}
	return false, true
}

// mergeIsBaseRefreshOf is the single-hop check over an already-fetched
// commit (the merge commit at newHead): authored by the App, oldHead is one
// parent and the other parent is the merge-base with baseRef, and the
// three-dot diff against baseRef is unchanged from oldHead's.
//
// The second result reports whether a false answer is definite: a compare
// read that failed (other than GitHub's 300-file cap, a standing verdict) is
// not.
func mergeIsBaseRefreshOf(ctx context.Context, api BaseRefreshRepos, owner, repo, baseRef string, commit *gh.RepositoryCommit, oldHead, newHead, appBotLogin string) (bool, bool) {
	if commit == nil || len(commit.Parents) != baseRefreshMergeParents {
		return false, true
	}
	if !CommitIsVerifiedAppMerge(commit, appBotLogin) {
		return false, true
	}
	first, second := strings.TrimSpace(commit.Parents[0].GetSHA()), strings.TrimSpace(commit.Parents[1].GetSHA())
	baseParent := ""
	switch oldHead {
	case first:
		baseParent = second
	case second:
		baseParent = first
	}
	if baseParent == "" || baseParent == oldHead {
		return false, true
	}
	newCmp, newFiles, err := compareAllFiles(ctx, api, owner, repo, baseRef, newHead)
	if err != nil {
		return false, errors.Is(err, ErrCompareFileCap)
	}
	if newCmp == nil {
		return false, true
	}
	// The merge-base of the base branch and the new head is the base commit
	// that was merged in: that is what makes the other parent "a commit on
	// the base branch" rather than anything someone pushed.
	if strings.TrimSpace(newCmp.GetMergeBaseCommit().GetSHA()) != baseParent {
		return false, true
	}
	_, oldFiles, err := compareAllFiles(ctx, api, owner, repo, baseRef, oldHead)
	if err != nil {
		return false, errors.Is(err, ErrCompareFileCap)
	}
	return sameChangedFiles(oldFiles, newFiles), true
}

// BaseMergeParent reports the PR-side parent of commit (the commit at
// newHead) when it is a merge of baseRef into that parent which leaves the
// PR's three-dot diff against baseRef unchanged, whoever made the merge:
// the other parent is the merge-base with baseRef, and the changed files
// match file for file. It is mergeIsBaseRefreshOf without the App-author
// rule, for questions about content rather than about who pushed: GitHub
// moves a person's approving review onto such a merge (projectbluefin/utah#1078:
// a review submitted 2026-11-04 01:17Z is reported on a merge made
// 2026-11-05 19:50Z). Lookup failures are false.
func BaseMergeParent(ctx context.Context, api BaseRefreshRepos, owner, repo, baseRef string, commit *gh.RepositoryCommit, newHead string) (string, bool) {
	baseRef, newHead = strings.TrimSpace(baseRef), strings.TrimSpace(newHead)
	if api == nil || commit == nil || len(commit.Parents) != baseRefreshMergeParents || baseRef == "" || newHead == "" {
		return "", false
	}
	first, second := strings.TrimSpace(commit.Parents[0].GetSHA()), strings.TrimSpace(commit.Parents[1].GetSHA())
	newCmp, newFiles, err := compareAllFiles(ctx, api, owner, repo, baseRef, newHead)
	if err != nil || newCmp == nil {
		return "", false
	}
	prev := ""
	switch strings.TrimSpace(newCmp.GetMergeBaseCommit().GetSHA()) {
	case second:
		prev = first
	case first:
		prev = second
	}
	if prev == "" || prev == newHead {
		return "", false
	}
	_, oldFiles, err := compareAllFiles(ctx, api, owner, repo, baseRef, prev)
	if err != nil || !sameChangedFiles(oldFiles, newFiles) {
		return "", false
	}
	return prev, true
}

// compareAllFiles walks every page of the three-dot compare base...head.
// A file list at GitHub's cap is ErrCompareFileCap: past it GitHub drops
// files silently, so the two diffs could differ in what it left out.
func compareAllFiles(ctx context.Context, api BaseRefreshRepos, owner, repo, base, head string) (*gh.CommitsComparison, []*gh.CommitFile, error) {
	opts := &gh.ListOptions{PerPage: 100}
	var first *gh.CommitsComparison
	var files []*gh.CommitFile
	for {
		cmp, resp, err := api.CompareCommits(ctx, owner, repo, base, head, opts)
		if err != nil {
			return nil, nil, err
		}
		if first == nil {
			first = cmp
		}
		if cmp != nil {
			files = append(files, cmp.Files...)
		}
		if len(files) >= baseRefreshCompareFileCap {
			return nil, nil, fmt.Errorf("compare %s...%s: %w", base, head, ErrCompareFileCap)
		}
		if resp == nil || resp.NextPage == 0 {
			return first, files, nil
		}
		opts.Page = resp.NextPage
	}
}

// sameChangedFiles reports whether two three-dot diffs touch the same files
// the same way: name, status, rename source, resulting blob, line counts
// and — when GitHub returned it for both — the patch text itself.
//
// One difference in the resulting blob is tolerated (sameHunksAtShiftedLines):
// the base branch also edited a file the PR modifies, somewhere the PR's
// hunks do not reach, so every hunk is byte-for-byte the same — context
// lines, added and removed lines, hunk lengths — and only its line numbers
// moved. That is still exactly the change the person approved
// (projectbluefin/utah-packages#924: main edited a doc the PR also edits, 15
// lines above the PR's hunks). A file under `.github/` never gets that
// tolerance: a workflow or action file must read exactly as approved,
// because a base edit elsewhere in it (its triggers, its permissions) can
// change what the approved lines do.
func sameChangedFiles(a, b []*gh.CommitFile) bool {
	if len(a) != len(b) {
		return false
	}
	byName := func(files []*gh.CommitFile) []*gh.CommitFile {
		out := make([]*gh.CommitFile, 0, len(files))
		for _, f := range files {
			if f != nil {
				out = append(out, f)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].GetFilename() < out[j].GetFilename() })
		return out
	}
	a, b = byName(a), byName(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.GetFilename() != y.GetFilename() || x.GetStatus() != y.GetStatus() || x.GetPreviousFilename() != y.GetPreviousFilename() {
			return false
		}
		if x.GetAdditions() != y.GetAdditions() || x.GetDeletions() != y.GetDeletions() || x.GetChanges() != y.GetChanges() {
			return false
		}
		if x.GetSHA() != y.GetSHA() {
			if !sameHunksAtShiftedLines(x, y) {
				return false
			}
			continue
		}
		if x.Patch != nil && y.Patch != nil && x.GetPatch() != y.GetPatch() {
			return false
		}
	}
	return true
}

// baseDriftHunkHeaderRE reads a unified-diff hunk header: the two start
// lines, the two optional lengths, and the trailing section heading.
var baseDriftHunkHeaderRE = regexp.MustCompile(`^@@ -\d+(,\d+)? \+\d+(,\d+)? @@(.*)$`)

// sameHunksAtShiftedLines reports whether two entries for the same file,
// whose resulting blobs differ, carry the same hunks moved to other line
// numbers: both are plain modifications of a path outside any `.github/`
// directory, GitHub returned a patch for both, and the patches are equal
// once each hunk header's two start lines are dropped (hunk lengths and
// section headings still have to match). Anything else — a missing or
// empty patch, a header that does not parse, a rename, a `.github/` path —
// is false.
func sameHunksAtShiftedLines(x, y *gh.CommitFile) bool {
	if !strings.EqualFold(x.GetStatus(), "modified") || !strings.EqualFold(y.GetStatus(), "modified") {
		return false
	}
	for _, name := range []string{x.GetFilename(), x.GetPreviousFilename(), y.GetFilename(), y.GetPreviousFilename()} {
		if underDotGitHub(name) {
			return false
		}
	}
	if x.Patch == nil || y.Patch == nil || x.GetPatch() == "" || y.GetPatch() == "" {
		return false
	}
	px, okx := patchWithoutHunkStarts(x.GetPatch())
	py, oky := patchWithoutHunkStarts(y.GetPatch())
	return okx && oky && px == py
}

// underDotGitHub reports a path inside a `.github/` directory at any depth.
func underDotGitHub(name string) bool {
	name = strings.TrimSpace(name)
	return strings.HasPrefix(name, ".github/") || strings.Contains(name, "/.github/")
}

// patchWithoutHunkStarts rewrites each hunk header of a unified-diff patch
// to keep only its lengths and section heading ("@@ -,3 +,5 @@ heading"),
// so two patches of the same hunks at different line numbers read the same.
// false when a header does not parse or there is no hunk at all.
func patchWithoutHunkStarts(patch string) (string, bool) {
	lines := strings.Split(patch, "\n")
	hunks := 0
	for i, line := range lines {
		if !strings.HasPrefix(line, "@@") {
			continue
		}
		m := baseDriftHunkHeaderRE.FindStringSubmatch(line)
		if m == nil {
			return "", false
		}
		oldLen, newLen := strings.TrimPrefix(m[1], ","), strings.TrimPrefix(m[2], ",")
		if oldLen == "" {
			oldLen = "1"
		}
		if newLen == "" {
			newLen = "1"
		}
		lines[i] = "@@ -," + oldLen + " +," + newLen + " @@" + m[3]
		hunks++
	}
	if hunks == 0 {
		return "", false
	}
	return strings.Join(lines, "\n"), true
}

// CommitByGitHubLogin reports whether the commit's GitHub-attributed author
// or committer is login ([bot] suffix tolerated, case-insensitive). GitHub
// resolves those logins from the git author and committer emails, so on its
// own this is attribution, not proof: anyone can author a commit as the
// App's noreply address. Use CommitIsVerifiedAppMerge to trust a commit.
func CommitByGitHubLogin(commit *gh.RepositoryCommit, login string) bool {
	want := normalizeGitHubLogin(login)
	if commit == nil || want == "" {
		return false
	}
	return normalizeGitHubLogin(commit.GetAuthor().GetLogin()) == want || normalizeGitHubLogin(commit.GetCommitter().GetLogin()) == want
}

// CommitIsVerifiedAppMerge reports whether GitHub itself created the commit
// for login, as it does for the App's update-branch merge: the signature is
// one GitHub verified, the committer is web-flow (GitHub-created and
// GitHub-signed, so GitHub set the author) or login itself, and the commit
// is attributed to login. A signature binds the committer only, so a
// verified commit committed by anyone else proves nothing about an author
// login derived from a forgeable email (hivecommons/hive#16860).
func CommitIsVerifiedAppMerge(commit *gh.RepositoryCommit, login string) bool {
	if commit == nil || !commit.GetCommit().GetVerification().GetVerified() || !CommitByGitHubLogin(commit, login) {
		return false
	}
	committer := normalizeGitHubLogin(commit.GetCommitter().GetLogin())
	return committer == baseRefreshWebFlowLogin || committer == normalizeGitHubLogin(login)
}

func normalizeGitHubLogin(login string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(login)), "[bot]")
}

// DecisionCarrier moves a person's recorded decision on a hive-authored PR
// forward when the hive itself changed the head by refreshing the base
// (hivecommons/hive#15649). The decision ledger is head-scoped on purpose —
// a new head is a new tree nobody has approved — but a require_current_base
// merge of the base branch by the App leaves the PR's diff exactly as the
// person saw it, so their approve / instruction still answers the reviewer's
// question and the hold guard's "who approved this head" alike. Anything
// else that moved the head keeps the ledger as it was.
type DecisionCarrier struct {
	Store       review.HumanChangeRequestStore
	API         BaseRefreshRepos
	AppBotLogin string
	Logger      *slog.Logger
	Checker     *BaseRefreshChecker
	// ResolveBase returns the PR's base branch when the caller does not
	// know it; it is consulted only once a carry candidate exists.
	ResolveBase func(ctx context.Context, owner, repo string, number int) (string, error)
}

// Carry returns the decision standing on head, carrying the PR's newest
// decision forward first when head is a pure base refresh of the head it
// was recorded on. baseRef may be "" when unknown. The carried record keeps
// its source, actor, body and kind — so the lanes read it exactly as the
// original — and names the original head in CarriedFromHead. One INFO line
// is logged per carry; later lookups find the record and ask nothing.
func (d *DecisionCarrier) Carry(ctx context.Context, owner, repo string, number int, baseRef, head string) (review.HumanChangeRequest, bool) {
	head = strings.TrimSpace(head)
	if d == nil || d.Store == nil || head == "" {
		return review.HumanChangeRequest{}, false
	}
	fullRepo := owner + "/" + repo
	if req, ok := d.Store.For(fullRepo, number, head); ok {
		return req, true
	}
	newest, ok := d.Store.(review.HumanChangeRequestNewestStore)
	if !ok || d.API == nil {
		return review.HumanChangeRequest{}, false
	}
	prev, found := newest.Newest(fullRepo, number)
	if !found || prev.HeadSHA == head || !prev.CarriesOverBaseRefresh() {
		return review.HumanChangeRequest{}, false
	}
	checker := d.Checker
	if checker == nil {
		checker = &BaseRefreshChecker{}
	}
	if refresh, seen := checker.Known(owner, repo, number, prev.HeadSHA, head); seen && !refresh {
		return review.HumanChangeRequest{}, false
	} else if !seen {
		if baseRef = strings.TrimSpace(baseRef); baseRef == "" && d.ResolveBase != nil {
			ref, err := d.ResolveBase(ctx, owner, repo, number)
			if err != nil {
				return review.HumanChangeRequest{}, false
			}
			baseRef = strings.TrimSpace(ref)
		}
		if !checker.HeadIsBaseRefreshOf(ctx, d.API, owner, repo, number, baseRef, prev.HeadSHA, head, d.AppBotLogin) {
			return review.HumanChangeRequest{}, false
		}
	}
	carried := prev
	carried.HeadSHA = head
	carried.CarriedFromHead = prev.HeadSHA
	if from := strings.TrimSpace(prev.CarriedFromHead); from != "" {
		// A record already carried keeps naming the head the person
		// decided on, so a second refresh does not lose it
		// (hivecommons/hive#23353).
		carried.CarriedFromHead = from
	}
	if err := d.Store.Record(carried); err != nil {
		if d.Logger != nil {
			d.Logger.Warn("decision could not be carried over base refresh", "repo", fullRepo, "pr", number, "from_head", prev.HeadSHA, "head", head, "error", err)
		}
		return review.HumanChangeRequest{}, false
	}
	if d.Logger != nil {
		d.Logger.Info(DecisionCarriedOverBaseRefreshMessage, "repo", fullRepo, "pr", number, "from_head", prev.HeadSHA, "head", head, "by", prev.Actor, "kind", prev.Directive(), "source", prev.Source)
	}
	return carried, true
}

// decisionCarrier is the Client's carrier over its own REST client and the
// process-wide decision ledger.
func (c *Client) decisionCarrier(store review.HumanChangeRequestStore) *DecisionCarrier {
	if c == nil || c.client == nil {
		return nil
	}
	c.baseRefreshOnce.Do(func() { c.baseRefresh = &BaseRefreshChecker{} })
	return &DecisionCarrier{
		Store: store, API: c.client.Repositories, AppBotLogin: c.AppBotLogin(), Logger: c.logger, Checker: c.baseRefresh,
		ResolveBase: func(ctx context.Context, owner, repo string, number int) (string, error) {
			pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:decision_base_refresh"), owner, repo, number)
			if err != nil {
				return "", err
			}
			return pr.GetBase().GetRef(), nil
		},
	}
}

// RecordedDecisionFor returns the decision in store standing on head of
// repo#number, after carrying the PR's newest decision over the hive's own
// base refresh when that is all that moved the head (see DecisionCarrier).
func (c *Client) RecordedDecisionFor(ctx context.Context, store review.HumanChangeRequestStore, repo string, number int, head string) (review.HumanChangeRequest, bool) {
	if store == nil {
		return review.HumanChangeRequest{}, false
	}
	carrier := c.decisionCarrier(store)
	if carrier == nil {
		return store.For(repo, number, strings.TrimSpace(head))
	}
	owner, name := c.splitRepo(repo)
	return carrier.Carry(ctx, owner, name, number, "", head)
}
