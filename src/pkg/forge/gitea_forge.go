package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	// giteaAPIPath is the REST API v1 path appended to the instance root.
	giteaAPIPath = "/api/v1"
	// giteaPerPage is the page size requested from list endpoints.
	giteaPerPage = 50
	// giteaMaxPages caps pagination so a misbehaving server cannot loop us
	// forever; 100 pages * 50 per page = 5k items, ample for a repo.
	giteaMaxPages = 100
	// giteaHTTPTimeout bounds a single HTTP request.
	giteaHTTPTimeout = 30 * time.Second
	// giteaAuthHeader is the HTTP header carrying the access token.
	giteaAuthHeader = "Authorization"
	// giteaTokenScheme is the auth scheme prefix Gitea/Forgejo expect on the
	// Authorization header value ("token <TOKEN>").
	giteaTokenScheme = "token "
	// giteaStateOpen is the query value selecting open issues / pull requests.
	giteaStateOpen = "open"
)

// giteaForge implements Forge against the Gitea/Forgejo REST API v1 using only
// the standard library. It covers BOTH the read path (get repo, list open
// issues, list open pull requests) and the write path (comment, add/remove
// labels, hold gate). Gitea and Forgejo share this API surface.
type giteaForge struct {
	label   string
	baseURL string // instance root, no trailing slash, no /api/v1
	token   string
	org     string
	login   string // configured hive username; empty asks the API
	http    *http.Client
}

// newGiteaForge constructs the Gitea adapter. token authenticates as a
// "token <TOKEN>" Authorization header; it may be empty for unauthenticated
// reads of public repos but is required for private repos and all writes. The
// caller supplies it (never read from the environment here).
//
// Unlike GitHub/GitLab there is no single public Gitea SaaS host, so a BaseURL
// is required — an empty BaseURL is an error rather than a silent default.
func newGiteaForge(token string, opts Options) (*giteaForge, error) {
	return newGiteaFamilyForge(KindGitea, token, opts)
}

// newGiteaFamilyForge builds the REST client shared by the gitea and forgejo
// kinds. kind names the adapter in error messages and display text.
func newGiteaFamilyForge(kind Kind, token string, opts Options) (*giteaForge, error) {
	label := string(kind)
	display := strings.ToUpper(label[:1]) + label[1:]
	base := strings.TrimRight(opts.BaseURL, "/")
	if base == "" {
		return nil, fmt.Errorf("%s: BaseURL is required (no public %s default)", label, display)
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid base URL %q: %w", label, base, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%s: base URL %q must be absolute (scheme + host)", label, base)
	}
	// A token sent over plain http can be read on the wire. The git path
	// refuses the same URL (pushbroker.NormalizeForgeBaseURL); this is the
	// REST half, so a token never leaves for a non-loopback host over http
	// (GHSA-h442-p836-5vh3). Loopback stays allowed for a local test instance,
	// and https is never downgraded.
	if token != "" && strings.EqualFold(u.Scheme, "http") && !config.IsLoopbackHost(u.Hostname()) {
		return nil, fmt.Errorf("%s refuses to send %s over plain http to %s; use https or a loopback host",
			display, giteaFamilyTokenEnv(kind), u.Host)
	}
	return &giteaForge{
		label:   label,
		baseURL: base,
		token:   token,
		org:     opts.Org,
		login:   strings.TrimSpace(opts.Login),
		http:    &http.Client{Timeout: giteaHTTPTimeout},
	}, nil
}

// giteaFamilyTokenEnv names the block's access-token env var for error text.
// The adapter only sees the resolved token, not its source, so it names the
// block default the operator most likely set.
func giteaFamilyTokenEnv(kind Kind) string {
	if kind == KindForgejo {
		return config.DefaultForgejoTokenEnv
	}
	return config.DefaultGiteaTokenEnv
}

func (f *giteaForge) Kind() Kind { return KindGitea }

