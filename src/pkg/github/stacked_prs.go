package github

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

// Stacked PRs (hivecommons/hive#22615).
//
// A stack PR is an open, non-draft PR that carries other open PRs to the
// same base (its constituents): merging it lands their code. While a PR is
// carried, the governor leaves it alone — it is kept out of the actionable
// and held-repair lists (so no fix-pr, CI repair or review-thread work), the
// automerge lanes refuse it with reason "carried", and the CI re-run paths
// skip it. Its work view row moves to the "carried" bucket with the reason
// "Carried in #N". The stack PR itself stays in the ordinary lanes, so a red
// stack earns one fix instead of one per constituent.
//
// Signals, by preference:
//   - head containment: the constituent's head commit is one of the stack
//     PR's own commits (GraphQL, one batched query per repo per change of
//     open heads, reading each PR's newest 100 commits; a stack with more
//     commits falls back to the compare API). Both are cached by head SHA, which is
//     immutable, so an unchanged repo costs nothing.
//   - body convention: the stack PR's body names the constituent on a
//     `Carries #N, #M` or `Stack: #N` line.
//
// GitHub native stacks come first. A PR in a native stack (GraphQL
// PullRequest.stackEntry, feature-detected once per process: a GitHub
// without the field means the fallback alone) is a layer, not a carried PR:
// each layer has its own diff against the layer below and its own CI, which
// GitHub evaluates against the stack base. The hive therefore
//   - leaves a red layer whose lower layer is red too to that lower layer
//     (DeferNativeStackLayers): one fix, for the lowest red layer;
//   - never merges a layer above the bottom (the automerge lanes refuse it;
//     GitHub's stack merge or auto-merge on the top PR lands it, and the next
//     layer becomes the bottom once the one below merges);
//   - never updates or rebases a layer's branch (updateBranch refuses it:
//     GitHub or `gh stack rebase` owns that);
//   - shows the stack and the layer's position in the work view.
// The carrier detection below never pairs two layers of one native stack.
//
// The reverse DependsOn direction is deliberately not a signal: "Depends on
// #N" is a prerequisite, not a carrier, and when the dependent PR really
// contains #N's head the containment signal already says so.

// Signals a carried PR was detected by.
const (
	StackSignalHead = "head"
	StackSignalBody = "body"
)

// workBucketPRCarried is the work-detail bucket of a carried PR.
const workBucketPRCarried = "carried"

// StackLandedLabel marks a constituent whose stack PR merged
// (governor.stacked_prs.on_stack_merged: label or close).
const StackLandedLabel = "hive/landed-via-stack"

const (
	stackLandedLabelColor       = "0e8a16"
	stackLandedLabelDescription = "This PR's code landed through a stack PR that carried it"
	stackLandedMarkerPrefix     = "<!-- hive:landed-via-stack "
)

// stackCompareBudget caps compare API calls per repository per pass; pairs
// beyond it are decided on a later pass (the pair cache keeps every answer).
const stackCompareBudget = 10

// stackCacheMax bounds the head-SHA keyed caches; a full cache is reset.
const stackCacheMax = 4096

// CarriedPR says which stack PR carries a constituent.
type CarriedPR struct {
	// Stack is the outermost open stack PR that carries the constituent:
	// the one whose merge lands it. Via is the immediate carrier when the
	// stack is nested (#A in #B in #C gives Stack C, Via B); 0 otherwise.
	Stack int `json:"stack"`
	Via   int `json:"via,omitempty"`
	// Signal is StackSignalHead or StackSignalBody.
	Signal string `json:"signal"`
	// HeadSHA is the constituent's head when it was classified: a push to
	// the constituent makes the classification stale until the next pass.
	HeadSHA string `json:"head_sha,omitempty"`
}

// Reason is the work-view reason for a carried PR.
func (c CarriedPR) Reason() string {
	if c.Via != 0 && c.Via != c.Stack {
		return fmt.Sprintf("Carried in #%d (via #%d)", c.Stack, c.Via)
	}
	return fmt.Sprintf("Carried in #%d", c.Stack)
}

