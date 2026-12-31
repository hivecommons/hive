package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
)

// promotionMergeParents is how many parents the one commit a promotion may
// add has: the target it starts from and the source it brings in.
const promotionMergeParents = 2

// PromotionCarriesOnlySource reports whether pr, which rule names, is exempt
// from the workflow-file fence: it brings nothing to the files at paths that
// did not already land on rule.Source, and rule.Source's pull-request
// protection requires at least one approving review. All must hold, read
// from GitHub now:
//
//   - rule.Source takes changes only through a pull request
//     (promotionSourceProtection) whose approving-review requirement is one
//     or more: a source that requires zero approvals lets a workflow edit
//     land with nobody approving it, so the promotion would carry it through
//     the fence the edit never passed (hivecommons/hive#28621);
//   - every commit pr brings is on rule.Source, or the only one that is not
//     is the head itself, a merge of a commit on rule.Source into a commit on
//     rule.Target that leaves each of paths exactly as it is on the source
//     side. A merge commit can carry edits of its own, so its files are
//     compared and not assumed.
//
// Any other head is false: one more commit on the promotion branch, a commit
// that only copies the source's tree, a merge that changed one of paths, a
// source that requires no approving review. A failed read is false with the
// error. The note names which of those cases the answer rested on, for the
// hold or release record: the source's approval requirement when it is
// exempt, the zero-approval source when that is what kept the fence, and ""
// when the head's own content did.
func PromotionCarriesOnlySource(ctx context.Context, client *gh.Client, owner, repo string, pr *gh.PullRequest, rule config.PromotionRule, paths []string) (exempt bool, note string, err error) {
	rule = rule.Normalized()
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	if client == nil || head == "" || rule.Source == "" || rule.Target == "" {
		return false, "", nil
	}
	ctx = WithRESTCaller(ctx, "hive:promotion_check")
	source, _, err := client.Repositories.GetBranch(ctx, owner, repo, rule.Source, 0)
	if err != nil {
		return false, "", fmt.Errorf("reading branch %s: %w", rule.Source, err)
	}
	tip := strings.TrimSpace(source.GetCommit().GetSHA())
	if tip == "" {
		return false, "", fmt.Errorf("branch %s reported no tip commit", rule.Source)
	}
	protection, required, err := promotionSourceProtection(ctx, client, owner, repo, rule.Source, source)
	if protection == "" {
		return false, "", err
	}
	sourceApprovals := fmt.Sprintf("the source branch %s requires %d approving review(s) (%s)", rule.Source, required, protection)
	if required < 1 {
		// Fail closed: the premise of the exemption — the workflow edit
		// passed this fence on its way into the source — does not hold when
		// the source's protection requires no approving review.
		return false, "the source branch " + rule.Source + " requires no approving review (" + protection + ")", nil
	}
	onSource, err := commitIsOn(ctx, client, owner, repo, tip, head)
	if err != nil {
		return false, "", err
	}
	if onSource {
		return true, sourceApprovals, nil
	}
	commit, _, err := client.Git.GetCommit(ctx, owner, repo, head)
	if err != nil {
		return false, "", fmt.Errorf("reading the head commit %s: %w", shortPromotionSHA(head), err)
	}
	if len(commit.Parents) != promotionMergeParents {
		return false, "", nil
	}
	target, _, err := client.Repositories.GetBranch(ctx, owner, repo, rule.Target, 0)
	if err != nil {
		return false, "", fmt.Errorf("reading branch %s: %w", rule.Target, err)
	}
	targetTip := strings.TrimSpace(target.GetCommit().GetSHA())
	if targetTip == "" {
		return false, "", fmt.Errorf("branch %s reported no tip commit", rule.Target)
	}
	for i := range commit.Parents {
		fromSource, fromTarget := commit.Parents[i].GetSHA(), commit.Parents[1-i].GetSHA()
		if on, err := commitIsOn(ctx, client, owner, repo, tip, fromSource); err != nil {
			return false, "", err
		} else if !on {
			continue
		}
		if on, err := commitIsOn(ctx, client, owner, repo, targetTip, fromTarget); err != nil {
			return false, "", err
		} else if !on {
			continue
		}
		carries, err := samePathBlobs(ctx, client, owner, repo, fromSource, head, paths)
		if carries {
			return true, sourceApprovals, nil
		}
		return false, "", err
	}
	return false, "", nil
}

// commitIsOn reports whether sha is tip or one of its ancestors.
func commitIsOn(ctx context.Context, client *gh.Client, owner, repo, tip, sha string) (bool, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return false, nil
	}
	if strings.EqualFold(sha, tip) {
		return true, nil
	}
	cmp, _, err := client.Repositories.CompareCommits(ctx, owner, repo, tip, sha, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return false, fmt.Errorf("comparing %s...%s: %w", shortPromotionSHA(tip), shortPromotionSHA(sha), err)
	}
	status := strings.ToLower(strings.TrimSpace(cmp.GetStatus()))
	return cmp.AheadBy != nil && cmp.GetAheadBy() == 0 && (status == "behind" || status == "identical"), nil
}

// samePathBlobs reports whether every path is the same file, or absent, at
// both commits.
func samePathBlobs(ctx context.Context, client *gh.Client, owner, repo, a, b string, paths []string) (bool, error) {
	if len(paths) == 0 {
		return false, nil
	}
	listed := map[string]map[string]string{}
	blob := func(ref, file string) (string, error) {
		dir := path.Dir(file)
		key := ref + ":" + dir
		if _, ok := listed[key]; !ok {
			entries, err := directoryBlobs(ctx, client, owner, repo, ref, dir)
			if err != nil {
				return "", err
			}
			listed[key] = entries
		}
		return listed[key][file], nil
	}
	for _, file := range paths {
		one, err := blob(a, file)
		if err != nil {
			return false, err
		}
		two, err := blob(b, file)
		if err != nil {
			return false, err
		}
		if one != two {
			return false, nil
		}
	}
	return true, nil
}

// directoryBlobs maps each entry of dir at ref to its git object; a directory
// that does not exist there has none.
func directoryBlobs(ctx context.Context, client *gh.Client, owner, repo, ref, dir string) (map[string]string, error) {
	_, entries, _, err := client.Repositories.GetContents(ctx, owner, repo, dir, &gh.RepositoryContentGetOptions{Ref: ref})
	if err != nil {
		var refused *gh.ErrorResponse
		if errors.As(err, &refused) && refused.Response != nil && refused.Response.StatusCode == http.StatusNotFound {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("listing %s at %s: %w", dir, shortPromotionSHA(ref), err)
	}
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		// The mode is not listed; the type keeps a symlink apart from a file.
		out[e.GetPath()] = e.GetType() + ":" + e.GetSHA()
	}
	return out, nil
}