// giteaFacts are the facts the Gitea adapter reports (facts.go): approvals
// are carried by the conventional lgtm/approved labels its review gate
// reads (gitea_review_gate.go), not counted by a role, and its merge path
// accepts every neutral merge strategy.
var giteaFacts = append([]Fact{FactApprovalsByLabel}, mergeStrategyFacts...)

// gtRepo is the subset of a Gitea repository we map onto Repo.
type gtRepo struct {
	FullName      string `json:"full_name"`
	Name          string `json:"name"`
	HTMLURL       string `json:"html_url"`
	DefaultBranch string `json:"default_branch"`
	Description   string `json:"description"`
	Archived      bool   `json:"archived"`
	Private       *bool  `json:"private"`
	Internal      bool   `json:"internal"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
	Parent *struct {
		FullName string `json:"full_name"`
	} `json:"parent"`
}

// gtUser is the author shape returned inline on issues and pull requests.
type gtUser struct {
	Login string `json:"login"`
}

// gtLabel is the label shape returned inline on issues and pull requests.
type gtLabel struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// gtIssue is the subset of a Gitea issue we map onto Issue. The /issues
// endpoint can also return pull requests; the PullRequest field is set on those
// so we can filter them out.
type gtIssue struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	Labels      []gtLabel `json:"labels"`
	HTMLURL     string    `json:"html_url"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	User        gtUser    `json:"user"`
	Assignees   []gtUser  `json:"assignees"`
	PullRequest *gtPRStub `json:"pull_request"`
}

// gtPRStub is the non-nil marker Gitea sets on an /issues entry that is really a
// pull request; its presence is what distinguishes a PR from a plain issue.
type gtPRStub struct {
	Merged bool `json:"merged"`
}

// gtPull is the subset of a Gitea pull request we map onto ChangeRequest.
type gtPull struct {
	Number         int       `json:"number"`
	Title          string    `json:"title"`
	State          string    `json:"state"`
	Labels         []gtLabel `json:"labels"`
	HTMLURL        string    `json:"html_url"`
	CreatedAt      time.Time `json:"created_at"`
	Draft          bool      `json:"draft"`
	Body           string    `json:"body"`
	User           gtUser    `json:"user"`
	Head           gtBranch  `json:"head"`
	Base           gtBranch  `json:"base"`
	Merged         bool      `json:"merged"`
	MergeCommitSHA string    `json:"merge_commit_sha"`
	MergedCommitID string    `json:"merged_commit_id"`
}

// gtBranch is the head/base branch shape on a Gitea pull request.
type gtBranch struct {
	Ref  string  `json:"ref"`
	SHA  string  `json:"sha"`
	Repo *gtRepo `json:"repo"`
}

// ownerRepo resolves a repo argument into Gitea owner + repo path segments. A
// bare name is prefixed with the default org; Gitea repo paths are always
// exactly "owner/repo" (no nesting), so only the first "/" is significant.
func (f *giteaForge) ownerRepo(repo string) (owner, name string) {
	if i := strings.Index(repo, "/"); i >= 0 {
		return repo[:i], repo[i+1:]
	}
	return f.org, repo
}

func (f *giteaForge) GetRepo(ctx context.Context, repo string) (*Repo, error) {
	owner, name := f.ownerRepo(repo)
	endpoint := fmt.Sprintf("/repos/%s/%s", url.PathEscape(owner), url.PathEscape(name))
	var r gtRepo
	if err := f.getJSON(ctx, endpoint, nil, &r); err != nil {
		return nil, fmt.Errorf("%s: get repo %s/%s: %w", f.label, owner, name, err)
	}
	full := r.FullName
	if full == "" {
		full = owner + "/" + name
	}
	outOwner := r.Owner.Login
	if outOwner == "" {
		outOwner = owner
	}
	outName := r.Name
	if outName == "" {
		outName = name
	}
	parent := ""
	if r.Parent != nil {
		parent = r.Parent.FullName
	}
	return &Repo{
		FullName:      full,
		Owner:         outOwner,
		Name:          outName,
		URL:           r.HTMLURL,
		DefaultBranch: r.DefaultBranch,
		Description:   r.Description,
		Archived:      r.Archived,
		Parent:        parent,
		Visibility:    r.visibility(),
	}, nil
}

