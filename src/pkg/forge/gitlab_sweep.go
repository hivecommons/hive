package forge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This file implements SweepAPI on the GitLab adapter, so the automerge and
// close-on-merge sweeps (pkg/forgesweep) run on GitLab repos (#22114). GitLab
// numbers merge requests and issues separately: every pull request method
// below reads /merge_requests/:iid, every issue method /issues/:iid, and a
// "#N" closing reference always names an issue, so IssueFacts never reports
// a pull request.

// NewGitLabSweepAPI builds the GitLab adapter typed as SweepAPI.
func NewGitLabSweepAPI(token string, opts Options) (SweepAPI, error) {
	return newGitLabForge(token, opts)
}

// glSweepMergeRequest is the subset of a GitLab merge request the sweeps
// decode, on top of glMergeRequest's fields.
type glSweepMergeRequest struct {
	IID                 int        `json:"iid"`
	Title               string     `json:"title"`
	Description         string     `json:"description"`
	State               string     `json:"state"`
	Draft               bool       `json:"draft"`
	WorkInProg          bool       `json:"work_in_progress"`
	MergeStatus         string     `json:"merge_status"`
	DetailedMergeStatus string     `json:"detailed_merge_status"`
	MergedAt            *time.Time `json:"merged_at"`
	Labels              []string   `json:"labels"`
	SHA                 string     `json:"sha"`
	TargetBranch        string     `json:"target_branch"`
	Author              glUser     `json:"author"`
	WebURL              string     `json:"web_url"`
	CreatedAt           time.Time  `json:"created_at"`
}

// gitLabSweepState maps GitLab's issue and merge request states onto the
// Forgejo-style "open" and "closed" the sweeps compare against. A merged
// merge request is closed (PullFacts reports Merged separately).
func gitLabSweepState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "opened":
		return "open"
	case "":
		return ""
	}
	return "closed"
}

// gitLabSweepMergeable reports whether GitLab says the merge request can merge now.
// detailed_merge_status (GitLab 15.6+) is "mergeable" only when nothing
// blocks the merge; older instances only send merge_status, whose
// "can_be_merged" covers conflicts alone.
func gitLabSweepMergeable(mr glSweepMergeRequest) bool {
	if s := strings.TrimSpace(mr.DetailedMergeStatus); s != "" {
		return s == "mergeable"
	}
	return mr.MergeStatus == "can_be_merged"
}

func (f *gitLabForge) sweepProjectPath(repo string) string {
	return "/projects/" + url.PathEscape(f.projectSlug(repo))
}

// PullFacts reads GET /projects/:id/merge_requests/:iid.
func (f *gitLabForge) PullFacts(ctx context.Context, repo string, number int) (PullFacts, error) {
	var mr glSweepMergeRequest
	if err := f.getJSON(ctx, fmt.Sprintf("%s/merge_requests/%d", f.sweepProjectPath(repo), number), nil, &mr); err != nil {
		return PullFacts{}, fmt.Errorf("gitlab: read merge request %s!%d: %w", repo, number, err)
	}
	return PullFacts{
		Number:    mr.IID,
		State:     gitLabSweepState(mr.State),
		Draft:     mr.Draft || mr.WorkInProg,
		Merged:    strings.EqualFold(mr.State, "merged"),
		Mergeable: gitLabSweepMergeable(mr),
		Author:    mr.Author.Username,
		Labels:    normalizeLabels(mr.Labels),
		HeadSHA:   mr.SHA,
		Base:      mr.TargetBranch,
		CreatedAt: mr.CreatedAt,
	}, nil
}

// glSweepStatus is one entry of GET /projects/:id/repository/commits/:sha/statuses:
// a pipeline job or an external status.
type glSweepStatus struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	AllowFailure bool   `json:"allow_failure"`
}

