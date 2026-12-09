package github

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// Stacked PRs (hivecommons/hive#22615).
//
// A stack PR is one open PR that carries several open constituent PRs so
// they land through the merge queue together. Its body names them with one
// or more `Carries: #N, #M` or `Stack: #N` lines. While a constituent is
// carried its code is already built and tested in the stack, so the hive
// must not treat it as a red PR of its own: no fix-pr dispatch and no CI
// repair or retrigger. The enumeration therefore sidelines a carried PR into
// the "carried" work bucket ("Carried in #N") instead of PRs.Items or
// PRs.Held, which fix-pr dispatch and held-PR CI repair read; the shared-CI
// rerun sweep, which lists PRs itself, skips carried PRs too. The automerge
// lanes list open PRs on their own and do not read this yet. When the stack
// PR closes or drops the reference, the next enumeration puts the
// constituent back where it was.
//
// A stack declaration sidelines another PR, so it is believed only from a
// stack PR that is not a draft, whose head branch lives in the repository
// itself (not a fork), and whose author the hive trusts: one of the hive's
// own accounts or an author the reporter-trust predicate trusts
// (Client.authorTrusted, the rule issueAuthorTrusted applies). Any author may still stack their own PRs: a stack
// always carries a constituent opened by the same login.

// workBucketPRCarried is the work-detail bucket of a PR carried by an open
// stack PR (RepoPRBreakdown.Carried).
const workBucketPRCarried = "carried"

// carriesLineRe matches one `Carries:` / `Stack:` line of a PR body. The
// line may sit in a list or a quote; the keyword is case-insensitive.
var carriesLineRe = regexp.MustCompile(`(?im)^[ \t>*+-]*(?:carries|stack)[ \t]*:[ \t]*(.+)$`)

// carriesAndRe is the one word a ref list may use between refs ("#1 and #2").
var carriesAndRe = regexp.MustCompile(`(?i)\band\b`)

// carriesListOnly reports whether rest, the text after `Carries:` or
// `Stack:`, is nothing but references and separators. A line such as
// `Stack: Go + React (see #123)` is prose about a tech stack, not a list of
// carried PRs, and must not carry #123.
func carriesListOnly(rest string) bool {
	left := dependsOnRefRe.ReplaceAllString(rest, "")
	left = carriesAndRe.ReplaceAllString(left, "")
	return strings.Trim(left, " \t\r,;&.") == ""
}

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
		if !carriesListOnly(line[1]) {
			continue
		}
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

// carriedIndex maps each carried PR number to the open stack PR that
// carries it. Only open PRs are passed in, so a constituent listed by a
// closed or merged stack is not carried. A PR never carries itself, an
// untrusted stack carries only its own author's PRs (stackMayCarry), two
// PRs that list each other cancel out (neither can be the one under test),
// and when several stacks carry the same PR the lowest stack number wins so
// the "Carried in #N" caption is stable across polls.
func carriedIndex(prs []stackBody, repo string) map[int]int {
	open := make(map[int]stackBody, len(prs))
	for _, pr := range prs {
		open[pr.Number] = pr
	}
	carries := map[int][]int{}
	for _, pr := range prs {
		for _, n := range ParseCarries(pr.Body, repo) {
			constituent, isOpen := open[n]
			if n != pr.Number && isOpen && stackMayCarry(pr, constituent) {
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

// stackPRTrusted reports whether pr may declare a stack over other
// authors' PRs: not a draft, head branch in the repository itself, and an
// author the hive trusts (stackAuthorTrusted).
func (c *Client) stackPRTrusted(pr *gh.PullRequest) bool {
	if pr == nil || pr.GetDraft() {
		return false
	}
	if _, _, fromFork := prHeadOrigin(pr); fromFork {
		return false
	}
	return c.authorTrusted(pr.GetUser(), pr.GetAuthorAssociation())
}

// carriedIndexFromPRs is carriedIndex over a listing of open PRs.
func (c *Client) carriedIndexFromPRs(prs []*gh.PullRequest, repo string) map[int]int {
	bodies := make([]stackBody, 0, len(prs))
	for _, pr := range prs {
		if pr == nil {
			continue
		}
		body := stackBody{Number: pr.GetNumber(), Author: strings.TrimSpace(safeGetLogin(pr.GetUser()))}
		// Only a PR that declares a stack needs its trust worked out.
		if parsed := ParseCarries(pr.GetBody(), repo); len(parsed) > 0 {
			body.Body = pr.GetBody()
			body.Trusted = c.stackPRTrusted(pr)
		}
		bodies = append(bodies, body)
	}
	return carriedIndex(bodies, repo)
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

// carriedReason is the work-view caption of a carried PR.
func carriedReason(stack int) string {
	return "Carried in #" + strconv.Itoa(stack)
}