// visibility is empty when the payload has no private flag.
func (r gtRepo) visibility() string {
	switch {
	case r.Private == nil:
		return ""
	case r.Internal:
		return VisibilityInternal
	case *r.Private:
		return VisibilityPrivate
	}
	return VisibilityPublic
}

func (f *giteaForge) ListOpenIssues(ctx context.Context, repo string) ([]Issue, error) {
	owner, name := f.ownerRepo(repo)
	slug := owner + "/" + name
	endpoint := fmt.Sprintf("/repos/%s/%s/issues", url.PathEscape(owner), url.PathEscape(name))
	q := url.Values{}
	q.Set("state", giteaStateOpen)
	// type=issues excludes pull requests server-side where supported; we also
	// filter client-side via the pull_request marker as a belt-and-braces guard.
	q.Set("type", "issues")

	var out []Issue
	err := f.paginate(ctx, endpoint, q, func(body []byte) (int, error) {
		var page []gtIssue
		if err := json.Unmarshal(body, &page); err != nil {
			return 0, fmt.Errorf("decoding issues page: %w", err)
		}
		for _, it := range page {
			if it.PullRequest != nil {
				continue // a PR masquerading as an issue; skip it
			}
			out = append(out, Issue{
				Repo:      slug,
				Number:    it.Number,
				Title:     it.Title,
				Author:    it.User.Login,
				Labels:    labelNames(it.Labels),
				Assignees: loginNames(it.Assignees),
				State:     it.State,
				CreatedAt: it.CreatedAt,
				URL:       it.HTMLURL,
				Body:      it.Body,
				UpdatedAt: it.UpdatedAt,
			})
		}
		return len(page), nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: list issues for %q: %w", f.label, slug, err)
	}
	return out, nil
}

func (f *giteaForge) ListOpenChangeRequests(ctx context.Context, repo string) ([]ChangeRequest, error) {
	owner, name := f.ownerRepo(repo)
	slug := owner + "/" + name
	endpoint := fmt.Sprintf("/repos/%s/%s/pulls", url.PathEscape(owner), url.PathEscape(name))
	q := url.Values{}
	q.Set("state", giteaStateOpen)

	var out []ChangeRequest
	err := f.paginate(ctx, endpoint, q, func(body []byte) (int, error) {
		var page []gtPull
		if err := json.Unmarshal(body, &page); err != nil {
			return 0, fmt.Errorf("decoding pulls page: %w", err)
		}
		for _, pr := range page {
			out = append(out, ChangeRequest{
				Repo:         slug,
				Number:       pr.Number,
				Title:        pr.Title,
				Author:       pr.User.Login,
				Labels:       labelNames(pr.Labels),
				Draft:        pr.Draft,
				State:        pr.State,
				CreatedAt:    pr.CreatedAt,
				URL:          pr.HTMLURL,
				SourceBranch: pr.Head.Ref,
				TargetBranch: pr.Base.Ref,
				HeadSHA:      pr.Head.SHA,
				Body:         pr.Body,
			})
		}
		return len(page), nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: list pull requests for %q: %w", f.label, slug, err)
	}
	return out, nil
}

// ListChangeRequestsForSource includes closed and merged PRs: they may be
// reopened after a stacked PR merges. It fails if the listing exceeds 100
// pages of 50 PRs or either repository cannot be established.
func (f *giteaForge) ListChangeRequestsForSource(ctx context.Context, repo, branch string) ([]ChangeRequest, error) {
	owner, name := f.ownerRepo(repo)
	endpoint := fmt.Sprintf("/repos/%s/%s/pulls", url.PathEscape(owner), url.PathEscape(name))
	q := url.Values{"state": {"all"}, "limit": {strconv.Itoa(giteaPerPage)}}
	var out []ChangeRequest
	for page := 1; page <= giteaMaxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var pulls []gtPull
		if err := f.getJSON(ctx, endpoint, q, &pulls); err != nil {
			return nil, err
		}
		if pulls == nil {
			return nil, fmt.Errorf("%s: pull request listing is not an array", f.label)
		}
		for _, pr := range pulls {
			if pr.Head.Ref == "" {
				return nil, fmt.Errorf("%s: pull request #%d has no source branch", f.label, pr.Number)
			}
			if pr.Head.Ref == branch {
				if pr.Head.Repo == nil || pr.Head.Repo.FullName == "" {
					return nil, fmt.Errorf("%s: pull request #%d has no source repository", f.label, pr.Number)
				}
				if pr.Base.Repo == nil || pr.Base.Repo.FullName == "" {
					return nil, fmt.Errorf("%s: pull request #%d has no target repository", f.label, pr.Number)
				}
				if strings.EqualFold(pr.Head.Repo.FullName, pr.Base.Repo.FullName) {
					out = append(out, ChangeRequest{Number: pr.Number, Author: pr.User.Login, Labels: labelNames(pr.Labels), SourceBranch: pr.Head.Ref})
				}
			}
		}
		if len(pulls) < giteaPerPage {
			return out, nil
		}
	}
	return nil, fmt.Errorf("%s: pull request listing exceeded %d pages", f.label, giteaMaxPages)
}

// --- Write path ---

// CreateIssueComment posts a comment via
// POST /repos/{owner}/{repo}/issues/{index}/comments. Gitea routes both issue
// and pull-request comments through the /issues/{index} tree, so one method
// covers issues and change requests alike.
func (f *giteaForge) CreateIssueComment(ctx context.Context, repo string, number int, body string) error {
	owner, name := f.ownerRepo(repo)
	endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", url.PathEscape(owner), url.PathEscape(name), number)
	payload := map[string]string{"body": body}
	if err := f.doWrite(ctx, http.MethodPost, endpoint, payload, nil); err != nil {
		return fmt.Errorf("%s: comment on %s/%s#%d: %w", f.label, owner, name, number, err)
	}
	return nil
}

// AddLabels lives in gitea_labels.go: it verifies what the forge applied
// and creates a label the repo lacks (#19910).

// RemoveLabel removes a single label via
// DELETE /repos/{owner}/{repo}/issues/{index}/labels/{id}. The id is resolved
// from the labels currently ON the issue (GET .../issues/{index}/labels), not
// from the repo's label list: that list omits organisation-level labels, so an
// org-defined hold label was never found and SetHold(false) returned nil while
// the PR stayed held (#9180). A label that is not on the issue is already
// removed, which satisfies the interface's idempotent-remove contract; a 404
// on the DELETE (removed concurrently) is treated the same way.
//
// label may also be a label's numeric id as a decimal string, which the stage
// engine's labeler (giteaForge.OpenIssueLabeler) passes straight from its
// fresh issue read; a name is resolved as above. The two forms must stay
// distinct: the stage labeler passes an id, and resolving "42" as a label
// *name* silently removed nothing.
func (f *giteaForge) RemoveLabel(ctx context.Context, repo string, number int, label string) error {
	owner, name := f.ownerRepo(repo)
	label = strings.TrimSpace(label)
	if label == "" {
		return nil
	}
	labelID, err := strconv.ParseInt(label, 10, 64)
	if err != nil || labelID <= 0 {
		labelID, err = f.issueLabelID(ctx, owner, name, number, label)
		if err != nil {
			return err
		}
	}
	if labelID == 0 {
		return nil
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d/labels/%s",
		url.PathEscape(owner), url.PathEscape(name), number, strconv.FormatInt(labelID, 10))
	okNotFound := func(status int) bool { return status == http.StatusNotFound }
	if err := f.doWrite(ctx, http.MethodDelete, endpoint, nil, okNotFound); err != nil {
		return fmt.Errorf("%s: remove label from %s/%s#%d: %w", f.label, owner, name, number, err)
	}
	return nil
}

// issueLabelID returns the id of the label named label attached to issue/PR
// number, or 0 when it is not attached (already removed — idempotent success).
// Gitea returns the issue's full label set (repo and org labels alike)
// unpaginated. A label that IS attached but carries no usable id cannot be
// deleted, so that is an explicit error rather than a silent nil that would
// leave e.g. a hold label in place (#9180).
func (f *giteaForge) issueLabelID(ctx context.Context, owner, name string, number int, label string) (int64, error) {
	endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d/labels", url.PathEscape(owner), url.PathEscape(name), number)
	var labels []gtLabel
	if err := f.getJSON(ctx, endpoint, nil, &labels); err != nil {
		return 0, fmt.Errorf("gitea: list labels on %s/%s#%d: %w", owner, name, number, err)
	}
	for _, candidate := range labels {
		if candidate.Name != label {
			continue
		}
		if candidate.ID <= 0 {
			return 0, fmt.Errorf("gitea: label %q on %s/%s#%d has no resolvable id (%d)", label, owner, name, number, candidate.ID)
		}
		return candidate.ID, nil
	}
	return 0, nil
}

// SetIssueState updates an issue's open/closed state via
// PATCH /repos/{owner}/{repo}/issues/{index}.
func (f *giteaForge) SetIssueState(ctx context.Context, repo string, number int, state string) error {
	owner, name := f.ownerRepo(repo)
	endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(name), number)
	payload := map[string]string{"state": state}
	if err := f.doWrite(ctx, http.MethodPatch, endpoint, payload, nil); err != nil {
		return fmt.Errorf("gitea: set state on %s/%s#%d: %w", owner, name, number, err)
	}
	return nil
}

