package automerge

import (
	"context"
	"strconv"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/proverlap"
)

// Early head comparison (hivecommons/hive#26250).
//
// The merge train orders pull requests once they are merge-ready. To say
// earlier which open pull requests will collide, every listed head is
// reported to a PROverlapRecorder, and the file list of a head the recorder
// does not know is read once: the same GET /pulls/{n}/files the planner
// makes, whose answer both share through the planner's per-head cache. The
// comparison itself is the recorder's, in memory; nothing here reads one
// pull request because of another, and nothing here changes what a lane
// merges, updates or holds.

// PROverlapPolicy is the live auto_merge.pr_overlap.* policy.
type PROverlapPolicy struct {
	Enabled bool
	// MaxFileReadsPerPass bounds the file-list reads one lane pass spends in
	// one repository on heads not yet compared. A head past the budget is
	// read on a later pass.
	MaxFileReadsPerPass int
}

// DefaultPROverlapMaxFileReadsPerPass mirrors
// config.DefaultPROverlapMaxFileReadsPerPass.
const DefaultPROverlapMaxFileReadsPerPass = 10

// DefaultPROverlapPolicy is the policy without an Options.PROverlap hook.
var DefaultPROverlapPolicy = PROverlapPolicy{Enabled: true, MaxFileReadsPerPass: DefaultPROverlapMaxFileReadsPerPass}

// PROverlapRecorder receives every listed head and the file lists read for
// them (pkg/proverlap.Store satisfies it).
type PROverlapRecorder interface {
	// Sight notes that the pull request is open at sha and reports whether
	// that head's file list is already recorded.
	Sight(repo string, number int, sha string) (known bool)
	// Observe records one head's file list.
	Observe(head proverlap.Head)
}

// prOverlapPolicyNow reads the live policy.
func (c *Engine) prOverlapPolicyNow() PROverlapPolicy {
	if c == nil || c.prOverlapPolicy == nil {
		return DefaultPROverlapPolicy
	}
	p := c.prOverlapPolicy()
	if p.MaxFileReadsPerPass <= 0 {
		p.MaxFileReadsPerPass = DefaultPROverlapMaxFileReadsPerPass
	}
	return p
}

// observePROverlap reports every pull request of prs to the recorder and
// reads the file list of those whose head it does not know, at most the
// policy's budget of reads per call. A head the planner already read this
// process costs no read and no budget.
func (c *Engine) observePROverlap(ctx context.Context, displayRepo, owner, repo string, prs []*gh.PullRequest) {
	if c == nil || c.prOverlap == nil || c.gh == nil {
		return
	}
	policy := c.prOverlapPolicyNow()
	if !policy.Enabled {
		return
	}
	fullRepo := owner + "/" + repo
	budget := policy.MaxFileReadsPerPass
	for _, pr := range prs {
		if pr == nil || pr.GetNumber() <= 0 || pr.GetHead() == nil || pr.GetHead().GetSHA() == "" {
			continue
		}
		number, sha := pr.GetNumber(), pr.GetHead().GetSHA()
		if c.prOverlap.Sight(fullRepo, number, sha) {
			continue
		}
		entry, cached := c.mergeTrainCachedFiles(owner, repo, number, sha)
		if !cached {
			if budget <= 0 {
				continue
			}
			budget--
			var err error
			if entry, err = c.mergeTrainHeadFiles(ctx, owner, repo, number, sha); err != nil {
				c.debug("pr overlap: could not list PR files; compared on a later pass", "repo", displayRepo, "pr", number, "error", err)
				continue
			}
		}
		c.prOverlap.Observe(proverlap.Head{Repo: fullRepo, Number: number, Base: pr.GetBase().GetRef(), SHA: sha, Files: entry.changes, Truncated: entry.truncated})
	}
}

// mergeTrainFilesKey keys the planner's file cache: one entry per PR.
func mergeTrainFilesKey(owner, repo string, number int) string {
	return owner + "/" + repo + "#" + strconv.Itoa(number)
}

// mergeTrainCachedFiles returns the planner's cached file list of a head.
func (c *Engine) mergeTrainCachedFiles(owner, repo string, number int, headSHA string) (mergeTrainFilesEntry, bool) {
	c.mergeTrainMu.Lock()
	defer c.mergeTrainMu.Unlock()
	e, ok := c.mergeTrainFilesCache[mergeTrainFilesKey(owner, repo, number)]
	return e, ok && e.sha == headSHA
}

// mergeTrainHeadFiles lists a PR's changed paths and their base-side line
// ranges, cached by head SHA.
func (c *Engine) mergeTrainHeadFiles(ctx context.Context, owner, repo string, number int, headSHA string) (mergeTrainFilesEntry, error) {
	if e, ok := c.mergeTrainCachedFiles(owner, repo, number, headSHA); ok {
		return e, nil
	}
	entry := mergeTrainFilesEntry{sha: headSHA}
	opts := &gh.ListOptions{PerPage: 100}
	for page := 0; page < mergeTrainFilesPages; page++ {
		list, resp, err := c.gh.PullRequests.ListFiles(hgithub.WithRESTCaller(ctx, "hive:automerge_merge_train"), owner, repo, number, opts)
		if err != nil {
			return mergeTrainFilesEntry{}, err
		}
		for _, f := range list {
			if name := f.GetFilename(); name != "" {
				entry.files = append(entry.files, name)
				ranges, known := proverlap.PatchRanges(f.GetPatch())
				entry.changes = append(entry.changes, proverlap.FileChange{Path: name, Ranges: ranges, RangesKnown: known})
			}
			if prev := f.GetPreviousFilename(); prev != "" {
				// The old path of a rename goes away whole; which of its
				// lines another head changes is not in this patch.
				entry.files = append(entry.files, prev)
				entry.changes = append(entry.changes, proverlap.FileChange{Path: prev})
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
		entry.truncated = page == mergeTrainFilesPages-1
	}
	c.mergeTrainMu.Lock()
	if c.mergeTrainFilesCache == nil {
		c.mergeTrainFilesCache = map[string]mergeTrainFilesEntry{}
	}
	c.mergeTrainFilesCache[mergeTrainFilesKey(owner, repo, number)] = entry
	c.mergeTrainMu.Unlock()
	return entry, nil
}