// NativeStackEntry is a PR's place in a GitHub native stack.
type NativeStackEntry struct {
	// Stack is the stack's number within the repository.
	Stack int `json:"stack"`
	// Position is GitHub's position: 1 for the layer closest to the trunk,
	// counting layers that already merged.
	Position int `json:"position"`
	// Size is how many PRs the stack has, merged layers included.
	Size int `json:"size"`
	// OpenPosition and OpenSize count open layers only: OpenPosition 1 is
	// the lowest open layer, the one that merges next. A stack whose lower
	// layers merged leaves its last layer at Position 9 but OpenPosition 1
	// (observed on tuna-os/tuna-desktop#1521).
	OpenPosition int `json:"open_position"`
	OpenSize     int `json:"open_size"`
	// Trunk is the branch the stack lands on.
	Trunk string `json:"trunk,omitempty"`
}

// Label is the work-view description of the layer.
func (e NativeStackEntry) Label() string {
	return fmt.Sprintf("Stack %d, layer %d of %d open", e.Stack, e.OpenPosition, e.OpenSize)
}

// stackCandidate is the part of an open PR the classifier needs.
type stackCandidate struct {
	Number  int
	HeadSHA string
	HeadRef string
	BaseRef string
	Body    string
	Draft   bool
	// Author is the PR author's login; BodyTrusted reports whether the PR
	// may declare a stack over other authors' PRs (Client.stackPRTrusted).
	Author      string
	BodyTrusted bool
	// Native is the PR's native-stack membership (zero when none).
	Native NativeStackEntry
	// DependsOn is the same-repo PRs this PR's body formally says it must
	// land after (`Depends-on: #N`): such a PR is never their carrier. This
	// is the veto with an actual hold behind it (SweepBlockedPRDependencies).
	DependsOn map[int]bool
	// StackedOn is the same-repo PRs this PR's prose says it lands after
	// ("Stacked on #N", "Based on #N", ...). It only vetoes the inferred
	// head-containment signal: an explicit trusted `Carries #N` declaration
	// still wins. Unlike DependsOn, prose places no SweepBlockedPRDependencies
	// hold, so the hive does not enforce "the prerequisite lands first".
	StackedOn map[int]bool
	// Supersedes is the PRs this PR's body declares it supersedes
	// (`Supersedes #N`, the line an adoption copy opens with): such a PR is
	// never carried by them. The copy starts at the original's head, so once
	// the original moves on (a base merge, a contributor push) its head
	// contains the copy's, and containment alone would sideline the copy
	// behind the very PR it replaces (hivecommons/hive#23328).
	Supersedes map[int]bool
}

// stackCommitSet is one PR head's own commits (those not on its base).
type stackCommitSet struct {
	oids      map[string]bool
	total     int
	truncated bool
}

// stackRepoState is the last classification of one repository.
type stackRepoState struct {
	fingerprint string
	carried     map[int]CarriedPR
	carries     map[int][]int
	// heads is every open PR's head at classification time.
	heads map[int]string
	// native is the native-stack membership of the open PRs.
	native map[int]NativeStackEntry
}

// stackedPRTracker is the Client's stacked-PR state. Zero value ready.
type stackedPRTracker struct {
	mu       sync.Mutex
	policyFn func(repo string) config.StackedPRsPolicy
	repos    map[string]*stackRepoState
	// trains is the open train pull requests per repository and base
	// (train_members.go).
	trains map[string]map[string]openTrain
	// trainPRs is every train pull request this process has seen, per
	// repository, open or not (IsTrainPullRequest).
	trainPRs map[string]map[int]bool
	// engineTrainPRs is the subset of trainPRs the engine itself vouches
	// for: recorded by SetOpenTrain, or noted from a head branch in the
	// reserved hive-train-pr/ namespace only the merge engine writes
	// (IsEngineTrainPullRequest). A pull request body that carries the
	// train marker seeds trainPRs only — anyone can paste the marker — so
	// the exemptions that key on the record read this one instead.
	engineTrainPRs map[string]map[int]bool
	// serving is what the merge engine last said, per repository and base,
	// about the train pull request there (train_members.go).
	serving map[string]map[string]trainServing
	commits map[string]stackCommitSet
	pairs   map[string]bool
	// nativeSupport is the feature detection of PullRequest.stackEntry:
	// 0 unknown, 1 present, -1 absent; nativeCheckedAt is when it was
	// last asked (an error retries after an hour).
	nativeSupport   int
	nativeCheckedAt time.Time
	// retargetSkip remembers orphaned layers the re-target sweep decided to
	// leave alone (stacked_prs_retarget.go), keyed repo#n@base; retargetAt
	// is when this process re-targeted a layer, keyed repo#n.
	retargetSkip map[string]bool
	retargetAt   map[string]time.Time
	// retargetKicked marks layers whose one CI re-trigger is spent, keyed
	// repo#n; reopenPending is a layer the re-trigger closed and has not
	// reopened yet, keyed repo#n; reopenRecovered marks the repos whose
	// closed layers were checked for such a leftover since this process
	// started (stacked_prs_retarget_reopen.go).
	retargetKicked  map[string]bool
	reopenPending   map[string]int
	reopenRecovered map[string]bool
}