// CombinedStatus combines the latest status of each name at sha the way
// Forgejo's combined status does: any failure is "failure", otherwise any
// unfinished status is "pending", otherwise "success". A failed or manual job
// GitLab allows to fail does not block the pipeline, so it counts as
// success; a skipped job is left out of the total, so a commit whose every
// job was skipped reports no CI.
func (f *gitLabForge) CombinedStatus(ctx context.Context, repo, sha string) (string, int, error) {
	if strings.TrimSpace(sha) == "" {
		return "", 0, fmt.Errorf("gitlab: combined status: sha is required")
	}
	var statuses []glSweepStatus
	err := f.paginate(ctx, fmt.Sprintf("%s/repository/commits/%s/statuses", f.sweepProjectPath(repo), url.PathEscape(sha)), nil, func(body []byte) error {
		var page []glSweepStatus
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("decoding statuses: %w", err)
		}
		statuses = append(statuses, page...)
		return nil
	})
	if err != nil {
		return "", 0, fmt.Errorf("gitlab: combined status %s@%s: %w", repo, sha, err)
	}
	state, total := combineGitLabSweepStatuses(statuses)
	return state, total, nil
}

func combineGitLabSweepStatuses(statuses []glSweepStatus) (string, int) {
	total := 0
	failed, pending := false, false
	for _, s := range statuses {
		switch strings.ToLower(strings.TrimSpace(s.Status)) {
		case "skipped":
			continue
		case "success":
		case "failed", "canceled", "canceling":
			if !s.AllowFailure {
				failed = true
			}
		case "manual":
			if !s.AllowFailure {
				pending = true
			}
		default:
			// created, waiting_for_resource, preparing, pending, running,
			// scheduled, and anything GitLab adds later: not finished.
			pending = true
		}
		total++
	}
	switch {
	case total == 0:
		return "", 0
	case failed:
		return "failure", total
	case pending:
		return "pending", total
	}
	return "success", total
}

// glSweepLabelEvent is one entry of GET .../resource_label_events. label is nil
// when the label has since been deleted.
type glSweepLabelEvent struct {
	ID        int       `json:"id"`
	User      glUser    `json:"user"`
	CreatedAt time.Time `json:"created_at"`
	Action    string    `json:"action"`
	Label     *struct {
		Name string `json:"name"`
	} `json:"label"`
}

// glSweepMRVersion is one entry of GET .../merge_requests/:iid/versions. GitLab
// records a version for every push to the source branch, force pushes and
// rebases included.
type glSweepMRVersion struct {
	ID            int       `json:"id"`
	HeadCommitSHA string    `json:"head_commit_sha"`
	CreatedAt     time.Time `json:"created_at"`
}

// LabelLastAdded reads the merge request's label events, so the last event
// for label wins, and then its diff versions: a version created at or after
// that addition is a push the label's adder did not see.
func (f *gitLabForge) LabelLastAdded(ctx context.Context, repo string, number int, label string) (LabelAdd, bool, error) {
	mrPath := fmt.Sprintf("%s/merge_requests/%d", f.sweepProjectPath(repo), number)
	var events []glSweepLabelEvent
	err := f.paginate(ctx, mrPath+"/resource_label_events", nil, func(body []byte) error {
		var page []glSweepLabelEvent
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("decoding label events: %w", err)
		}
		events = append(events, page...)
		return nil
	})
	if err != nil {
		return LabelAdd{}, false, fmt.Errorf("gitlab: label events %s!%d: %w", repo, number, err)
	}
	sort.SliceStable(events, func(i, j int) bool {
		if !events[i].CreatedAt.Equal(events[j].CreatedAt) {
			return events[i].CreatedAt.Before(events[j].CreatedAt)
		}
		return events[i].ID < events[j].ID
	})
	var last *glSweepLabelEvent
	for i := range events {
		ev := &events[i]
		if ev.Label == nil || !strings.EqualFold(ev.Label.Name, label) {
			continue
		}
		last = ev
	}
	if last == nil || last.Action != "add" || last.User.Username == "" {
		return LabelAdd{}, false, nil
	}
	add := LabelAdd{Login: last.User.Username}
	err = f.paginate(ctx, mrPath+"/versions", nil, func(body []byte) error {
		var page []glSweepMRVersion
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("decoding versions: %w", err)
		}
		for _, v := range page {
			if !v.CreatedAt.Before(last.CreatedAt) {
				add.PushedAfter = true
			}
		}
		return nil
	})
	if err != nil {
		return LabelAdd{}, false, fmt.Errorf("gitlab: versions %s!%d: %w", repo, number, err)
	}
	return add, true, nil
}

