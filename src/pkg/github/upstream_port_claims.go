package github

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/upstreamwatch"
)

// Upstream-port coverage (hivecommons/hive#23070). On a fork with upstream
// watch the hive files one issue per upstream pull request, each carrying
// `<!-- upstream-ref: owner/repo#N -->`. A contributor porting two dependent
// upstream PRs in one fork PR usually closes only one of the two issues; the
// other looked unclaimed, and on projectbluefin/media-writer it was ported
// twice more before a maintainer noticed. The fork PR did name the upstream
// PR (`owner/repo#N` or its URL), so the open-PR claim scan records every
// upstream ref an open PR names, and ApplyDuplicatePRGuardScoped turns a ref
// that matches an open issue's marker into a claim on that issue.
//
// Only the upstream ref counts: a bare `#443` mention of the fork issue
// without a closing keyword stays the weak Reference claim it always was.
// The claim is graded strong (the PR does the work the issue tracks) but not
// Closing, and it carries UpstreamRef so no closing link or body edit is made
// for it: the hive marks the issue covered, it never arranges to close it.

// UpstreamPortMention is an open PR in a scanned repo together with the
// upstream pull requests its title and body name.
type UpstreamPortMention struct {
	// Claim is the claim the PR would make on a matching issue, with Repo
	// and Issue left empty until an issue's marker matches.
	Claim IssueClaim
	// Refs are the upstream refs the PR names, normalised by
	// normalizeUpstreamRef ("owner/repo#N", lower-case).
	Refs []string
}

var (
	upstreamShortRefPattern = regexp.MustCompile(`(?:^|[^\w./-])([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+)#(\d+)\b`)
	upstreamPRURLPattern    = regexp.MustCompile(`https?://github\.com/([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+)/pull/(\d+)\b`)
)

func normalizeUpstreamRef(repo, number string) string {
	number = strings.TrimLeft(number, "0")
	if repo == "" || number == "" {
		return ""
	}
	return strings.ToLower(repo) + "#" + number
}

// parseUpstreamPRRefs returns every `owner/repo#N` and
// `https://github.com/owner/repo/pull/N` the text names, normalised and
// de-duplicated in first-seen order.
func parseUpstreamPRRefs(text string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(repo, number string) {
		ref := normalizeUpstreamRef(repo, number)
		if ref == "" || seen[ref] {
			return
		}
		seen[ref] = true
		out = append(out, ref)
	}
	for _, m := range upstreamShortRefPattern.FindAllStringSubmatch(text, -1) {
		add(m[1], m[2])
	}
	for _, m := range upstreamPRURLPattern.FindAllStringSubmatch(text, -1) {
		add(m[1], m[2])
	}
	return out
}

// upstreamPortMentionFromPR records the upstream refs an open PR names. ok is
// false when it names none.
func upstreamPortMentionFromPR(pr *gh.PullRequest, repo string, identity HiveIdentity, now time.Time) (UpstreamPortMention, bool) {
	refs := parseUpstreamPRRefs(pr.GetTitle() + "\n" + pr.GetBody())
	if len(refs) == 0 {
		return UpstreamPortMention{}, false
	}
	author := safeGetLogin(pr.GetUser())
	claim := IssueClaim{
		PRNumber:        pr.GetNumber(),
		PRRepo:          repo,
		PRURL:           pr.GetHTMLURL(),
		PRAuthor:        author,
		PRState:         PRStateOpen,
		PRHead:          headSHA(pr),
		ObservedAt:      now,
		FirstObservedAt: now,
		ExternalAuthor:  !identity.Matches(author),
		NeverMerges:     prNeverMerges(pr),
	}
	return UpstreamPortMention{Claim: claim, Refs: refs}, true
}

// issueUpstreamPRRef is the normalised upstream PR ref an upstream-watch
// issue's marker names. A release marker (`owner/repo@tag`) names no PR and
// yields "".
func issueUpstreamPRRef(body string) string {
	marker, ok := upstreamwatch.ParseMarkerRef(body)
	if !ok {
		return ""
	}
	repo, number, ok := strings.Cut(marker, "#")
	if !ok || strings.Trim(number, "0123456789") != "" {
		return ""
	}
	return normalizeUpstreamRef(repo, number)
}

// sameClaimRepo reports whether two repo spellings (bare "repo" or
// "owner/repo", as config allows) name the same repository.
func sameClaimRepo(a, b string) bool {
	if strings.EqualFold(a, b) {
		return true
	}
	if strings.Contains(a, "/") == strings.Contains(b, "/") {
		return false
	}
	_, an := splitRepoName(a)
	_, bn := splitRepoName(b)
	return an != "" && strings.EqualFold(an, bn)
}

// upstreamPortClaims matches the scan's upstream mentions against the open
// issues' upstream-ref markers. A PR that already claims the issue strongly
// (closing keyword or branch name) keeps that claim and adds none here.
func upstreamPortClaims(mentions []UpstreamPortMention, issues []Issue, existing []IssueClaim) []IssueClaim {
	if len(mentions) == 0 {
		return nil
	}
	strong := map[string]bool{}
	for _, c := range existing {
		if !c.Reference && !c.MergedPR {
			strong[claimKey(c.Repo, c.Issue)+"@"+c.PRRepo+"#"+strconv.Itoa(c.PRNumber)] = true
		}
	}
	var out []IssueClaim
	for _, issue := range issues {
		if issue.Number <= 0 || issue.Repo == "" {
			continue
		}
		ref := issueUpstreamPRRef(issue.Body)
		if ref == "" {
			continue
		}
		for _, m := range mentions {
			if !sameClaimRepo(m.Claim.PRRepo, issue.Repo) || !slices.Contains(m.Refs, ref) {
				continue
			}
			if strong[claimKey(issue.Repo, issue.Number)+"@"+m.Claim.PRRepo+"#"+strconv.Itoa(m.Claim.PRNumber)] {
				continue
			}
			c := m.Claim
			c.Repo = issue.Repo
			c.Issue = issue.Number
			c.Closing = false
			c.Reference = false
			c.UpstreamRef = ref
			out = append(out, c)
		}
	}
	return out
}

// withUpstreamPortClaims returns the scan's claims with the upstream-port
// claims for result's issues placed first, so a claim the PR text makes on
// the same issue at the same rank still wins the ledger slot.
func withUpstreamPortClaims(scan ClaimScan, result *ActionableResult) ClaimScan {
	if result == nil {
		return scan
	}
	extra := upstreamPortClaims(scan.UpstreamMentions, result.Issues.Items, scan.Claims)
	if len(extra) == 0 {
		return scan
	}
	scan.Claims = append(extra, scan.Claims...)
	return scan
}

// upstreamRefStageExplanation is the stage comment's explanation for an issue
// covered by an upstream ref: why the hive stopped offering it, and that the
// PR will not close it.
func upstreamRefStageExplanation(ref string) string {
	return "This PR names upstream `" + ref + "`, the change this issue's `upstream-ref` marker tracks, so Hive treats this issue as covered and will not offer it for another port. " +
		"The PR has no closing keyword for this issue, so merging it will not close it; close it by hand or add `Closes #N` to the PR. " +
		"If the PR is closed without merging, the issue returns to the actionable queue."
}
