package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	queueGitLabPageSize = 100
	queueGitLabMaxPages = 50
	// queueGitLabMergeRetries bounds retries of a merge GitLab refused.
	queueGitLabMergeRetries = 3
	// queueGitLabMergeabilityPolls bounds the wait for GitLab's asynchronous check.
	queueGitLabMergeabilityPolls = 60

	glStatusMergeable  = "mergeable"
	glStatusConflict   = "conflict"
	glStatusNeedRebase = "need_rebase"
	glStatusChecking   = "checking"
	glStatusUnchecked  = "unchecked"
	glStatusPreparing  = "preparing"
)

// queueGitLab implements QueueForge for GitLab on the v4 REST API, reusing the
// gitLabForge base URL, token and HTTP client.
//
// GitLab has no endpoint that merges a commit into a branch or moves a ref, so
// both go through short-lived merge requests from scratch branches. The base is
// advanced only after checking that its tip is an ancestor of the batch
// (otherwise ErrQueueBaseMoved). With the project merge method "Fast-forward
// merge" the base lands exactly on the tested commit.
type queueGitLab struct {
	api        queueREST
	opts       QueueOptions
	retryPause time.Duration
}

func newQueueGitLab(g *gitLabForge, repo string, opts QueueOptions) *queueGitLab {
	api := queueREST{root: g.baseURL + gitLabAPIPath + "/projects/" + url.PathEscape(repo), hc: g.http}
	if g.token != "" {
		api.header, api.value = gitLabTokenHeader, g.token
	}
	return &queueGitLab{api: api, opts: opts, retryPause: queueRetryPause}
}

func (f *queueGitLab) Kind() string { return string(KindGitLab) }

func queueGitLabBranch(name string) string { return "/repository/branches/" + url.PathEscape(name) }

func (f *queueGitLab) BaseTip(ctx context.Context, base string) (string, error) {
	var b struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := f.api.get(ctx, queueGitLabBranch(base), &b); err != nil {
		return "", err
	}
	return b.Commit.ID, nil
}

func (f *queueGitLab) ListQueued(ctx context.Context, base string) ([]QueuePR, error) {
	var out []QueuePR
	for page := 1; page <= queueGitLabMaxPages; page++ {
		var mrs []struct {
			IID    int      `json:"iid"`
			Title  string   `json:"title"`
			Draft  bool     `json:"draft"`
			SHA    string   `json:"sha"`
			Labels []string `json:"labels"`
		}
		q := url.Values{"state": {"opened"}, "target_branch": {base},
			"per_page": {fmt.Sprint(queueGitLabPageSize)}, "page": {fmt.Sprint(page)}}
		if err := f.api.get(ctx, "/merge_requests?"+q.Encode(), &mrs); err != nil {
			return nil, err
		}
		for _, m := range mrs {
			if strings.HasPrefix(m.Title, queueScratchTitle) {
				continue
			}
			if pr, ok := f.opts.admit(m.IID, m.SHA, m.Labels, m.Draft); ok {
				out = append(out, pr)
			}
		}
		if len(mrs) < queueGitLabPageSize {
			break
		}
	}
	return out, nil
}

func (f *queueGitLab) createBranch(ctx context.Context, name, ref string) error {
	return f.api.send(ctx, http.MethodPost, "/repository/branches", map[string]string{"branch": name, "ref": ref})
}

func (f *queueGitLab) isAncestor(ctx context.Context, anc, desc string) (bool, error) {
	var mb struct {
		ID string `json:"id"`
	}
	q := url.Values{"refs[]": {anc, desc}}
	if err := f.api.get(ctx, "/repository/merge_base?"+q.Encode(), &mb); err != nil {
		return false, err
	}
	return mb.ID == anc, nil
}

// contains reports whether sha is already an ancestor of branch.
func (f *queueGitLab) contains(ctx context.Context, branch, sha string) (bool, error) {
	tip, err := f.BaseTip(ctx, branch)
	if err != nil {
		return false, err
	}
	return f.isAncestor(ctx, sha, tip)
}

