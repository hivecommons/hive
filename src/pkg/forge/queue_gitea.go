package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	queueGiteaPageSize     = 50
	queueGiteaMaxPages     = 100
	queueGiteaMergeRetries = 10
	queueRetryPause        = 500 * time.Millisecond
	queueFailedColor       = "#e11d21"
)

// queueGitea implements QueueForge for Gitea and Forgejo on the v1 REST API,
// reusing the giteaForge base URL, token and HTTP client.
//
// Neither host has a "merge two commits" or "move a ref" endpoint, so both are
// driven through short-lived pull requests from scratch branches: a member is
// merged into the temporary branch with the "merge" style (a refused merge is a
// conflict), and the base is advanced with "fast-forward-only", which the host
// refuses when the base moved. Mergeability is computed asynchronously, so a
// 405 on merge is retried briefly before it counts as a conflict.
type queueGitea struct {
	kind       string
	api        queueREST
	opts       QueueOptions
	retryPause time.Duration
}

func newQueueGitea(g *giteaForge, kind, repo string, opts QueueOptions) *queueGitea {
	api := queueREST{root: g.baseURL + giteaAPIPath + "/repos/" + repo, hc: g.http}
	if g.token != "" {
		api.header, api.value = giteaAuthHeader, giteaTokenScheme+g.token
	}
	return &queueGitea{kind: kind, api: api, opts: opts, retryPause: queueRetryPause}
}

func (f *queueGitea) Kind() string { return f.kind }