// SetStackedPRsPolicy installs governor.stacked_prs. Nil (the default)
// resolves every repository to the config defaults: detection on, landed
// action off.
func (c *Client) SetStackedPRsPolicy(fn func(repo string) config.StackedPRsPolicy) {
	if c == nil {
		return
	}
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	c.stacked.policyFn = fn
}

func (c *Client) stackedPRsPolicy(repo string) config.StackedPRsPolicy {
	c.stacked.mu.Lock()
	fn := c.stacked.policyFn
	c.stacked.mu.Unlock()
	if fn == nil {
		return config.StackedPRsConfig{}.PolicyFor(repo)
	}
	return fn(repo)
}

// CarriedIn reports whether repo#number is carried by an open stack PR, as
// of the last enumeration. headSHA, when non-empty, must match the head the
// PR had then: a constituent pushed since is no longer known to be carried.
func (c *Client) CarriedIn(repo string, number int, headSHA string) (CarriedPR, bool) {
	if c == nil || number <= 0 {
		return CarriedPR{}, false
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if cp, ok := c.trainCarriedLocked(key, number, headSHA); ok {
		return cp, true
	}
	st := c.stacked.repos[key]
	if st == nil {
		return CarriedPR{}, false
	}
	cp, ok := st.carried[number]
	if !ok {
		return CarriedPR{}, false
	}
	if h := strings.TrimSpace(headSHA); h != "" && cp.HeadSHA != "" && !strings.EqualFold(h, cp.HeadSHA) {
		return CarriedPR{}, false
	}
	return cp, true
}

// StackCarries lists the constituents repo#number carries (nil when it is
// not a stack PR), as of the last enumeration.
func (c *Client) StackCarries(repo string, number int) []int {
	if c == nil {
		return nil
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if st := c.stacked.repos[key]; st != nil {
		return slices.Clone(st.carries[number])
	}
	return nil
}

// NativeStackEntry reports repo#number's place in a GitHub native stack, as
// of the last enumeration.
func (c *Client) NativeStackEntry(repo string, number int) (NativeStackEntry, bool) {
	if c == nil || number <= 0 {
		return NativeStackEntry{}, false
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if st := c.stacked.repos[key]; st != nil {
		e, ok := st.native[number]
		return e, ok
	}
	return NativeStackEntry{}, false
}

// nativeStackPtr is NativeStackEntry as an optional field value.
func (c *Client) nativeStackPtr(repo string, number int) *NativeStackEntry {
	if e, ok := c.NativeStackEntry(repo, number); ok {
		return &e
	}
	return nil
}

func (c *Client) stackRepoKey(repo string) string {
	owner, name := c.splitRepo(repo)
	return canonicalPRDetailRepo(owner + "/" + name)
}

// stackCarriesLineRE matches a `Carries #1, #2` / `Stack: #1` line of a
// stack PR's body. "Stack" needs the colon so prose ("stack overflow")
// never matches, and the line must start with a reference after the
// keyword.
var stackCarriesLineRE = regexp.MustCompile(`(?im)^[ \t]*(?:[-*][ \t]+)?(?:\*\*)?(?:carries|stack[ \t]*:)(?:\*\*)?[ \t]*:?(?:\*\*)?[ \t]*(#\d+(?:[ \t]*(?:,|and|&)?[ \t]*#\d+)*)`)

var stackRefRE = regexp.MustCompile(`#(\d+)`)

// stackedOnRE matches the stacked-diff convention "Stacked on #487",
// "stacked on top of #12 and #13", "Based on #9", "Builds on #9": the PR
// is a later layer that must land AFTER the named PRs, even though it
// targets the same base and so contains their commits. Every #N up to the
// end of the sentence counts; a false match only keeps a PR out of the
// carried set, which is the safe direction.
var stackedOnRE = regexp.MustCompile(`(?i)\b(?:stacked\s+on(?:\s+top\s+of)?|based\s+on|builds\s+on|on\s+top\s+of)\b([^.\n:]*)`)

// ParseStackedOn returns the same-repo PR numbers a body says this PR is
// stacked on (lands after). Such a PR is never their carrier: the author
// wants them merged first (hivecommons/hive#22637 canary: a dependent
// "Stacked on #487" PR otherwise held #487 out of every merge lane).
func ParseStackedOn(body string) []int {
	var out []int
	seen := map[int]bool{}
	for _, m := range stackedOnRE.FindAllStringSubmatch(body, -1) {
		for _, r := range stackRefRE.FindAllStringSubmatch(m[1], -1) {
			n, err := strconv.Atoi(r[1])
			if err == nil && n > 0 && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}

// ParseStackCarries returns the PR numbers a stack PR's body declares it
// carries, in order, without duplicates.
func ParseStackCarries(body string) []int {
	if body == "" {
		return nil
	}
	var out []int
	seen := map[int]bool{}
	for _, m := range stackCarriesLineRE.FindAllStringSubmatch(body, -1) {
		for _, r := range stackRefRE.FindAllStringSubmatch(m[1], -1) {
			n, err := strconv.Atoi(r[1])
			if err != nil || n <= 0 || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// classifyStackedPRs decides which candidates are carried. contains reports
// whether stack s's own commits include constituent k's head; it is only
// called for pairs the body convention did not already decide. A stack must
// be non-draft, target the constituent's base and have a different head.
// Carrier cycles (only the body convention can make one) are broken by
// leaving the lowest-numbered PR of the cycle uncarried, so a red cycle
// still gets one fix.
func classifyStackedPRs(cands []stackCandidate, pol config.StackedPRsPolicy, contains func(s, k stackCandidate) bool) map[int]CarriedPR {
	if !pol.Detects() || len(cands) < 2 {
		return nil
	}
	sorted := slices.Clone(cands)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Number < sorted[j].Number })
	type edge struct {
		stack  int
		signal string
	}
	// Depends-on is transitive: a PR that must land after #B, which must land
	// after #A, must land after #A too, so it never carries #A either.
	byNum := map[int]*stackCandidate{}
	for i := range sorted {
		byNum[sorted[i].Number] = &sorted[i]
	}
	for i := range sorted {
		if len(sorted[i].DependsOn) == 0 {
			continue
		}
		all := map[int]bool{}
		queue := make([]int, 0, len(sorted[i].DependsOn))
		for n := range sorted[i].DependsOn {
			queue = append(queue, n)
		}
		for len(queue) > 0 {
			n := queue[0]
			queue = queue[1:]
			if all[n] || n == sorted[i].Number {
				continue
			}
			all[n] = true
			if c := byNum[n]; c != nil {
				for m := range c.DependsOn {
					queue = append(queue, m)
				}
			}
		}
		sorted[i].DependsOn = all
	}
	// landsAfter is every PR a candidate must land after, through either
	// kind of declaration. It gates only the inferred head-containment
	// signal: a PR stacked on #B, which is stacked on #A, contains #A's head
	// too but must not become #A's carrier. An explicit Carries declaration
	// is checked first and is unaffected by prose (a stack PR that says
	// "Carries #12" and "built on top of #12" still carries #12).
	landsAfter := map[int]map[int]bool{}
	for i := range sorted {
		all := map[int]bool{}
		queue := make([]int, 0, len(sorted[i].DependsOn)+len(sorted[i].StackedOn))
		for n := range sorted[i].DependsOn {
			queue = append(queue, n)
		}
		for n := range sorted[i].StackedOn {
			queue = append(queue, n)
		}
		for len(queue) > 0 {
			n := queue[0]
			queue = queue[1:]
			if all[n] || n == sorted[i].Number {
				continue
			}
			all[n] = true
			if c := byNum[n]; c != nil {
				for m := range c.DependsOn {
					queue = append(queue, m)
				}
				for m := range c.StackedOn {
					queue = append(queue, m)
				}
			}
		}
		landsAfter[sorted[i].Number] = all
	}
	declared := map[int]map[int]bool{}
	authorOf := map[int]string{}
	for _, k := range sorted {
		authorOf[k.Number] = k.Author
	}
	// mayCarry is the trust rule of both carry signals. A carry sidelines
	// the constituent, so it counts only from a trusted stack PR, or for a
	// PR by the same author (GHSA-8qxh-j7vr-6cm7): anyone who can open a PR
	// can make its commits include another PR's head.
	mayCarry := func(s stackCandidate, n int) bool {
		return s.BodyTrusted || (s.Author != "" && strings.EqualFold(s.Author, authorOf[n]))
	}
	if pol.BodyConvention {
		for _, s := range sorted {
			if s.Draft {
				continue
			}
			for _, n := range ParseStackCarries(s.Body) {
				// A declaration sidelines another PR, so it counts only from
				// a trusted stack PR, or for a PR by the same author.
				if !mayCarry(s, n) {
					continue
				}
				if declared[s.Number] == nil {
					declared[s.Number] = map[int]bool{}
				}
				declared[s.Number][n] = true
			}
		}
	}
	carriers := map[int][]edge{}
	heads := map[int]string{}
	for _, k := range sorted {
		heads[k.Number] = k.HeadSHA
		for _, s := range sorted {
			if s.Number == k.Number || s.Draft || s.BaseRef != k.BaseRef {
				continue
			}
			if s.DependsOn[k.Number] {
				// s waits on k: the Depends-on hold keeps s blocked until k
				// merges, so s carrying k would leave both refused by every
				// merge lane, and k without a fix.
				continue
			}
			if k.Supersedes[s.Number] {
				// k replaces s (an adoption copy of the original s): s is
				// waiting on its author and will not land, so s carrying k
				// would leave neither PR able to merge.
				continue
			}
			if s.Native.Stack != 0 && s.Native.Stack == k.Native.Stack {
				// Layers of one native stack: GitHub owns their relation.
				continue
			}
			if s.HeadSHA != "" && strings.EqualFold(s.HeadSHA, k.HeadSHA) {
				continue
			}
			switch {
			case declared[s.Number][k.Number]:
				// An explicit trusted declaration wins over prose: the
				// author said they carry #N, and a "built on top of #N"
				// sentence elsewhere in the body does not take that back.
				carriers[k.Number] = append(carriers[k.Number], edge{s.Number, StackSignalBody})
			case pol.HeadContainment && !landsAfter[s.Number][k.Number] && k.HeadSHA != "" && s.HeadSHA != "" && mayCarry(s, k.Number) && contains != nil && contains(s, k):
				carriers[k.Number] = append(carriers[k.Number], edge{s.Number, StackSignalHead})
			}
		}
	}
	if len(carriers) == 0 {
		return nil
	}
	// Break cycles: a carried PR must reach an uncarried root through its
	// carriers. While some carried PR cannot, uncarry the lowest-numbered
	// such PR.
	reachesRoot := func(start int) bool {
		seen := map[int]bool{start: true}
		queue := []int{start}
		for len(queue) > 0 {
			n := queue[0]
			queue = queue[1:]
			for _, e := range carriers[n] {
				if len(carriers[e.stack]) == 0 {
					return true
				}
				if !seen[e.stack] {
					seen[e.stack] = true
					queue = append(queue, e.stack)
				}
			}
		}
		return false
	}
	for {
		stuck := 0
		for _, k := range sorted {
			if len(carriers[k.Number]) > 0 && !reachesRoot(k.Number) {
				stuck = k.Number
				break
			}
		}
		if stuck == 0 {
			break
		}
		delete(carriers, stuck)
	}
	out := map[int]CarriedPR{}
	for _, k := range sorted {
		edges := carriers[k.Number]
		if len(edges) == 0 {
			continue
		}
		// Prefer a carrier that is itself a root (lowest number); otherwise
		// walk the lowest-numbered carrier chain to its root.
		var direct *edge
		for i := range edges {
			if len(carriers[edges[i].stack]) == 0 {
				direct = &edges[i]
				break
			}
		}
		if direct != nil {
			out[k.Number] = CarriedPR{Stack: direct.stack, Signal: direct.signal, HeadSHA: heads[k.Number]}
			continue
		}
		first := edges[0]
		root, seen := first.stack, map[int]bool{k.Number: true}
		for len(carriers[root]) > 0 && !seen[root] {
			seen[root] = true
			next := carriers[root][0].stack
			for _, e := range carriers[root] {
				if len(carriers[e.stack]) == 0 {
					next = e.stack
					break
				}
			}
			root = next
		}
		out[k.Number] = CarriedPR{Stack: root, Via: first.stack, Signal: first.signal, HeadSHA: heads[k.Number]}
	}
	return out
}

// stackCarriesOf inverts a classification: stack -> sorted constituents.
func stackCarriesOf(carried map[int]CarriedPR) map[int][]int {
	out := map[int][]int{}
	for n, cp := range carried {
		out[cp.Stack] = append(out[cp.Stack], n)
	}
	for _, list := range out {
		sort.Ints(list)
	}
	return out
}

// stackFingerprint identifies the open-PR shape the classification depends
// on: numbers, heads, bases, draft state and the declared carries.
func stackFingerprint(cands []stackCandidate, pol config.StackedPRsPolicy) string {
	parts := make([]string, 0, len(cands)+1)
	parts = append(parts, fmt.Sprintf("%t%t%t", pol.Enabled, pol.HeadContainment, pol.BodyConvention))
	for _, k := range cands {
		parts = append(parts, fmt.Sprintf("%d:%s:%s:%t:%s:%t:%v:%v:%v:%v", k.Number, k.HeadSHA, k.BaseRef, k.Draft, k.Author, k.BodyTrusted, ParseStackCarries(k.Body), stackDependsOnList(k.DependsOn), stackDependsOnList(k.StackedOn), stackDependsOnList(k.Supersedes)))
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// detectStackedPRs classifies one repository's open PRs and records the
// result for CarriedIn. It never fails the enumeration: a lookup error
// leaves the affected pairs uncarried (the safe direction — the PR keeps
// its ordinary handling) and is retried next pass.
func (c *Client) detectStackedPRs(ctx context.Context, owner, name string, prs []*gh.PullRequest) map[int]CarriedPR {
	if c == nil {
		return nil
	}
	repo := owner + "/" + name
	key := canonicalPRDetailRepo(repo)
	pol := c.stackedPRsPolicy(repo)
	// Active stacking: re-target a layer whose lower layer closed unmerged,
	// and release it once CI is green at the new base (#22847). It runs
	// every pass, outside the fingerprint cache, and costs no call when no
	// open PR is an orphaned hive layer or carries the re-target label.
	c.sweepStackRetargets(ctx, owner, name, prs, pol)
	cands := make([]stackCandidate, 0, len(prs))
	heads := make(map[int]string, len(prs))
	for _, pr := range prs {
		if pr == nil {
			continue
		}
		headRef, _, _ := prHeadOrigin(pr)
		cand := stackCandidate{
			Number:  pr.GetNumber(),
			HeadSHA: prHeadSHA(pr),
			HeadRef: headRef,
			BaseRef: prBaseRef(pr),
			Body:    pr.GetBody(),
			Draft:   pr.GetDraft(),
			Author:  strings.TrimSpace(safeGetLogin(pr.GetUser())),
		}
		for _, d := range ParseDependsOn(cand.Body, repo) {
			if strings.EqualFold(d.Repo, repo) {
				if cand.DependsOn == nil {
					cand.DependsOn = map[int]bool{}
				}
				cand.DependsOn[d.Number] = true
			}
		}
		for _, n := range ParseStackedOn(cand.Body) {
			if cand.StackedOn == nil {
				cand.StackedOn = map[int]bool{}
			}
			cand.StackedOn[n] = true
		}
		for _, n := range SupersedesDeclared(cand.Body) {
			if cand.Supersedes == nil {
				cand.Supersedes = map[int]bool{}
			}
			cand.Supersedes[n] = true
		}
		// A stack PR sidelines the PRs it carries through either signal
		// (a Carries line or head containment), so every PR that can be a
		// stack needs its trust worked out: one that declares a stack, and
		// with head containment on, any non-draft PR (GHSA-8qxh-j7vr-6cm7).
		if (pol.BodyConvention && len(ParseStackCarries(cand.Body)) > 0) || (pol.Enabled && pol.HeadContainment && !cand.Draft) {
			cand.BodyTrusted = c.stackPRTrusted(pr)
		}
		cands = append(cands, cand)
		heads[pr.GetNumber()] = prHeadSHA(pr)
	}
	fp := stackFingerprint(cands, pol)

	c.stacked.mu.Lock()
	prev := c.stacked.repos[key]
	if prev != nil && prev.fingerprint == fp {
		out := prev.carried
		c.stacked.mu.Unlock()
		return out
	}
	c.stacked.mu.Unlock()

	var carried map[int]CarriedPR
	var native map[int]NativeStackEntry
	if pol.Enabled {
		wantCommits := pol.HeadContainment && stackHasPair(cands) && c.stackCommitsMissing(cands)
		wantNative := stackHasLayerShape(cands) && c.nativeStacksSupported(ctx)
		if wantCommits || wantNative {
			native = c.fetchStackGraph(ctx, owner, name, wantNative)
		}
		for i := range cands {
			cands[i].Native = native[cands[i].Number]
		}
	}
	if pol.Detects() {
		budget := stackCompareBudget
		carried = classifyStackedPRs(cands, pol, func(s, k stackCandidate) bool {
			return c.stackContains(ctx, owner, name, s, k, &budget)
		})
	}
	carries := stackCarriesOf(carried)
	cur := &stackRepoState{fingerprint: fp, carried: carried, carries: carries, heads: heads, native: native}
	c.stacked.mu.Lock()
	if c.stacked.repos == nil {
		c.stacked.repos = map[string]*stackRepoState{}
	}
	c.stacked.repos[key] = cur
	c.stacked.mu.Unlock()

	if prev != nil && pol.Enabled && pol.OnStackMerged != config.StackMergedOff && pol.OnStackMerged != "" {
		c.handleLandedStacks(ctx, owner, name, prev, heads, pol.OnStackMerged)
	}
	if c.logger != nil && len(carried) > 0 {
		c.logger.Debug("stacked PRs: carried constituents", slog.String("repo", repo), slog.Int("carried", len(carried)), slog.Int("stacks", len(carries)))
	}
	return carried
}

// stackHasPair reports whether some non-draft PR shares a base with another
// PR, i.e. whether any containment check could be asked at all.
func stackHasPair(cands []stackCandidate) bool {
	bases := map[string]int{}
	nonDraft := map[string]bool{}
	for _, k := range cands {
		bases[k.BaseRef]++
		if !k.Draft {
			nonDraft[k.BaseRef] = true
		}
	}
	for b, n := range bases {
		if n > 1 && nonDraft[b] {
			return true
		}
	}
	return false
}

// stackPRTrusted reports whether pr may declare a stack over other
// authors' PRs: not a draft, head branch in the repository itself, and an
// author the hive trusts (authorTrusted, the rule issueAuthorTrusted uses).
func (c *Client) stackPRTrusted(pr *gh.PullRequest) bool {
	if pr == nil || pr.GetDraft() {
		return false
	}
	if _, _, fromFork := prHeadOrigin(pr); fromFork {
		return false
	}
	return c.authorTrusted(pr.GetUser(), pr.GetAuthorAssociation())
}

// stackDependsOnList is a Depends-on set in order, for the fingerprint.
func stackDependsOnList(m map[int]bool) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// carriedReason is the work-view caption of a carried PR, restored when the
// stacked_prs rewrite dropped it (the red-main carried-row reader and the
// work-view caption both call it; see hivecommons/hive#22637).
func carriedReason(stack int) string {
	return "Carried in #" + strconv.Itoa(stack)
}