// mergeScratch lands commit sha into target through a scratch branch and merge
// request. conflict is true when GitLab refuses the merge. With rebase set, a
// request that is not a fast-forward is rebased onto target first, which GitLab
// requires under "Fast-forward merge" to add a second member to a batch;
// landing on the base never rebases, so an untested commit cannot land.
func (f *queueGitLab) mergeScratch(ctx context.Context, target, sha, title string, rebase bool) (conflict bool, err error) {
	if in, err := f.contains(ctx, target, sha); err != nil || in {
		return false, err
	}
	scratch := queueScratchPrefix + sha[:min(len(sha), queueShaDisplayLen)]
	if err := f.createBranch(ctx, scratch, sha); err != nil && queueStatus(err) != http.StatusBadRequest {
		return false, err
	}
	defer func() { _ = f.DeleteRef(ctx, scratch) }()
	var mr struct {
		IID int `json:"iid"`
	}
	if _, err := f.api.do(ctx, http.MethodPost, "/merge_requests",
		map[string]any{"source_branch": scratch, "target_branch": target, "title": queueScratchTitle + title}, &mr); err != nil {
		return false, err
	}
	head, conflict, err := f.prepareMerge(ctx, mr.IID, rebase)
	if err != nil || conflict {
		return conflict, err
	}
	path := fmt.Sprintf("/merge_requests/%d/merge", mr.IID)
	for attempt := 0; ; attempt++ {
		err = f.api.send(ctx, http.MethodPut, path, map[string]any{"merge_commit_message": title, "sha": head})
		st := queueStatus(err)
		refused := st == http.StatusMethodNotAllowed || st == http.StatusNotAcceptable
		if !refused || attempt >= queueGitLabMergeRetries {
			return refused, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(f.retryPause):
		}
	}
}

type queueMRState struct {
	SHA           string `json:"sha"`
	Status        string `json:"detailed_merge_status"`
	MergeError    string `json:"merge_error"`
	RebaseRunning bool   `json:"rebase_in_progress"`
}

// pollMR reads the merge request until done reports true or the poll budget is
// spent, and returns the last state.
func (f *queueGitLab) pollMR(ctx context.Context, iid int, done func(queueMRState) bool) (queueMRState, error) {
	for attempt := 0; ; attempt++ {
		var mr queueMRState
		if err := f.api.get(ctx, fmt.Sprintf("/merge_requests/%d?include_rebase_in_progress=true", iid), &mr); err != nil {
			return mr, err
		}
		if done(mr) || attempt >= queueGitLabMergeabilityPolls {
			return mr, nil
		}
		select {
		case <-ctx.Done():
			return mr, ctx.Err()
		case <-time.After(f.retryPause):
		}
	}
}

func queueMergeabilityKnown(mr queueMRState) bool {
	return mr.Status != glStatusChecking && mr.Status != glStatusUnchecked && mr.Status != glStatusPreparing
}

// prepareMerge waits for GitLab's asynchronous mergeability check, rebases when
// allowed and needed, and returns the head sha to merge. conflict is true when
// the request cannot be merged because of content or because the base moved.
func (f *queueGitLab) prepareMerge(ctx context.Context, iid int, rebase bool) (head string, conflict bool, err error) {
	mr, err := f.pollMR(ctx, iid, queueMergeabilityKnown)
	if err != nil {
		return "", false, err
	}
	if mr.Status == glStatusNeedRebase && rebase {
		if err := f.api.send(ctx, http.MethodPut, fmt.Sprintf("/merge_requests/%d/rebase", iid), nil); err != nil {
			return "", false, err
		}
		settled := func(m queueMRState) bool {
			return !m.RebaseRunning && queueMergeabilityKnown(m) && (m.Status != glStatusNeedRebase || m.MergeError != "")
		}
		if mr, err = f.pollMR(ctx, iid, settled); err != nil {
			return "", false, err
		}
		if mr.MergeError != "" {
			return "", true, nil
		}
	}
	switch mr.Status {
	case glStatusMergeable:
		return mr.SHA, false, nil
	case glStatusConflict, glStatusNeedRebase:
		return "", true, nil
	}
	return "", false, fmt.Errorf("gitlab: merge request !%d cannot be merged: %s", iid, mr.Status)
}

