package forge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// gtChangedFile is one entry of GET /repos/{owner}/{repo}/pulls/{n}/files.
type gtChangedFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
}

// glMergeRequestDiff is one entry of GET
// /projects/:id/merge_requests/:iid/diffs.
type glMergeRequestDiff struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
}

// changedPathSet collects distinct non-empty paths in first-seen order.
type changedPathSet struct {
	seen map[string]bool
	out  []string
}

func (s *changedPathSet) add(paths ...string) {
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	for _, p := range paths {
		if p == "" || s.seen[p] {
			continue
		}
		s.seen[p] = true
		s.out = append(s.out, p)
	}
}

// list returns the collected paths as a non-nil slice.
func (s *changedPathSet) list() []string {
	if s.out == nil {
		return []string{}
	}
	return s.out
}

// ChangedFiles lists a pull request's files via GET
// /repos/{owner}/{repo}/pulls/{n}/files, paging until a short page and
// failing rather than returning a partial list when the cap is reached.
func (f *giteaForge) ChangedFiles(ctx context.Context, repo string, number int, headSHA string) ([]string, error) {
	if number <= 0 {
		return nil, fmt.Errorf("%s: changed files: pull request number must be > 0 (got %d)", f.label, number)
	}
	owner, name := f.ownerRepo(repo)
	slug := owner + "/" + name
	endpoint := fmt.Sprintf("/repos/%s/%s/pulls/%d/files", url.PathEscape(owner), url.PathEscape(name), number)
	q := url.Values{"limit": {strconv.Itoa(giteaPerPage)}}
	var set changedPathSet
	complete := false
	for page := 1; page <= giteaMaxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var files []gtChangedFile
		if err := f.getJSON(ctx, endpoint, q, &files); err != nil {
			return nil, fmt.Errorf("%s: changed files of %q#%d: %w", f.label, slug, number, err)
		}
		if files == nil {
			return nil, fmt.Errorf("%s: changed files of %q#%d: listing is not an array", f.label, slug, number)
		}
		for _, fl := range files {
			if fl.Filename == "" {
				return nil, fmt.Errorf("%s: changed files of %q#%d: entry has no filename", f.label, slug, number)
			}
			set.add(fl.PreviousFilename, fl.Filename)
		}
		if len(files) < giteaPerPage {
			complete = true
			break
		}
	}
	if !complete {
		return nil, fmt.Errorf("%s: changed files of %q#%d: listing exceeded %d pages", f.label, slug, number, giteaMaxPages)
	}
	if headSHA != "" {
		pr, err := f.getPull(ctx, owner, name, number)
		if err != nil {
			return nil, fmt.Errorf("%s: changed files of %q#%d: read head: %w", f.label, slug, number, err)
		}
		if !strings.EqualFold(pr.Head.SHA, headSHA) {
			return nil, fmt.Errorf("%w: %s pull request %q#%d head is %q, not %q", ErrConflict, f.label, slug, number, pr.Head.SHA, headSHA)
		}
	}
	return set.list(), nil
}

// ChangedFiles lists a merge request's files via GET
// /projects/:id/merge_requests/:iid/diffs, following X-Next-Page and failing
// rather than returning a partial list when the listing is cut short.
func (f *gitLabForge) ChangedFiles(ctx context.Context, repo string, number int, headSHA string) ([]string, error) {
	if number <= 0 {
		return nil, fmt.Errorf("gitlab: changed files: merge request number must be > 0 (got %d)", number)
	}
	slug := f.projectSlug(repo)
	mrEndpoint := fmt.Sprintf("/projects/%s/merge_requests/%d", url.PathEscape(slug), number)
	endpoint := mrEndpoint + "/diffs"
	q := url.Values{"per_page": {strconv.Itoa(gitLabPerPage)}}
	var set changedPathSet
	complete := false
	page := 1
	for range gitLabMaxPages {
		q.Set("page", strconv.Itoa(page))
		body, nextHeader, err := f.getRaw(ctx, endpoint, q)
		if err != nil {
			return nil, fmt.Errorf("gitlab: changed files of %q!%d: %w", slug, number, err)
		}
		next, err := parseGitLabNextPage(nextHeader)
		if err != nil {
			return nil, err
		}
		var diffs []glMergeRequestDiff
		if err := json.Unmarshal(body, &diffs); err != nil {
			return nil, fmt.Errorf("gitlab: decoding diffs of %q!%d: %w", slug, number, err)
		}
		if diffs == nil {
			return nil, fmt.Errorf("gitlab: changed files of %q!%d: listing is not an array", slug, number)
		}
		for _, d := range diffs {
			if d.OldPath == "" && d.NewPath == "" {
				return nil, fmt.Errorf("gitlab: changed files of %q!%d: entry has no path", slug, number)
			}
			set.add(d.OldPath, d.NewPath)
		}
		if next == 0 {
			if len(diffs) < gitLabPerPage {
				complete = true
				break
			}
			// Some deployments omit pagination headers. A full page is not
			// evidence that the listing ended, so probe the next page.
			next = page + 1
		}
		if next <= page {
			return nil, fmt.Errorf("gitlab: diffs pagination did not advance from page %d to %d", page, next)
		}
		page = next
	}
	if !complete {
		return nil, fmt.Errorf("gitlab: changed files of %q!%d: listing exceeded %d pages", slug, number, gitLabMaxPages)
	}
	if headSHA != "" {
		var mr glMergeRequest
		if err := f.getJSON(ctx, mrEndpoint, nil, &mr); err != nil {
			return nil, fmt.Errorf("gitlab: changed files of %q!%d: read head: %w", slug, number, err)
		}
		if !strings.EqualFold(mr.SHA, headSHA) {
			return nil, fmt.Errorf("%w: gitlab merge request %q!%d head is %q, not %q", ErrConflict, slug, number, mr.SHA, headSHA)
		}
	}
	return set.list(), nil
}

var _ ChangedFilesLister = (*giteaForge)(nil)
var _ ChangedFilesLister = (*forgejoForge)(nil)
var _ ChangedFilesLister = (*gitLabForge)(nil)