// SetHold applies or clears the hold gate label via AddLabels/RemoveLabel.
func (f *giteaForge) SetHold(ctx context.Context, repo string, number int, hold bool) error {
	if hold {
		return f.AddLabels(ctx, repo, number, []string{holdLabel})
	}
	return f.RemoveLabel(ctx, repo, number, holdLabel)
}

// giteaMergeStyles maps forge-neutral merge strategies onto Gitea's "Do"
// values. It is also the membership test: a strategy absent from this map is
// refused rather than silently defaulted into a different history shape.
// Gitea's "rebase-merge" (rebase, then record a merge commit) has no neutral
// name, so it is reachable only by its Gitea spelling.
var giteaMergeStyles = map[string]string{
	"":                          "merge",
	string(MergeStrategySquash): "squash",
	string(MergeStrategyMerge):  "merge",
	string(MergeStrategyRebase): "rebase",
	"rebase-merge":              "rebase-merge",
}

// giteaMergePayload is the JSON request body sent to POST /repos/{owner}/{repo}/pulls/{number}/merge.
type giteaMergePayload struct {
	Do                     string `json:"Do"`
	HeadCommitID           string `json:"head_commit_id,omitempty"`
	DeleteBranchAfterMerge bool   `json:"delete_branch_after_merge,omitempty"`
}

