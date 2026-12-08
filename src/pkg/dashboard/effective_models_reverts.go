package dashboard

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// 14-day revert rate per effective-models row (hivecommons/hive#22348). A
// merged PR counts as reverted when another PR that reverts it merged within
// 14 days of the original's merge. Merged PRs younger than 14 days are left
// out of the denominator, so a recent PR cannot look clean by default: its
// revert window has not closed yet.

// effectiveModelsRevertWindow is how long after a merge a revert still counts
// against the model that produced the merge, and how old a merged PR must be
// before it enters the rate's denominator (#22348).
const effectiveModelsRevertWindow = 14 * 24 * time.Hour

// revertTitleRE matches GitHub's generated revert title, `Revert "<subject>"`.
var revertTitleRE = regexp.MustCompile(`^Revert "([^"]+)"`)

// revertedPRKeys scans the already-fetched PR list for merged revert PRs and
// maps the reverted original's repo#number key to when the earliest revert
// merged (#22348). A revert PR is a merged PR whose recorded Reverts
// reference names the original ("Reverts #N" / "Reverts owner/repo#N", parsed
// from the body at enumeration) or whose title is GitHub's
// `Revert "<original title>"` with the original in the same list. Only
// reverts that merged within window of the original's merge are recorded.
// Direct-to-main revert commits and follow-up bug issues are not visible in
// PR data; they are a noted limit of this detection, not a zero.
func revertedPRKeys(prs []ghpkg.PullRequest, window time.Duration) map[string]time.Time {
	mergedAt := map[string]time.Time{}
	byRepoTitle := map[string][]ghpkg.PullRequest{}
	for _, pr := range prs {
		if pr.MergedAt.IsZero() {
			continue
		}
		key := effectivePRKey(effectivePRRepo(pr), pr.Number)
		mergedAt[key] = pr.MergedAt
		titleKey := strings.ToLower(effectivePRRepo(pr)) + "\x00" + strings.TrimSpace(pr.Title)
		byRepoTitle[titleKey] = append(byRepoTitle[titleKey], pr)
	}
	out := map[string]time.Time{}
	for _, pr := range prs {
		if pr.MergedAt.IsZero() {
			continue
		}
		key := revertTargetKey(pr, byRepoTitle)
		if key == "" || key == effectivePRKey(effectivePRRepo(pr), pr.Number) {
			continue
		}
		orig, ok := mergedAt[key]
		if !ok || pr.MergedAt.Before(orig) || pr.MergedAt.Sub(orig) > window {
			continue
		}
		if prev, ok := out[key]; ok && !pr.MergedAt.Before(prev) {
			continue
		}
		out[key] = pr.MergedAt
	}
	return out
}

// revertTargetKey returns the repo#number key of the PR a revert PR reverts:
// its recorded Reverts reference when present, else a same-repo merged PR
// whose title the revert title quotes. "" when the PR reverts nothing this
// list can name.
func revertTargetKey(pr ghpkg.PullRequest, byRepoTitle map[string][]ghpkg.PullRequest) string {
	if n, slug, ok := parseRevertsReference(pr.Reverts); ok {
		if slug == "" || !strings.Contains(slug, "/") {
			slug = effectivePRRepo(pr)
		}
		return effectivePRKey(slug, n)
	}
	if m := revertTitleRE.FindStringSubmatch(strings.TrimSpace(pr.Title)); m != nil {
		titleKey := strings.ToLower(effectivePRRepo(pr)) + "\x00" + strings.TrimSpace(m[1])
		for _, orig := range byRepoTitle[titleKey] {
			if orig.Number != pr.Number {
				return effectivePRKey(effectivePRRepo(orig), orig.Number)
			}
		}
	}
	return ""
}

// parseRevertsReference splits a recorded Reverts reference ("#N" or
// "owner/repo#N") into its number and repository slug.
func parseRevertsReference(ref string) (n int, slug string, ok bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return 0, "", false
	}
	i := strings.LastIndex(ref, "#")
	if i < 0 {
		return 0, "", false
	}
	n, err := strconv.Atoi(ref[i+1:])
	if err != nil || n <= 0 {
		return 0, "", false
	}
	return n, strings.TrimSpace(ref[:i]), true
}
