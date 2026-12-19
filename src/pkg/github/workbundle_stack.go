package github

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Inbound consolidation: the consolidator's recognition beyond the body
// lines (hivecommons/hive#22620).
//
// The consolidator has two halves. The outbound half (the scheduler's
// workbundle.go, hivecommons/hive#22364) groups correlated issues the hive
// itself decomposed into ONE work package at dispatch time, so one claim
// and one PR carry a whole family. The inbound half is the same
// recognition for consolidation a REPOSITORY MAINTAINER created: a stack
// PR whose head carries several open constituent PRs, so the family goes
// through the merge queue together while main is red or runner capacity is
// short. stacked_prs.go landed the first recognition - the `Carries: #N` /
// `Stack: #N` body lines, the trust rule a declaration must pass, and the
// "carried" work bucket the enumeration sidelines a constituent into.
//
// This file extends that recognition past the body lines, because a
// maintainer assembling a stack by merging constituent branches writes no
// convention at all:
//
//   - SHA containment (primary, needs no convention): the stack PR's head
//     contains the constituent's head SHA. Read once per stack head through
//     the compare API over the repository's default branch, cached, and
//     bounded per sweep - detection is read-only GitHub traffic.
//   - DependsOn reversed (depends_on.go): a stack PR's own `Depends-on:`
//     names the PRs below it, so each same-repo open PR it lists is a
//     constituent. The existing parsing held those PRs; reversed, the
//     stack carries them.
//
// Both signals pass the SAME trust rule the body lines do (stackMayCarry:
// a trusted stack, or a stack carrying its own author's PRs), a carry the
// body lines declare always wins over one only containment found, and the
// extended index is remembered per repository so StackCarriedIn - the one
// predicate the runner-shutdown CI re-run reads (ci_shutdown_rerun.go,
// hivecommons/hive#22622) - answers between enumerations. A closed or
// merged stack carries nothing either way: on the next enumeration every
// constituent returns to its normal handling by itself.

// CarriedVia* name the signal that recognized one carry beyond the body
// lines; a carry the body lines declared carries no Via (it is
// stacked_prs.go's, not this layer's).
const (
	// CarriedViaContainment: the stack PR's head contains the constituent's
	// head SHA (compare API). Primary signal, needs no convention.
	CarriedViaContainment = "sha-containment"
)

// StackConsolidation names the open stack PR that carries one constituent.
type StackConsolidation struct {
	// Stack is the carrying PR's number in the same repository.
	Stack int
	// Via is the CarriedVia* signal that recognized the carry beyond the
	// body lines ("" for a carry the body lines declared).
	Via string
}

// StackConsolidationIndex is one repository's remembered recognition: for
// each carried constituent, the stack PR that carries it and the signal
// that recognized it. The zero value carries nothing and is safe to query.
type StackConsolidationIndex struct {
	carried map[int]int
	via     map[int]string
}

// CarriedBy reports the stack consolidation carrying repo PR number, if any.
func (i StackConsolidationIndex) CarriedBy(number int) (StackConsolidation, bool) {
	if number <= 0 {
		return StackConsolidation{}, false
	}
	stack, ok := i.carried[number]
	if !ok {
		return StackConsolidation{}, false
	}
	return StackConsolidation{Stack: stack, Via: i.via[number]}, true
}

// Len is how many constituents the index recognizes.
func (i StackConsolidationIndex) Len() int { return len(i.carried) }

// extendStackCarriedIndex adds the carries no body line declares to the
// index the stacked-PR detection built (detectStackedPRs): SHA containment and the DependsOn
// reverse direction, both under the stackMayCarry trust rule, with the
// body lines' declarations always winning. It remembers the combined index
// for StackCarriedIn and returns it for the enumeration's bucketing, so
// the "Carried in #N" sideline, the webhook re-read's kept placement and
// the runner-shutdown re-run all read ONE recognition. All GitHub traffic
// it generates is read-only (compare calls), bounded per sweep and cached
// per stack head.
func (c *Client) extendStackCarriedIndex(ctx context.Context, owner, repoName, repo string, allPRs []*gh.PullRequest, carried map[int]int) map[int]int {
	if c == nil {
		return carried
	}
	if !c.stackCarriedRecognitionEnabled() || len(allPRs) == 0 {
		c.rememberStackConsolidations(repo, carried, nil)
		return carried
	}
	via := map[int]string{}
	c.stackContainmentCarriers(ctx, owner, repoName, repo, allPRs, carried, via)
	c.rememberStackConsolidations(repo, carried, via)
	return carried
}