// getPull fetches a single pull request by number.
func (f *giteaForge) getPull(ctx context.Context, owner, name string, number int) (*gtPull, error) {
	endpoint := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(name), number)
	var pr gtPull
	if err := f.getJSON(ctx, endpoint, nil, &pr); err != nil {
		return nil, err
	}
	return &pr, nil
}

// Merge integrates a pull request via POST
// /repos/{owner}/{repo}/pulls/{number}/merge, under the shared Merger contract
// (merge_contract_test.go): an already-merged change reports ErrAlreadyMerged,
// the hold gate refuses with ErrHoldActive and a head that is not the commit
// the caller pinned refuses with ErrConflict — both before the merge endpoint
// is called — and Gitea's own refusals map onto the same sentinels.
func (f *giteaForge) Merge(ctx context.Context, repo string, number int, opts MergeOptions) error {
	if strings.TrimSpace(repo) == "" {
		return fmt.Errorf("%s: merge: repo is required", f.label)
	}
	if number <= 0 {
		return fmt.Errorf("%s: merge: change number must be > 0 (got %d)", f.label, number)
	}
	style, ok := giteaMergeStyles[strings.ToLower(strings.TrimSpace(opts.Strategy))]
	if !ok {
		return fmt.Errorf("%s: unsupported merge strategy %q", f.label, opts.Strategy)
	}
	owner, name := f.ownerRepo(repo)
	slug := owner + "/" + name
	pr, err := f.getPull(ctx, owner, name, number)
	if err != nil {
		return fmt.Errorf("%s: check pull request %s#%d: %w", f.label, slug, number, err)
	}
	if pr.Merged {
		return fmt.Errorf("%w: %s#%d", ErrAlreadyMerged, slug, number)
	}
	for _, label := range labelNames(pr.Labels) {
		if strings.EqualFold(strings.TrimSpace(label), holdLabel) {
			return fmt.Errorf("%w: %s#%d carries %q", ErrHoldActive, slug, number, label)
		}
	}
	expect := strings.TrimSpace(opts.HeadSHA)
	if have := pr.Head.SHA; expect != "" && have != "" && !strings.EqualFold(have, expect) {
		return fmt.Errorf("%w: %s#%d head is %s, caller decided on %s", ErrConflict, slug, number, have, expect)
	}
	// An open change request from a writer refuses the merge, like the
	// hold label, before the merge endpoint is called (#20067).
	if err := f.gateChangesRequested(ctx, owner, name, number, "merge", true); err != nil {
		return fmt.Errorf("%s: merge %s#%d: %w", f.label, slug, number, err)
	}

	endpoint := fmt.Sprintf("/repos/%s/%s/pulls/%d/merge", url.PathEscape(owner), url.PathEscape(name), number)
	payload := giteaMergePayload{
		Do:                     style,
		HeadCommitID:           expect,
		DeleteBranchAfterMerge: opts.DeleteBranch,
	}
	buf, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("%s: encoding merge request: %w", f.label, err)
	}
	u := f.baseURL + giteaAPIPath + endpoint
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(buf))
	if err != nil {
		return fmt.Errorf("%s: building merge request: %w", f.label, err)
	}
	f.setAuth(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := f.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s: request to %s: %w", f.label, endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, _ := io.ReadAll(resp.Body)

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	if resp.StatusCode == http.StatusConflict {
		// Gitea answers 409 for two different things: a stale head_commit_id
		// is {"message":"head out of date"}, while a merge/rebase conflict is
		// a bare ErrMergeConflicts object (Style/StdOut/StdErr/Err) with no
		// "message" key at all. Both are ErrConflict under this contract, so
		// the distinction only shapes the message — but it must not be guessed
		// from "was a pin supplied", which reported every real conflict as a
		// moved head.
		var errResp struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &errResp)
		msg := errResp.Message
		if msg == "" {
			msg = truncate(string(data), 200)
		}
		detail := "merge conflict"
		if strings.Contains(strings.ToLower(msg), "head out of date") {
			detail = "head moved past the pinned commit"
		} else if expect != "" {
			// Decide on evidence, not on the presence of a pin: re-read the
			// change and compare. A failed re-read leaves it as a conflict.
			if updated, err := f.getPull(ctx, owner, name, number); err == nil && updated.Head.SHA != "" && !strings.EqualFold(updated.Head.SHA, expect) {
				detail = "head moved past the pinned commit"
			}
		}
		return fmt.Errorf("%w: %s#%d: %s: %s", ErrConflict, slug, number, detail, msg)
	}

	if resp.StatusCode == http.StatusMethodNotAllowed {
		var errResp struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &errResp)
		msg := errResp.Message
		if msg == "" {
			msg = truncate(string(data), 200)
		}
		// Gitea reports an already-merged PR as 405 too, either in the message
		// or only in the change's state, so the state is the deciding evidence.
		if strings.Contains(strings.ToLower(msg), "already merged") {
			return fmt.Errorf("%w: %s#%d", ErrAlreadyMerged, slug, number)
		}
		if updated, err := f.getPull(ctx, owner, name, number); err == nil && updated.Merged {
			return fmt.Errorf("%w: %s#%d", ErrAlreadyMerged, slug, number)
		}
		return fmt.Errorf("%w: %s#%d: %s", ErrNotMergeable, slug, number, msg)
	}

	return fmt.Errorf("%s: API %s returned status %d: %s", f.label, endpoint, resp.StatusCode, truncate(string(data), 200))
}