func (f *queueGitLab) CreateTempRef(ctx context.Context, name, parent string, members []QueuePR) (string, error) {
	if err := f.createBranch(ctx, name, parent); err != nil {
		return "", err
	}
	for _, m := range members {
		conflict, err := f.mergeScratch(ctx, name, m.HeadSHA, fmt.Sprintf("Merge !%d into queue batch", m.Number), true)
		switch {
		case conflict:
			_ = f.DeleteRef(ctx, name)
			return "", &QueueConflictError{PR: m.Number}
		case err != nil:
			_ = f.DeleteRef(ctx, name)
			return "", err
		}
	}
	return f.BaseTip(ctx, name)
}

func (f *queueGitLab) RefStatus(ctx context.Context, _ string, sha string) (QueueStatus, error) {
	var ps []struct {
		ID     int    `json:"id"`
		Status string `json:"status"`
	}
	if err := f.api.get(ctx, "/pipelines?per_page="+fmt.Sprint(queueGitLabPageSize)+"&sha="+url.QueryEscape(sha), &ps); err != nil {
		return QueueStatus{}, err
	}
	// The newest pipeline that was not cancelled decides: a cancelled run is
	// not a verdict (a newer push or a retry supersedes it).
	sort.Slice(ps, func(i, j int) bool { return ps[i].ID > ps[j].ID })
	for _, p := range ps {
		switch p.Status {
		case "success", "skipped":
			return QueueStatus{State: QueueSuccess}, nil
		case "failed":
			return QueueStatus{State: QueueFailure, Detail: fmt.Sprintf("pipeline %d failed", p.ID)}, nil
		case "canceled", "canceling":
		default:
			return QueueStatus{State: QueuePending}, nil
		}
	}
	return QueueStatus{State: QueuePending}, nil
}

func (f *queueGitLab) FastForward(ctx context.Context, base, sha string) error {
	tip, err := f.BaseTip(ctx, base)
	if err != nil {
		return err
	}
	ok, err := f.isAncestor(ctx, tip, sha)
	if err != nil {
		return err
	}
	if !ok {
		return ErrQueueBaseMoved
	}
	conflict, err := f.mergeScratch(ctx, base, sha, "Land queue batch", false)
	if conflict {
		return ErrQueueBaseMoved
	}
	return err
}

func (f *queueGitLab) DeleteRef(ctx context.Context, name string) error {
	err := f.api.send(ctx, http.MethodDelete, queueGitLabBranch(name), nil)
	if queueStatus(err) == http.StatusNotFound {
		return nil
	}
	return err
}

// ListRefs anchors the search with ^ server side and filters again here, so a
// host that ignores the anchor still returns only matching names.
func (f *queueGitLab) ListRefs(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	for page := 1; page <= queueGitLabMaxPages; page++ {
		var bs []struct {
			Name string `json:"name"`
		}
		q := url.Values{"search": {"^" + prefix}, "per_page": {fmt.Sprint(queueGitLabPageSize)}, "page": {fmt.Sprint(page)}}
		if err := f.api.get(ctx, "/repository/branches?"+q.Encode(), &bs); err != nil {
			return nil, err
		}
		for _, b := range bs {
			if strings.HasPrefix(b.Name, prefix) {
				out = append(out, b.Name)
			}
		}
		if len(bs) < queueGitLabPageSize {
			break
		}
	}
	return out, nil
}

func (f *queueGitLab) Comment(ctx context.Context, iid int, body string) error {
	return f.api.send(ctx, http.MethodPost, fmt.Sprintf("/merge_requests/%d/notes", iid), map[string]string{"body": body})
}

func (f *queueGitLab) Dequeue(ctx context.Context, iid int, reason string) error {
	labels := map[string]string{"add_labels": f.opts.Failed, "remove_labels": f.opts.Queue}
	if err := f.api.send(ctx, http.MethodPut, fmt.Sprintf("/merge_requests/%d", iid), labels); err != nil {
		return err
	}
	return f.Comment(ctx, iid, queueMergeNoticePrefix+reason)
}

var _ QueueForge = (*queueGitLab)(nil)