// stackCarriedPR is the slice of an open PR the extension reads.
type stackCarriedPR struct {
	number    int
	author    string
	trusted   bool
	headSHA   string
	updatedAt time.Time
	depends   []int
	// stackedOn is the same-repo PRs this PR's prose says it lands after
	// ("Stacked on #N", ...). Like depends it vetoes an inferred
	// containment carry, but it never overrides a declared one (the
	// `carried` map this layer receives already holds those).
	stackedOn []int
	// supersedes is the PRs this PR's body declares it supersedes
	// (`Supersedes #N`): an adoption copy is never carried by its original,
	// whose head comes to contain the copy's once it moves on
	// (hivecommons/hive#23328).
	supersedes []int
}

// stackCarriedOpenPRs reads the open, non-draft PRs the extension may see
// as stacks or constituents, with each candidate's trust already resolved
// (a PR that neither declares nor contains anything costs one map entry).
func stackCarriedOpenPRs(c *Client, prs []*gh.PullRequest, repo string) (bodies []stackCarriedPR, byNumber map[int]stackCarriedPR) {
	byNumber = map[int]stackCarriedPR{}
	for _, pr := range prs {
		if pr == nil || pr.GetNumber() <= 0 || pr.GetDraft() {
			continue
		}
		if state := pr.GetState(); state != "" && !strings.EqualFold(state, "open") {
			continue
		}
		body := stackCarriedPR{
			number:    pr.GetNumber(),
			author:    strings.TrimSpace(safeGetLogin(pr.GetUser())),
			trusted:   c.stackPRTrusted(pr),
			headSHA:   prHeadSHA(pr),
			updatedAt: pr.GetUpdatedAt().Time,
		}
		for _, dep := range ParseDependsOn(pr.GetBody(), repo) {
			if sameRepoName(dep.Repo, repo) {
				body.depends = append(body.depends, dep.Number)
			}
		}
		body.stackedOn = ParseStackedOn(pr.GetBody())
		body.supersedes = SupersedesDeclared(pr.GetBody())
		bodies = append(bodies, body)
		byNumber[body.number] = body
	}
	return bodies, byNumber
}

// stackContainmentCarriers adds SHA-containment carries: for each open
// non-draft PR with a same-repo head (a fork's head commits are not
// reliably comparable from the base repository), the commits its head
// carries over the repository's default branch are read once (cached per
// stack head) and every open PR whose head SHA is among them is carried,
// under the same trust rule. The compare calls are bounded per sweep; a
// stack whose head is not yet compared waits for the next enumeration, so
// recognition completes over a few passes without ever spiking the API
// budget.
func (c *Client) stackContainmentCarriers(ctx context.Context, owner, repoName, repo string, allPRs []*gh.PullRequest, carried map[int]int, via map[int]string) {
	bodies, byNumber := stackCarriedOpenPRs(c, allPRs, repo)
	candidates := make([]stackCarriedPR, 0, len(bodies))
	for _, body := range bodies {
		if _, _, fromFork := prHeadOrigin(prByNumber(allPRs, body.number)); fromFork {
			continue
		}
		if body.headSHA == "" {
			continue
		}
		candidates = append(candidates, body)
	}
	// Recently pushed PRs first: a fresh stack is the likeliest carrier and
	// the enumeration is its first chance to be seen.
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].updatedAt.After(candidates[j].updatedAt)
	})
	// landsAfter is every PR each candidate declares it must land after,
	// transitively through both Depends-on and stacked-on. It is the same
	// closure classifyStackedPRs builds, so the containment extension does
	// not resurrect a carry the classifier's head-containment signal vetoed.
	landsAfter := make(map[int]map[int]bool, len(candidates))
	for _, s := range candidates {
		landsAfter[s.number] = stackLandsAfter(byNumber, s)
	}
	// Carriers each containment-discovered constituent may name, gathered
	// before choosing so a chain names the topmost stack.
	found := map[int][]int{}
	budget := stackContainmentChecksPerSweep
	for _, s := range candidates {
		shas, cached := lookupStackContainment(repo, s.headSHA)
		if !cached {
			if budget <= 0 {
				continue
			}
			var err error
			shas, err = c.fetchStackContainmentCommits(ctx, owner, repoName, repo, s.headSHA)
			if err != nil {
				if c.logger != nil {
					c.logger.Warn("stack-carried recognition: could not read the stack head's commits; retrying next sweep",
						"repo", repo, "pr", s.number, "error", err)
				}
				budget--
				continue
			}
			budget--
			storeStackContainment(repo, s.headSHA, shas)
		}
		for _, p := range bodies {
			if p.number == s.number || p.headSHA == "" || !shas[p.headSHA] {
				continue
			}
			// A declared Depends-on or stacked-on vetoes the carry,
			// transitively: the dependent lands after p, so sidelining p
			// behind s deadlocks both (hivecommons/hive#22615, #22841). The
			// classifier builds the same landsAfter closure for the
			// head-containment signal; this layer must agree with it, or
			// #483 ends up carried in #516 through #487.
			if landsAfter[s.number][p.number] {
				continue
			}
			// p supersedes s (an adoption copy of the original s): the
			// original is not going to land, so it never carries the copy
			// that replaces it (hivecommons/hive#23328).
			if slices.Contains(p.supersedes, s.number) {
				continue
			}
			if !stackMayCarry(stackBody{Number: s.number, Author: s.author, Trusted: s.trusted},
				stackBody{Number: p.number, Author: p.author}) {
				continue
			}
			found[p.number] = append(found[p.number], s.number)
		}
	}
	for constituent, carriers := range found {
		if _, already := carried[constituent]; already {
			// A declared carry (body line or Depends-on) always wins over
			// one only containment found.
			continue
		}
		// Prefer a carrier that is not itself carried - the topmost stack,
		// the one that actually goes through the merge queue - then the
		// lowest number, the same stability rule carriedIndex uses.
		sort.SliceStable(carriers, func(i, j int) bool {
			ci, cj := carried[carriers[i]] != 0, carried[carriers[j]] != 0
			if ci != cj {
				return cj
			}
			return carriers[i] < carriers[j]
		})
		carried[constituent] = carriers[0]
		via[constituent] = CarriedViaContainment
	}
}