// giteaPageFunc processes one page body and returns the number of items it
// contained (used to detect the last page) and an error.
type giteaPageFunc func(body []byte) (count int, err error)

// paginate walks Gitea page/limit pagination. Gitea does not always send a
// reliable next-page header, so we page until a short (< limit) page arrives.
func (f *giteaForge) paginate(ctx context.Context, endpoint string, q url.Values, fn giteaPageFunc) error {
	if q == nil {
		q = url.Values{}
	}
	q.Set("limit", strconv.Itoa(giteaPerPage))
	for page := 1; page <= giteaMaxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		body, err := f.getRaw(ctx, endpoint, q)
		if err != nil {
			return err
		}
		count, err := fn(body)
		if err != nil {
			return err
		}
		if count < giteaPerPage {
			return nil // short page => last page
		}
	}
	return nil
}

// getJSON issues a GET and decodes the response body into out.
func (f *giteaForge) getJSON(ctx context.Context, endpoint string, q url.Values, out any) error {
	body, err := f.getRaw(ctx, endpoint, q)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}
	return nil
}

// getRaw issues a GET against the API and returns the response body.
func (f *giteaForge) getRaw(ctx context.Context, endpoint string, q url.Values) ([]byte, error) {
	u := f.baseURL + giteaAPIPath + endpoint
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	f.setAuth(req)
	req.Header.Set("Accept", "application/json")

	resp, err := f.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request to %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, readErr := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &giteaStatusError{label: f.label, endpoint: endpoint, status: resp.StatusCode, body: truncate(string(data), 200)}
	}
	if readErr != nil {
		return nil, fmt.Errorf("reading body from %s: %w", endpoint, readErr)
	}
	return data, nil
}