// glSweepStateEvent is one entry of GET .../issues/:iid/resource_state_events.
type glSweepStateEvent struct {
	State string `json:"state"`
}

// IssueReopened reports whether the issue's state events hold a reopen.
func (f *gitLabForge) IssueReopened(ctx context.Context, repo string, number int) (bool, error) {
	reopened := false
	err := f.paginate(ctx, fmt.Sprintf("%s/issues/%d/resource_state_events", f.sweepProjectPath(repo), number), nil, func(body []byte) error {
		var page []glSweepStateEvent
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("decoding state events: %w", err)
		}
		for _, ev := range page {
			if ev.State == "reopened" {
				reopened = true
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("gitlab: state events %s#%d: %w", repo, number, err)
	}
	return reopened, nil
}

// GitLab project access levels (Members API access_level).
const (
	gitLabAccessDeveloper  = 30
	gitLabAccessMaintainer = 40
	gitLabAccessOwner      = 50
	gitLabAccessGuest      = 10
)

// gitLabSweepPermission maps a GitLab access level onto the Forgejo-style levels
// the sweeps compare against. Developer, the first role that may push to
// the project, is "write"; Maintainer is "admin".
func gitLabSweepPermission(level int) string {
	switch {
	case level >= gitLabAccessOwner:
		return "owner"
	case level >= gitLabAccessMaintainer:
		return "admin"
	case level >= gitLabAccessDeveloper:
		return "write"
	case level >= gitLabAccessGuest:
		return "read"
	}
	return permissionNone
}

// Permission resolves login to a user id (GET /users?username=) and reads
// its effective membership, inherited from parent groups included, through
// GET /projects/:id/members/all/:user_id. A login with no such user, no
// membership, or a membership that is not active (awaiting, blocked) is
// "none". GitLab never answers PermissionAssignable.
func (f *gitLabForge) Permission(ctx context.Context, repo, login string) (string, error) {
	login = strings.TrimSpace(login)
	if login == "" {
		return permissionNone, nil
	}
	var users []struct {
		ID       int    `json:"id"`
		Username string `json:"username"`
	}
	if err := f.getJSON(ctx, "/users", url.Values{"username": {login}}, &users); err != nil {
		return "", fmt.Errorf("gitlab: look up user %s: %w", login, err)
	}
	id := 0
	for _, u := range users {
		if u.ID > 0 && strings.EqualFold(u.Username, login) {
			id = u.ID
			break
		}
	}
	if id == 0 {
		return permissionNone, nil
	}
	var member struct {
		AccessLevel int    `json:"access_level"`
		State       string `json:"state"`
	}
	body, status, err := f.getSweepStatus(ctx, fmt.Sprintf("%s/members/all/%d", f.sweepProjectPath(repo), id))
	if err != nil {
		return "", fmt.Errorf("gitlab: permission of %s on %s: %w", login, repo, err)
	}
	if status == http.StatusNotFound {
		return permissionNone, nil
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("gitlab: permission of %s on %s: status %d: %s", login, repo, status, truncate(string(body), 200))
	}
	if err := json.Unmarshal(body, &member); err != nil {
		return "", fmt.Errorf("gitlab: permission of %s on %s: decoding member: %w", login, repo, err)
	}
	if s := strings.TrimSpace(member.State); s != "" && s != "active" {
		return permissionNone, nil
	}
	return gitLabSweepPermission(member.AccessLevel), nil
}

// getSweepStatus issues a GET and returns the body and status code whatever the
// status, so a caller can tell a 404 apart from a failure.
func (f *gitLabForge) getSweepStatus(ctx context.Context, endpoint string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.baseURL+gitLabAPIPath+endpoint, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("building request: %w", err)
	}
	if f.token != "" {
		req.Header.Set(gitLabTokenHeader, f.token)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := f.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("request to %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("reading body from %s: %w", endpoint, err)
	}
	return data, resp.StatusCode, nil
}

// RecentlyMergedPulls lists merged merge requests, most recently updated
// first, in one page of at most limit.
func (f *gitLabForge) RecentlyMergedPulls(ctx context.Context, repo string, limit int) ([]MergedPull, error) {
	if limit <= 0 || limit > gitLabPerPage {
		limit = gitLabPerPage
	}
	q := url.Values{"state": {"merged"}, "order_by": {"updated_at"}, "sort": {"desc"}, "per_page": {strconv.Itoa(limit)}, "page": {"1"}}
	var mrs []glSweepMergeRequest
	if err := f.getJSON(ctx, f.sweepProjectPath(repo)+"/merge_requests", q, &mrs); err != nil {
		return nil, fmt.Errorf("gitlab: list merged merge requests %s: %w", repo, err)
	}
	out := make([]MergedPull, 0, len(mrs))
	for _, mr := range mrs {
		if !strings.EqualFold(mr.State, "merged") || mr.MergedAt == nil {
			continue
		}
		out = append(out, MergedPull{
			Number:   mr.IID,
			Author:   mr.Author.Username,
			Title:    mr.Title,
			Body:     mr.Description,
			Base:     mr.TargetBranch,
			MergedAt: *mr.MergedAt,
			URL:      mr.WebURL,
		})
	}
	return out, nil
}

// IssueFacts reads GET /projects/:id/issues/:iid.
func (f *gitLabForge) IssueFacts(ctx context.Context, repo string, number int) (IssueFacts, error) {
	var is glIssue
	if err := f.getJSON(ctx, fmt.Sprintf("%s/issues/%d", f.sweepProjectPath(repo), number), nil, &is); err != nil {
		return IssueFacts{}, fmt.Errorf("gitlab: read issue %s#%d: %w", repo, number, err)
	}
	return IssueFacts{
		State:     gitLabSweepState(is.State),
		Author:    is.Author.Username,
		Labels:    normalizeLabels(is.Labels),
		CreatedAt: is.CreatedAt,
	}, nil
}

// IssueCommentBodies returns the bodies of an issue's notes, leaving out
// GitLab's system notes (label, state and reference changes).
func (f *gitLabForge) IssueCommentBodies(ctx context.Context, repo string, number int) ([]string, error) {
	var bodies []string
	err := f.paginate(ctx, fmt.Sprintf("%s/issues/%d/notes", f.sweepProjectPath(repo), number), nil, func(body []byte) error {
		var page []struct {
			Body   string `json:"body"`
			System bool   `json:"system"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("decoding notes: %w", err)
		}
		for _, n := range page {
			if !n.System {
				bodies = append(bodies, n.Body)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("gitlab: notes %s#%d: %w", repo, number, err)
	}
	return bodies, nil
}

// CloseIssue sets state_event=close through PUT /projects/:id/issues/:iid.
func (f *gitLabForge) CloseIssue(ctx context.Context, repo string, number int) error {
	if err := f.doWrite(ctx, http.MethodPut, fmt.Sprintf("%s/issues/%d", f.sweepProjectPath(repo), number), map[string]string{"state_event": "close"}); err != nil {
		return fmt.Errorf("gitlab: close issue %s#%d: %w", repo, number, err)
	}
	return nil
}

// Self reads the token's own username through GET /user.
func (f *gitLabForge) Self(ctx context.Context) (string, error) {
	var u glUser
	if err := f.getJSON(ctx, "/user", nil, &u); err != nil {
		return "", fmt.Errorf("gitlab: read token user: %w", err)
	}
	if u.Username == "" {
		return "", fmt.Errorf("gitlab: token user has no username")
	}
	return u.Username, nil
}

var _ SweepAPI = (*gitLabForge)(nil)
