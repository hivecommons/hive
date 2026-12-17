package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	queueGitHubPerPage  = 100
	queueGitHubMaxPages = 50
	queueGitHubRefHeads = "refs/heads/"
	queueGitHubDefault  = "https://api.github.com"
	queueGitHubTimeout  = 30 * time.Second
)

// queueGitHub implements QueueForge for github.com and GitHub Enterprise Server
// on the plain REST API: temporary branches, the merges API, commit statuses
// and check runs, and a non-force ref update. It does not use the native merge
// queue or merge_group, so it works where those are unavailable.
//
// The queue's identity needs push access to the base branch (a ruleset bypass
// actor or an unprotected base). Merging is by merge commit, so PR heads stay
// ancestors of base and authorship, DCO trailers and the merged state survive.
type queueGitHub struct {
	api  queueREST
	repo string
	opts QueueOptions
}

func newQueueGitHub(g *gitHubForge, repo string, opts QueueOptions) *queueGitHub {
	root := strings.TrimRight(g.apiURL, "/")
	if root == "" {
		root = queueGitHubDefault
	}
	api := queueREST{root: root + "/repos/" + repo, hc: &http.Client{Timeout: queueGitHubTimeout}}
	if g.token != "" {
		api.header, api.value = "Authorization", "Bearer "+g.token
	}
	return &queueGitHub{api: api, repo: repo, opts: opts}
}

func (g *queueGitHub) Kind() string { return string(KindGitHub) }

func (g *queueGitHub) BaseTip(ctx context.Context, base string) (string, error) {
	var r struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := g.api.get(ctx, "/git/ref/heads/"+base, &r); err != nil {
		return "", err
	}
	return r.Object.SHA, nil
}

// excluded reports whether a PR must stay out of the queue.
func (g *queueGitHub) excluded(headRef string, sameRepo bool) bool {
	return (!sameRepo && !g.opts.AllowForks) || g.opts.excludedBranch(headRef)
}

func (g *queueGitHub) ListQueued(ctx context.Context, base string) ([]QueuePR, error) {
	var out []QueuePR
	for page := 1; page <= queueGitHubMaxPages; page++ {
		var prs []struct {
			Number int  `json:"number"`
			Draft  bool `json:"draft"`
			Head   struct {
				SHA  string `json:"sha"`
				Ref  string `json:"ref"`
				Repo *struct {
					FullName string `json:"full_name"`
				} `json:"repo"`
			} `json:"head"`
			Labels []struct {
				Name string `json:"name"`
			} `json:"labels"`
		}
		q := url.Values{"state": {"open"}, "base": {base}, "per_page": {fmt.Sprint(queueGitHubPerPage)}, "page": {fmt.Sprint(page)}}
		if err := g.api.get(ctx, "/pulls?"+q.Encode(), &prs); err != nil {
			return nil, err
		}
		for _, p := range prs {
			if g.excluded(p.Head.Ref, p.Head.Repo != nil && strings.EqualFold(p.Head.Repo.FullName, g.repo)) {
				continue
			}
			names := make([]string, len(p.Labels))
			for i, l := range p.Labels {
				names[i] = l.Name
			}
			if pr, ok := g.opts.admit(p.Number, p.Head.SHA, names, p.Draft); ok {
				out = append(out, pr)
			}
		}
		if len(prs) < queueGitHubPerPage {
			break
		}
	}
	return out, nil
}

func (g *queueGitHub) CreateTempRef(ctx context.Context, name, parent string, members []QueuePR) (string, error) {
	if err := g.api.send(ctx, http.MethodPost, "/git/refs", map[string]string{"ref": queueGitHubRefHeads + name, "sha": parent}); err != nil {
		return "", err
	}
	tip := parent
	for _, m := range members {
		var r struct {
			SHA string `json:"sha"`
		}
		code, err := g.api.do(ctx, http.MethodPost, "/merges", map[string]string{
			"base": name, "head": m.HeadSHA, "commit_message": fmt.Sprintf("Merge #%d into queue batch", m.Number),
		}, &r)
		switch {
		case queueStatus(err) == http.StatusConflict:
			_ = g.DeleteRef(ctx, name)
			return "", &QueueConflictError{PR: m.Number}
		case err != nil:
			_ = g.DeleteRef(ctx, name)
			return "", err
		case code == http.StatusCreated:
			tip = r.SHA
		}
		// 204: head already contained; tip unchanged.
	}
	return tip, nil
}