func queueBranchPath(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func (f *queueGitea) BaseTip(ctx context.Context, base string) (string, error) {
	var b struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := f.api.get(ctx, "/branches/"+queueBranchPath(base), &b); err != nil {
		return "", err
	}
	return b.Commit.ID, nil
}

func queueIsWIP(title string) bool {
	t := strings.ToLower(title)
	return strings.HasPrefix(t, "wip:") || strings.HasPrefix(t, "draft:") || strings.HasPrefix(t, "[wip]")
}

func (f *queueGitea) ListQueued(ctx context.Context, base string) ([]QueuePR, error) {
	var out []QueuePR
	for page := 1; page <= queueGiteaMaxPages; page++ {
		var prs []struct {
			Number int    `json:"number"`
			Title  string `json:"title"`
			Draft  bool   `json:"draft"`
			Head   struct {
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
			Labels []struct {
				Name string `json:"name"`
			} `json:"labels"`
		}
		q := url.Values{"state": {giteaStateOpen}, "limit": {fmt.Sprint(queueGiteaPageSize)}, "page": {fmt.Sprint(page)}}
		if err := f.api.get(ctx, "/pulls?"+q.Encode(), &prs); err != nil {
			return nil, err
		}
		for _, p := range prs {
			if p.Base.Ref != base || strings.HasPrefix(p.Title, queueScratchTitle) {
				continue
			}
			names := make([]string, len(p.Labels))
			for i, l := range p.Labels {
				names[i] = l.Name
			}
			pr, ok := f.opts.admit(p.Number, p.Head.SHA, names, p.Draft || queueIsWIP(p.Title))
			if !ok {
				continue
			}
			// The host does not mark a member merged when the queue lands a
			// batch containing its head, so ask whether base already has it.
			landed, err := f.contained(ctx, base, p.Head.SHA)
			if err != nil {
				return nil, err
			}
			if !landed {
				out = append(out, pr)
			}
		}
		if len(prs) < queueGiteaPageSize {
			break
		}
	}
	return out, nil
}

func (f *queueGitea) contained(ctx context.Context, base, sha string) (bool, error) {
	var cmp struct {
		TotalCommits int `json:"total_commits"`
	}
	if err := f.api.get(ctx, "/compare/"+queueBranchPath(base)+"..."+sha, &cmp); err != nil {
		return false, err
	}
	return cmp.TotalCommits == 0, nil
}

func (f *queueGitea) createBranch(ctx context.Context, name, from string) error {
	return f.api.send(ctx, http.MethodPost, "/branches", map[string]string{"new_branch_name": name, "old_ref_name": from})
}

// mergeScratch lands commit sha into target through a scratch branch and pull
// request, and returns the host status of the merge call (0 on success).
func (f *queueGitea) mergeScratch(ctx context.Context, target, sha, style, title string) (int, error) {
	scratch := queueScratchPrefix + sha[:min(len(sha), queueShaDisplayLen)] + "-" + style
	if err := f.createBranch(ctx, scratch, sha); err != nil && queueStatus(err) != http.StatusConflict {
		return 0, err
	}
	defer func() { _ = f.DeleteRef(ctx, scratch) }()
	var pr struct {
		Number int `json:"number"`
	}
	_, err := f.api.do(ctx, http.MethodPost, "/pulls", map[string]string{"head": scratch, "base": target, "title": queueScratchTitle + title}, &pr)
	switch queueStatus(err) {
	case 0:
	case http.StatusUnprocessableEntity, http.StatusConflict:
		return http.StatusNoContent, nil // nothing to merge: already contained
	default:
		return 0, err
	}
	for attempt := 0; ; attempt++ {
		err = f.api.send(ctx, http.MethodPost, fmt.Sprintf("/pulls/%d/merge", pr.Number), map[string]any{"Do": style, "MergeTitleField": title})
		st := queueStatus(err)
		if err == nil || st != http.StatusMethodNotAllowed || attempt >= queueGiteaMergeRetries {
			return st, err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(f.retryPause):
		}
	}
}

func (f *queueGitea) CreateTempRef(ctx context.Context, name, parent string, members []QueuePR) (string, error) {
	if err := f.createBranch(ctx, name, parent); err != nil {
		return "", err
	}
	for _, m := range members {
		st, err := f.mergeScratch(ctx, name, m.HeadSHA, "merge", fmt.Sprintf("Merge #%d into queue batch", m.Number))
		switch {
		case st == http.StatusMethodNotAllowed || st == http.StatusConflict:
			_ = f.DeleteRef(ctx, name)
			return "", &QueueConflictError{PR: m.Number}
		case err != nil:
			_ = f.DeleteRef(ctx, name)
			return "", err
		}
	}
	return f.BaseTip(ctx, name)
}

func (f *queueGitea) RefStatus(ctx context.Context, _ string, sha string) (QueueStatus, error) {
	var cs struct {
		Statuses []struct {
			Context string `json:"context"`
			Status  string `json:"status"`
			State   string `json:"state"`
		} `json:"statuses"`
	}
	if err := f.api.get(ctx, "/commits/"+sha+"/status", &cs); err != nil {
		return QueueStatus{}, err
	}
	seen := map[string]bool{}
	pending := false
	for _, s := range cs.Statuses {
		state := s.Status
		if state == "" {
			state = s.State
		}
		seen[s.Context] = true
		switch state {
		case "failure", "error":
			return QueueStatus{State: QueueFailure, Detail: s.Context + " " + state}, nil
		case "success", "warning":
		default:
			pending = true
		}
	}
	for _, r := range f.opts.RequiredChecks {
		pending = pending || !seen[r]
	}
	if pending || len(seen) == 0 {
		return QueueStatus{State: QueuePending}, nil
	}
	return QueueStatus{State: QueueSuccess}, nil
}

func (f *queueGitea) FastForward(ctx context.Context, base, sha string) error {
	st, err := f.mergeScratch(ctx, base, sha, "fast-forward-only", "Land queue batch")
	if st == http.StatusMethodNotAllowed || st == http.StatusConflict || divergedFastForward(err) {
		return ErrQueueBaseMoved
	}
	return err
}

// divergedFastForward reports the refusal a live host sends as HTTP 500 when
// the base moved: "Merge DivergingFastForwardOnly Error".
func divergedFastForward(err error) bool {
	var ae *queueAPIError
	return errors.As(err, &ae) && strings.Contains(ae.Body, "DivergingFastForwardOnly")
}

func (f *queueGitea) DeleteRef(ctx context.Context, name string) error {
	err := f.api.send(ctx, http.MethodDelete, "/branches/"+queueBranchPath(name), nil)
	switch queueStatus(err) {
	case http.StatusNotFound, http.StatusUnprocessableEntity:
		return nil
	case http.StatusInternalServerError:
		// A live host answers 500 "object does not exist" for a branch that is
		// already gone; confirm before treating it as success.
		if gerr := f.api.get(ctx, "/branches/"+queueBranchPath(name), nil); queueStatus(gerr) == http.StatusNotFound {
			return nil
		}
	}
	return err
}

// ListRefs reads every page of branches: the v1 API has no prefix filter.
func (f *queueGitea) ListRefs(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	for page := 1; page <= queueGiteaMaxPages; page++ {
		var bs []struct {
			Name string `json:"name"`
		}
		q := url.Values{"limit": {fmt.Sprint(queueGiteaPageSize)}, "page": {fmt.Sprint(page)}}
		if err := f.api.get(ctx, "/branches?"+q.Encode(), &bs); err != nil {
			return nil, err
		}
		for _, b := range bs {
			if strings.HasPrefix(b.Name, prefix) {
				out = append(out, b.Name)
			}
		}
		if len(bs) < queueGiteaPageSize {
			break
		}
	}
	return out, nil
}

func (f *queueGitea) Comment(ctx context.Context, number int, body string) error {
	return f.api.send(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/comments", number), map[string]string{"body": body})
}

// labelID resolves a label name, creating it when create is set.
func (f *queueGitea) labelID(ctx context.Context, name string, create bool) (int64, bool, error) {
	for page := 1; page <= queueGiteaMaxPages; page++ {
		var ls []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		}
		if err := f.api.get(ctx, fmt.Sprintf("/labels?limit=%d&page=%d", queueGiteaPageSize, page), &ls); err != nil {
			return 0, false, err
		}
		for _, l := range ls {
			if l.Name == name {
				return l.ID, true, nil
			}
		}
		if len(ls) < queueGiteaPageSize {
			break
		}
	}
	if !create {
		return 0, false, nil
	}
	var l struct {
		ID int64 `json:"id"`
	}
	if _, err := f.api.do(ctx, http.MethodPost, "/labels", map[string]string{"name": name, "color": queueFailedColor}, &l); err != nil {
		return 0, false, err
	}
	return l.ID, true, nil
}

func (f *queueGitea) Dequeue(ctx context.Context, number int, reason string) error {
	failed, _, err := f.labelID(ctx, f.opts.Failed, true)
	if err != nil {
		return err
	}
	if err := f.api.send(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/labels", number), map[string][]int64{"labels": {failed}}); err != nil {
		return err
	}
	id, ok, err := f.labelID(ctx, f.opts.Queue, false)
	if err != nil {
		return err
	}
	if ok {
		err := f.api.send(ctx, http.MethodDelete, fmt.Sprintf("/issues/%d/labels/%d", number, id), nil)
		if err != nil && queueStatus(err) != http.StatusNotFound {
			return err
		}
	}
	return f.Comment(ctx, number, queueMergeNoticePrefix+reason)
}

var _ QueueForge = (*queueGitea)(nil)