// doWrite issues a POST/PUT/DELETE with an optional JSON body and discards a
// successful response. okStatus, when non-nil, marks additional non-2xx statuses
// (e.g. a 404 on an idempotent DELETE) as success.
func (f *giteaForge) doWrite(ctx context.Context, method, endpoint string, payload any, okStatus func(int) bool) error {
	var bodyReader io.Reader
	if payload != nil {
		buf, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
		bodyReader = bytes.NewReader(buf)
	}
	u := f.baseURL + giteaAPIPath + endpoint
	req, err := http.NewRequestWithContext(ctx, method, u, bodyReader)
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	f.setAuth(req)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := f.http.Do(req)
	if err != nil {
		return fmt.Errorf("request to %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	if okStatus != nil && okStatus(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("%s API %s returned status %d: %s", f.label, endpoint, resp.StatusCode, truncate(string(data), 200))
}

// setAuth sets the token Authorization header when a token is configured.
func (f *giteaForge) setAuth(req *http.Request) {
	if f.token != "" {
		req.Header.Set(giteaAuthHeader, giteaTokenScheme+f.token)
	}
}

// labelNames extracts label names, guaranteeing a non-nil slice so downstream
// range/join calls are always safe.
func labelNames(labels []gtLabel) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		if l.Name != "" {
			out = append(out, l.Name)
		}
	}
	return out
}

// loginNames extracts non-empty login names from a slice of Gitea users.
func loginNames(users []gtUser) []string {
	out := make([]string, 0, len(users))
	for _, u := range users {
		if u.Login != "" {
			out = append(out, u.Login)
		}
	}
	return out
}

// Compile-time assertion that the adapter satisfies the interface.
var _ Forge = (*giteaForge)(nil)
var _ Merger = (*giteaForge)(nil)