func (g *queueGitHub) RefStatus(ctx context.Context, _ string, sha string) (QueueStatus, error) {
	var cs struct {
		Statuses []struct {
			Context string `json:"context"`
			State   string `json:"state"`
		} `json:"statuses"`
	}
	if err := g.api.get(ctx, "/commits/"+sha+"/status", &cs); err != nil {
		return QueueStatus{}, err
	}
	var cr struct {
		CheckRuns []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			CheckSuite struct {
				ID int64 `json:"id"`
			} `json:"check_suite"`
		} `json:"check_runs"`
	}
	if err := g.api.get(ctx, "/commits/"+sha+"/check-runs?per_page="+fmt.Sprint(queueGitHubPerPage), &cr); err != nil {
		return QueueStatus{}, err
	}
	seen := map[string]bool{}
	pending := false
	for _, s := range cs.Statuses {
		seen[s.Context] = true
		switch s.State {
		case "failure", "error":
			return QueueStatus{State: QueueFailure, Detail: s.Context + " " + s.State}, nil
		case "pending":
			pending = true
		}
	}
	// Several workflow runs can report one check name on a commit: a stacked
	// batch ref is created at its parent's commit, which starts (and then
	// cancels) a second run there. A cancelled run is not a verdict.
	type verdict struct{ ok, cancelled, running bool }
	byName := map[string]*verdict{}
	// A run cancelled by its concurrency group still reports its always() jobs
	// as failed, so a failure only counts when its whole workflow run (check
	// suite) finished and was not cancelled.
	var suites map[int64]string
	for _, c := range cr.CheckRuns {
		seen[c.Name] = true
		v := byName[c.Name]
		if v == nil {
			v = &verdict{}
			byName[c.Name] = v
		}
		if c.Status != "completed" {
			v.running = true
			continue
		}
		switch c.Conclusion {
		case "success", "neutral", "skipped":
			v.ok = true
		case "cancelled":
			v.cancelled = true
		default:
			if suites == nil {
				var err error
				if suites, err = g.suiteConclusions(ctx, sha); err != nil {
					return QueueStatus{}, err
				}
			}
			switch suites[c.CheckSuite.ID] {
			case "cancelled":
				v.cancelled = true
			case "":
				v.running = true
			default:
				return QueueStatus{State: QueueFailure, Detail: c.Name + " " + c.Conclusion}, nil
			}
		}
	}
	for _, v := range byName {
		if v.running || (!v.ok && v.cancelled) {
			pending = true
		}
	}
	for _, r := range g.opts.RequiredChecks {
		if !seen[r] {
			pending = true
		}
	}
	if pending || len(seen) == 0 {
		return QueueStatus{State: QueuePending}, nil
	}
	return QueueStatus{State: QueueSuccess}, nil
}

// suiteConclusions maps check suite ids on a commit to their conclusion; a
// suite still running is absent.
func (g *queueGitHub) suiteConclusions(ctx context.Context, sha string) (map[int64]string, error) {
	var out struct {
		CheckSuites []struct {
			ID         int64  `json:"id"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"check_suites"`
	}
	if err := g.api.get(ctx, "/commits/"+sha+"/check-suites?per_page="+fmt.Sprint(queueGitHubPerPage), &out); err != nil {
		return nil, err
	}
	m := map[int64]string{}
	for _, s := range out.CheckSuites {
		if s.Status == "completed" {
			m[s.ID] = s.Conclusion
		}
	}
	return m, nil
}

func (g *queueGitHub) FastForward(ctx context.Context, base, sha string) error {
	err := g.api.send(ctx, http.MethodPatch, "/git/refs/heads/"+base, map[string]any{"sha": sha, "force": false})
	if queueStatus(err) == http.StatusUnprocessableEntity {
		return ErrQueueBaseMoved
	}
	return err
}

func (g *queueGitHub) DeleteRef(ctx context.Context, name string) error {
	err := g.api.send(ctx, http.MethodDelete, "/git/refs/heads/"+name, nil)
	if st := queueStatus(err); st == http.StatusUnprocessableEntity || st == http.StatusNotFound {
		return nil
	}
	return err
}

func (g *queueGitHub) ListRefs(ctx context.Context, prefix string) ([]string, error) {
	var refs []struct {
		Ref string `json:"ref"`
	}
	if err := g.api.get(ctx, "/git/matching-refs/heads/"+prefix, &refs); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, strings.TrimPrefix(r.Ref, queueGitHubRefHeads))
	}
	return out, nil
}

func (g *queueGitHub) Comment(ctx context.Context, number int, body string) error {
	return g.api.send(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/comments", number), map[string]string{"body": body})
}

func (g *queueGitHub) Dequeue(ctx context.Context, number int, reason string) error {
	if err := g.api.send(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/labels", number), map[string][]string{"labels": {g.opts.Failed}}); err != nil {
		return err
	}
	err := g.api.send(ctx, http.MethodDelete, fmt.Sprintf("/issues/%d/labels/%s", number, url.PathEscape(g.opts.Queue)), nil)
	if err != nil && queueStatus(err) != http.StatusNotFound {
		return err
	}
	return g.Comment(ctx, number, queueMergeNoticePrefix+reason)
}

var _ QueueForge = (*queueGitHub)(nil)