// stackLandsAfter returns every PR s declares it must land after, through
// either a Depends-on hold or stacked-on prose, transitively along the
// declared chain. The walk follows declarations only for PRs open in this
// repository; an unknown target is still a veto for the direct relation but
// has no chain of its own to follow.
func stackLandsAfter(byNumber map[int]stackCarriedPR, s stackCarriedPR) map[int]bool {
	all := map[int]bool{}
	queue := make([]int, 0, len(s.depends)+len(s.stackedOn))
	queue = append(queue, s.depends...)
	queue = append(queue, s.stackedOn...)
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if all[n] || n == s.number {
			continue
		}
		all[n] = true
		if c, ok := byNumber[n]; ok {
			queue = append(queue, c.depends...)
			queue = append(queue, c.stackedOn...)
		}
	}
	return all
}

// prByNumber finds a PR in the enumeration's raw list; nil when absent.
func prByNumber(prs []*gh.PullRequest, number int) *gh.PullRequest {
	for _, pr := range prs {
		if pr != nil && pr.GetNumber() == number {
			return pr
		}
	}
	return nil
}

// fetchStackContainmentCommits reads the commits headSHA carries over the
// repository's default branch: the compare base every open PR's work sits
// on, so a constituent's head SHA appears in the list exactly when the
// stack's head contains it. Paginated and bounded; a compare that fails
// costs one call, not a walk.
func (c *Client) fetchStackContainmentCommits(ctx context.Context, owner, repoName, repo, headSHA string) (map[string]bool, error) {
	base, err := c.DefaultBranch(ctx, owner, repoName)
	if err != nil {
		return nil, fmt.Errorf("resolving the default branch for stack-carried recognition in %s: %w", repo, err)
	}
	shas := make(map[string]bool)
	opts := &gh.ListOptions{PerPage: stackContainmentCommitsPerPage}
	for page := 0; page < stackContainmentMaxCommitPages; page++ {
		cmp, resp, err := c.client.Repositories.CompareCommits(WithRESTCaller(ctx, "hive:stack_carried_containment"), owner, repoName, base, headSHA, opts)
		if err != nil {
			if isNoCommonAncestorCompareError(err) {
				// GitHub answers 404 "No common ancestor between
				// <base> and <head>" when the two histories share no
				// ancestor (e.g. a PR head on unrelated history to
				// the default branch). That verdict is immutable for
				// this (base, headSHA) pair - both sides are fixed
				// SHAs/branch tips read this sweep - so it is not a
				// transient failure to warn about and retry every
				// sweep (hivecommons/hive#23498: 113 warnings in
				// 10m for one orphan head). Return the empty set as
				// a successful read: the caller caches it keyed by
				// headSHA for the containment TTL, so recognition
				// simply finds no carries over the default branch
				// and re-reads only after expiry or a new head.
				// Body-line and Depends-on recognition are
				// unaffected; only this containment signal rests.
				return map[string]bool{}, nil
			}
			return nil, fmt.Errorf("comparing %s %s...%s for stack-carried recognition: %w", repo, base, headSHA, err)
		}
		if cmp != nil {
			for _, commit := range cmp.Commits {
				if commit != nil && commit.GetSHA() != "" {
					shas[commit.GetSHA()] = true
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return shas, nil
}

// isNoCommonAncestorCompareError reports whether err is GitHub's 404
// "No common ancestor between <base> and <head>" compare verdict. Only
// that exact verdict is permanent for a (base, head) pair; any other 404
// (missing repository, unknown ref) and every non-404 failure stay on
// the warn-and-retry path in stackContainmentCarriers.
func isNoCommonAncestorCompareError(err error) bool {
	if err == nil {
		return false
	}
	var ghErr *gh.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusNotFound &&
		strings.Contains(strings.ToLower(ghErr.Message), "no common ancestor") {
		return true
	}
	// Fall back to the rendered text for wrapped or untyped errors whose
	// Error() still carries both markers; a typed 404 with a different
	// message must not slip through here, so this only adds evidence.
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "404") && strings.Contains(text, "no common ancestor")
}

// Detection traffic bounds and cache lifetimes. All named constants: the
// recognition must stay cheap enough that a repository with dozens of open
// PRs never spends more than a handful of read calls per enumeration.
const (
	// stackContainmentChecksPerSweep bounds the compare calls one
	// repository enumeration spends on SHA containment. Cached heads are
	// free, so recognition of a large stack family completes over a few
	// sweeps instead of one expensive pass.
	stackContainmentChecksPerSweep = 8
	// stackContainmentCommitsPerPage is the compare endpoint's page size:
	// GitHub caps it at 250.
	stackContainmentCommitsPerPage = 250
	// stackContainmentMaxCommitPages bounds the commit pages read for one
	// stack head; beyond it, a stack so large its carriers cannot be listed
	// in two pages waits for its body convention instead.
	stackContainmentMaxCommitPages = 2
	// stackContainmentCacheTTL is how long a resolved stack-head commit set
	// is reused. The set is keyed by the stack's head SHA, so a moved head
	// is a new key; the TTL only evicts entries for stacks that closed or
	// went quiet.
	stackContainmentCacheTTL = 30 * time.Minute
	// stackContainmentCacheMaxEntries bounds the cache; the oldest entry is
	// evicted first. Far above any governed repository's open PR count.
	stackContainmentCacheMaxEntries = 512
)

// stackContainmentEntry is one cached stack-head commit set.
type stackContainmentEntry struct {
	shas      map[string]bool
	fetchedAt time.Time
}

var (
	stackContainmentMu     sync.Mutex
	stackContainmentShared = map[string]stackContainmentEntry{}
)

// stackContainmentKey is the cache key: the stack's head SHA is part of it,
// so a stack that pushes a new head is re-read, not served stale.
func stackContainmentKey(repo, headSHA string) string {
	return strings.ToLower(repo) + "@" + headSHA
}

func lookupStackContainment(repo, headSHA string) (map[string]bool, bool) {
	if headSHA == "" {
		return nil, false
	}
	stackContainmentMu.Lock()
	defer stackContainmentMu.Unlock()
	entry, ok := stackContainmentShared[stackContainmentKey(repo, headSHA)]
	if !ok || time.Since(entry.fetchedAt) >= stackContainmentCacheTTL {
		return nil, false
	}
	return entry.shas, true
}

func storeStackContainment(repo, headSHA string, shas map[string]bool) {
	if headSHA == "" {
		return
	}
	stackContainmentMu.Lock()
	defer stackContainmentMu.Unlock()
	key := stackContainmentKey(repo, headSHA)
	stackContainmentShared[key] = stackContainmentEntry{shas: shas, fetchedAt: time.Now()}
	if len(stackContainmentShared) <= stackContainmentCacheMaxEntries {
		return
	}
	// Drop expired entries first, then the oldest, so the bound holds
	// without churn on a working set that fits.
	for k, entry := range stackContainmentShared {
		if time.Since(entry.fetchedAt) >= stackContainmentCacheTTL {
			delete(stackContainmentShared, k)
		}
	}
	for len(stackContainmentShared) > stackContainmentCacheMaxEntries {
		oldestKey := ""
		var oldest time.Time
		for k, entry := range stackContainmentShared {
			if oldestKey == "" || entry.fetchedAt.Before(oldest) {
				oldestKey, oldest = k, entry.fetchedAt
			}
		}
		delete(stackContainmentShared, oldestKey)
	}
}

// resetStackContainmentCacheForTest empties the shared containment cache.
func resetStackContainmentCacheForTest() {
	stackContainmentMu.Lock()
	defer stackContainmentMu.Unlock()
	stackContainmentShared = map[string]stackContainmentEntry{}
}

// rememberStackConsolidations records the newest recognition for one
// repository: the combined carried index (body lines, Depends-on reversed,
// SHA containment) and the Via of each carry this layer added. The
// runner-shutdown CI re-run (ci_shutdown_rerun.go) queries it between
// enumerations through StackCarriedIn.
func (c *Client) rememberStackConsolidations(repo string, carried map[int]int, via map[int]string) {
	if c == nil {
		return
	}
	next := StackConsolidationIndex{}
	if len(carried) > 0 {
		next = StackConsolidationIndex{carried: maps.Clone(carried), via: maps.Clone(via)}
	}
	// The index swap and its audit rows happen under stackRecordMu, so the
	// rows follow the order the index was committed in.
	c.stackRecordMu.Lock()
	defer c.stackRecordMu.Unlock()
	c.stackConsolidationsMu.Lock()
	if c.stackConsolidations == nil {
		c.stackConsolidations = map[string]StackConsolidationIndex{}
	}
	key := strings.ToLower(repo)
	prev := c.stackConsolidations[key]
	c.stackConsolidations[key] = next
	c.stackConsolidationsMu.Unlock()
	c.auditStackTransitions(repo, prev, next)
}

// StackCarriedIn reports the open stack PR carrying repo#number according
// to the newest enumeration's recognition (the body lines of
// stacked_prs.go plus this layer's containment and Depends-on reverse
// signals). Nil-safe: a client with no recognition recorded carries
// nothing.
func (c *Client) StackCarriedIn(repo string, number int) (StackConsolidation, bool) {
	if c == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return StackConsolidation{}, false
	}
	c.stackConsolidationsMu.RLock()
	defer c.stackConsolidationsMu.RUnlock()
	index, ok := c.stackConsolidations[strings.ToLower(repo)]
	if !ok {
		return StackConsolidation{}, false
	}
	return index.CarriedBy(number)
}

// SetStackCarriedConfig installs the live enabled predicate for the
// consolidator's inbound recognition beyond the body lines (config leaf
// consolidator.stack_prs.enabled; the body-line recognition of
// stacked_prs.go is not gated). nil or an unset predicate means enabled:
// the recognition is read-only and bounded.
func (c *Client) SetStackCarriedConfig(enabled func() bool) {
	if c == nil {
		return
	}
	c.stackCarriedEnabledFn = enabled
}

func (c *Client) stackCarriedRecognitionEnabled() bool {
	if c != nil && c.stackCarriedEnabledFn != nil {
		return c.stackCarriedEnabledFn()
	}
	return true
}

// sameRepoName reports whether repo names a and b name one repository:
// equal (case-insensitively), or a is owner/b and b is the bare name.
func sameRepoName(a, b string) bool {
	if strings.EqualFold(a, b) {
		return true
	}
	if !strings.Contains(b, "/") {
		if i := strings.LastIndex(a, "/"); i >= 0 {
			return strings.EqualFold(a[i+1:], b)
		}
	}
	return false
}

// stackBody is the slice of an open PR that carried-PR detection reads.
type stackBody struct {
	Number int
	Body   string
	// Author is the PR author's login, compared case-insensitively.
	Author string
	// Trusted reports whether the PR may declare a stack over other
	// authors' PRs (Client.stackPRTrusted).
	Trusted bool
}

// stackMayCarry reports whether stack may carry constituent: a trusted
// stack carries any open PR, any stack carries its own author's PRs.
func stackMayCarry(stack, constituent stackBody) bool {
	if stack.Trusted {
		return true
	}
	return stack.Author != "" && strings.EqualFold(stack.Author, constituent.Author)
}

// carriedStackRe reads the stack number back out of a carried row's reason.
var carriedStackRe = regexp.MustCompile(`Carried in #(\d+)`)

// carriedStackOf returns the stack PR a work row says carries it.
func carriedStackOf(row *RepoWorkPR) (int, bool) {
	if row == nil || row.Bucket != workBucketPRCarried {
		return 0, false
	}
	m := carriedStackRe.FindStringSubmatch(row.Reason)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil && n > 0
}
