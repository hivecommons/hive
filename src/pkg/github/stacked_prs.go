package github

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	gh "github.com/google/go-github/v72/github"
)

// Stacked PRs (hivecommons/hive#22615).
//
// A stack PR is one open PR that carries several open constituent PRs so
// they land through the merge queue together. Its body names them with one
// or more `Carries: #N, #M` or `Stack: #N` lines. While a constituent is
// carried its code is already built and tested in the stack, so the hive
// must not treat it as a red PR of its own: no fix-pr dispatch, no CI
// repair or retrigger, no automerge. The enumeration therefore sidelines a
// carried PR into the "carried" work bucket ("Carried in #N") instead of
// PRs.Items or PRs.Held, which every one of those paths reads. When the
// stack PR closes or drops the reference, the next enumeration puts the
// constituent back where it was.

// workBucketPRCarried is the work-detail bucket of a PR carried by an open
// stack PR (RepoPRBreakdown.Carried).
const workBucketPRCarried = "carried"

// carriesLineRe matches one `Carries:` / `Stack:` line of a PR body. The
// line may sit in a list or a quote; the keyword is case-insensitive.
var carriesLineRe = regexp.MustCompile(`(?im)^[ \t>*+-]*(?:carries|stack)[ \t]*:[ \t]*(.+)$`)

// ParseCarries returns the numbers of the PRs in repo that a stack PR body
// declares it carries, sorted and without duplicates. A bare `#N` refers to
// repo; `owner/repo#N` and pull request URLs count only when they name repo
// itself, since a stack can only carry branches of its own repository.
func ParseCarries(body, repo string) []int {
	lower := strings.ToLower(body)
	if !strings.Contains(lower, "carries") && !strings.Contains(lower, "stack") {
		return nil
	}
	seen := map[int]bool{}
	var out []int
	for _, line := range carriesLineRe.FindAllStringSubmatch(body, -1) {
		for _, m := range dependsOnRefRe.FindAllStringSubmatch(line[1], -1) {
			target := m[1]
			if target == "" {
				target = m[2]
			}
			if target != "" && !sameRepoName(target, repo) {
				continue
			}
			n, err := strconv.Atoi(m[3])
			if err != nil || n <= 0 || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// sameRepoName compares owner/repo names case-insensitively. A repo given
// without an owner matches on the name part alone.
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
}

// carriedIndex maps each carried PR number to the open stack PR that
// carries it. Only open PRs are passed in, so a constituent listed by a
// closed or merged stack is not carried. A PR never carries itself, two PRs
// that list each other cancel out (neither can be the one under test), and
// when several stacks carry the same PR the lowest stack number wins so the
// "Carried in #N" caption is stable across polls.
func carriedIndex(prs []stackBody, repo string) map[int]int {
	open := make(map[int]bool, len(prs))
	for _, pr := range prs {
		open[pr.Number] = true
	}
	carries := map[int][]int{}
	for _, pr := range prs {
		for _, n := range ParseCarries(pr.Body, repo) {
			if n != pr.Number && open[n] {
				carries[pr.Number] = append(carries[pr.Number], n)
			}
		}
	}
	if len(carries) == 0 {
		return nil
	}
	lists := func(stack, n int) bool {
		for _, c := range carries[stack] {
			if c == n {
				return true
			}
		}
		return false
	}
	out := map[int]int{}
	for stack, constituents := range carries {
		for _, n := range constituents {
			if lists(n, stack) {
				continue
			}
			if prev, ok := out[n]; !ok || stack < prev {
				out[n] = stack
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// carriedIndexFromPRs is carriedIndex over a listing of open PRs.
func carriedIndexFromPRs(prs []*gh.PullRequest, repo string) map[int]int {
	bodies := make([]stackBody, 0, len(prs))
	for _, pr := range prs {
		if pr == nil {
			continue
		}
		bodies = append(bodies, stackBody{Number: pr.GetNumber(), Body: pr.GetBody()})
	}
	return carriedIndex(bodies, repo)
}

// carriedReason is the work-view caption of a carried PR.
func carriedReason(stack int) string {
	return "Carried in #" + strconv.Itoa(stack)
}

// carriedPRs remembers each repo's carried index from the newest
// enumeration, so a webhook re-read of a constituent between polls does not
// put it back into the actionable set. Zero value is ready to use.
type carriedPRs struct {
	mu     sync.RWMutex
	byRepo map[string]map[int]int
}

func (c *carriedPRs) store(repo string, idx map[int]int) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byRepo == nil {
		c.byRepo = map[string]map[int]int{}
	}
	if len(idx) == 0 {
		delete(c.byRepo, strings.ToLower(repo))
		return
	}
	c.byRepo[strings.ToLower(repo)] = idx
}

// stackOf returns the stack PR carrying number in repo, if any.
func (c *carriedPRs) stackOf(repo string, number int) (int, bool) {
	if c == nil {
		return 0, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	stack, ok := c.byRepo[strings.ToLower(repo)][number]
	return stack, ok
}
