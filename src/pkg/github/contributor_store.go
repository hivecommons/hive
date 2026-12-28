package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/contributorqueue"
	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// contributorStore is the contributor MCP queue's GitHub: a
// contributorqueue.Store over the hive's App client (hivecommons/hive#27370). Stage labels go
// through the client's one stage writer (Client.StageWriter, ADR-0025);
// every other label and the claim ledger comment are plain App writes.
//
// The writes are solicited: an enrolled agent asked for each one through a
// tool call contributortrust.Policy authorized. They still stop where the
// operator stopped the hive writing (ContributorWritesRefused).
type contributorStore struct {
	client func() *Client
}

// NewContributorStore returns a contributorqueue.Store over the client that
// client returns at each call, so a service built on it follows a client
// swapped at runtime. A nil client answers ErrNoGitHubClient.
func NewContributorStore(client func() *Client) contributorqueue.Store {
	return &contributorStore{client: client}
}

func (s *contributorStore) live() (*Client, error) {
	c := s.client()
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	return c, nil
}

// writer is live for a write on repo: it refuses where the operator turned
// the hive's writes off.
func (s *contributorStore) writer(repo string) (*Client, error) {
	c, err := s.live()
	if err != nil {
		return nil, err
	}
	if why := c.ContributorWritesRefused(repo); why != "" {
		return nil, &contributorqueue.ErrRepoReadOnly{Repo: repo, Reason: why}
	}
	return c, nil
}

// ContributorWritesRefused says why the contributor MCP may not write on
// repo, or "" when it may: the operator paused the repository, or its
// write-back mode forbids the ledger comment and labels a claim is made of.
func (c *Client) ContributorWritesRefused(repo string) string {
	g := c.WritebackGate()
	if g == nil {
		return ""
	}
	if info, paused := g.RepoPaused(repo); paused {
		return writeback.RepoPausedDetail(repo, info)
	}
	switch mode := g.Config().RepoModeFor(repo); mode {
	case writeback.RepoModeOff, writeback.RepoModeIssuesOnly, writeback.RepoModeLabelsOnly:
		return fmt.Sprintf("its write-back mode is %q", string(mode))
	}
	return ""
}

func (s *contributorStore) ListIssues(ctx context.Context, repo, label string) ([]contributorqueue.Issue, error) {
	c, err := s.live()
	if err != nil {
		return nil, err
	}
	owner, name := c.splitRepo(repo)
	if err := validateRepoRef(owner, name); err != nil {
		return nil, err
	}
	ctx = WithRESTCaller(ctx, "hive:contributor_mcp")
	opts := &gh.IssueListByRepoOptions{State: "open", Labels: []string{label}, ListOptions: gh.ListOptions{PerPage: 100}}
	var out []contributorqueue.Issue
	for {
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, name, opts)
		if err != nil {
			return nil, fmt.Errorf("listing %s issues on %s: %w", label, repo, err)
		}
		for _, is := range issues {
			if is.IsPullRequest() {
				continue
			}
			item := contributorIssue(contributorqueue.Ref{Repo: repo, Number: is.GetNumber()}, is)
			item.CommentsOmitted = is.GetComments() > 0
			out = append(out, item)
		}
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.ListOptions.Page = resp.NextPage
	}
}

func (s *contributorStore) Issue(ctx context.Context, ref contributorqueue.Ref) (contributorqueue.Issue, error) {
	c, err := s.live()
	if err != nil {
		return contributorqueue.Issue{}, err
	}
	owner, name := c.splitRepo(ref.Repo)
	if err := validateRepoRef(owner, name); err != nil {
		return contributorqueue.Issue{}, err
	}
	ctx = WithRESTCaller(ctx, "hive:contributor_mcp")
	is, _, err := c.client.Issues.Get(ctx, owner, name, ref.Number)
	if err != nil {
		switch githubStatusOf(err) {
		case http.StatusNotFound, http.StatusGone:
			return contributorqueue.Issue{}, &contributorqueue.ErrNoIssue{Ref: ref, Reason: "no such issue"}
		}
		return contributorqueue.Issue{}, fmt.Errorf("reading %s: %w", ref, err)
	}
	if is.IsPullRequest() {
		return contributorqueue.Issue{}, &contributorqueue.ErrNoIssue{Ref: ref, Reason: "is a pull request, not an issue"}
	}
	// GitHub redirects a transferred issue to its new repository, which the
	// agent may not have been granted.
	if at := is.GetRepositoryURL(); at != "" && !strings.HasSuffix(strings.ToLower(at), "/repos/"+strings.ToLower(owner+"/"+name)) {
		return contributorqueue.Issue{}, &contributorqueue.ErrNoIssue{Ref: ref, Reason: "moved to another repository"}
	}
	out := contributorIssue(ref, is)
	comments, err := c.listIssueComments(ctx, owner, name, ref.Number)
	if err != nil {
		return contributorqueue.Issue{}, err
	}
	for _, cm := range comments {
		out.Comments = append(out.Comments, contributorqueue.Comment{ID: cm.GetID(), Body: cm.GetBody(), Author: safeGetLogin(cm.GetUser()), CreatedAt: cm.GetCreatedAt().Time})
	}
	return out, nil
}

func contributorIssue(ref contributorqueue.Ref, is *gh.Issue) contributorqueue.Issue {
	out := contributorqueue.Issue{
		Ref: ref, Title: is.GetTitle(), Body: is.GetBody(), URL: is.GetHTMLURL(),
		Labels: extractLabels(is.Labels), Closed: strings.EqualFold(is.GetState(), "closed"),
		UpdatedAt: is.GetUpdatedAt().Time, DueAt: is.GetMilestone().GetDueOn().Time,
	}
	for _, a := range is.Assignees {
		out.Assignees = append(out.Assignees, safeGetLogin(a))
	}
	return out
}

func (s *contributorStore) AddIssueLabels(ctx context.Context, ref contributorqueue.Ref, labels ...string) error {
	c, err := s.writer(ref.Repo)
	if err != nil {
		return err
	}
	stage := stagelabels.None
	var plain []string
	for _, l := range labels {
		if st, ok := stagelabels.StageOfLabel(l); ok {
			if stage.Before(st) {
				stage = st
			}
			continue
		}
		plain = append(plain, l)
	}
	if err := c.addContributorLabels(ctx, ref, plain); err != nil {
		return err
	}
	if stage == stagelabels.None {
		return nil
	}
	return c.moveContributorStage(ctx, ref, func([]string) (stagelabels.Stage, bool) { return stage, true })
}

func (s *contributorStore) RemoveIssueLabel(ctx context.Context, ref contributorqueue.Ref, label string) error {
	c, err := s.writer(ref.Repo)
	if err != nil {
		return err
	}
	if !stagelabels.IsStageLabel(label) {
		return c.removeContributorLabel(ctx, ref, label)
	}
	return c.moveContributorStage(ctx, ref, func(have []string) (stagelabels.Stage, bool) {
		if !issueHasLabel(have, label) {
			return stagelabels.None, false
		}
		var rest []string
		for _, l := range have {
			if !strings.EqualFold(l, label) {
				rest = append(rest, l)
			}
		}
		return stagelabels.Current(rest), true
	})
}

func (c *Client) addContributorLabels(ctx context.Context, ref contributorqueue.Ref, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	return c.AddLabelsFresh(ctx, ref.Repo, ref.Number, labels...) // writeback:solicited the enrolled agent's own tool call
}

func (c *Client) removeContributorLabel(ctx context.Context, ref contributorqueue.Ref, label string) error {
	return c.RemoveLabelsFresh(ctx, ref.Repo, ref.Number, label) // writeback:solicited the enrolled agent's own tool call
}

// moveContributorStage puts the issue at the stage target answers for the
// labels it carries now; target's false means nothing to do. The write is
// the stage writer's, keeping the role, health and same-stage spelling it
// finds, as the claim hooks do (stagelabels.EnforceStageAdding). An issue
// parked on a person is left alone: an agent's tool call is not an answer.
func (c *Client) moveContributorStage(ctx context.Context, ref contributorqueue.Ref, target func(have []string) (stagelabels.Stage, bool)) error {
	owner, name := c.splitRepo(ref.Repo)
	have, err := c.StageLabeler().Labels(ctx, owner, name, ref.Number)
	if err != nil {
		return fmt.Errorf("reading labels of %s: %w", ref, err)
	}
	stage, ok := target(have)
	if !ok {
		return nil
	}
	want := stagelabels.Desired{Stage: stage, Role: stagelabels.RoleOf(have)}
	for _, l := range have {
		if l == stagelabels.StalledLabel {
			want.Stalled = true
		}
		st, ok := stagelabels.StageOfLabel(l)
		if !ok {
			continue
		}
		if st == stagelabels.IssueNeedsDecision && stage != st {
			return &contributorqueue.ErrHeld{Ref: ref, Label: l}
		}
		if st == stage && want.StageLabel == "" {
			want.StageLabel = strings.TrimSpace(l)
		}
	}
	out, err := c.StageWriter().Apply(ctx, c.IssueStageRef(ref.Repo, ref.Number), have, want)
	switch {
	case err != nil:
		return fmt.Errorf("moving the stage of %s: %w", ref, err)
	case out.Suppressed:
		return &contributorqueue.ErrRepoReadOnly{Repo: ref.Repo, Reason: out.SuppressedReason}
	case out.Stage != stage:
		return fmt.Errorf("moving the stage of %s: another writer moved the issue first", ref)
	}
	return nil
}

// CreateComment posts the claim ledger comment and returns its ID. It is
// CreateIssueComment with the ID kept: canary-gated, scrubbed and journaled
// the same way. It posts only a body carrying the ledger marker: that marker is
// how a later sweep finds the comment and edits it in place (UpdateComment)
// instead of posting another.
func (s *contributorStore) CreateComment(ctx context.Context, ref contributorqueue.Ref, body string) (int64, error) {
	c, err := s.writer(ref.Repo)
	if err != nil {
		return 0, err
	}
	if _, _, ok := contributorqueue.ParseMarker(body); !ok {
		return 0, fmt.Errorf("refusing to post a claim ledger comment without its marker on %s", ref)
	}
	if err := c.contributorCanary(ref.Repo, body); err != nil {
		return 0, err
	}
	body = logscrub.ScrubString(body)
	owner, name := c.splitRepo(ref.Repo)
	var id int64
	_, err = effects.ExecuteReconciling(ctx, c.mutationBoundary(), effects.Claim{
		Repo:   owner + "/" + name,
		Kind:   effects.KindIssueComment,
		Target: strconv.Itoa(ref.Number),
		Inputs: map[string]string{"body": effects.StableDigest(body)},
	}, func(ctx context.Context) (effects.ExternalState, error) {
		return c.observeIssueComment(ctx, owner, name, ref.Number, body)
	}, effects.DefaultUnresolvedTTL, func(ctx context.Context) (effects.Result, error) {
		comment, _, apiErr := c.client.Issues.CreateComment(ctx, owner, name, ref.Number, &gh.IssueComment{Body: gh.Ptr(body)}) // writeback:solicited the claim ledger entry an enrolled agent asked for
		if apiErr != nil && isDefiniteIssueRefusal(apiErr) {
			return effects.Result{}, effects.NotApplied(apiErr)
		}
		id = comment.GetID()
		return effects.Result{Provenance: comment.GetHTMLURL()}, apiErr
	})
	if err == nil {
		c.noteCommentCreated()
	}
	c.recordNotificationWrite(ctx, notificationWrite{kind: notificationWriteComment, repo: owner + "/" + name, item: ref.Number, body: body, err: err})
	if err != nil {
		return 0, fmt.Errorf("posting the claim ledger comment on %s: %w", ref, err)
	}
	if id != 0 {
		return id, nil
	}
	// The journal found the comment already posted (a retry after an
	// ambiguous failure): the ID is on the issue.
	comments, err := c.listIssueComments(ctx, owner, name, ref.Number)
	if err != nil {
		return 0, err
	}
	for i := len(comments) - 1; i >= 0; i-- {
		if strings.EqualFold(safeGetLogin(comments[i].GetUser()), c.AppBotLogin()) && normalizeReviewBody(comments[i].GetBody()) == normalizeReviewBody(body) {
			return comments[i].GetID(), nil
		}
	}
	return 0, fmt.Errorf("the claim ledger comment on %s was journaled but is not on the issue", ref)
}

func (s *contributorStore) UpdateComment(ctx context.Context, ref contributorqueue.Ref, id int64, body string) error {
	c, err := s.writer(ref.Repo)
	if err != nil {
		return err
	}
	if err := c.contributorCanary(ref.Repo, body); err != nil {
		return err
	}
	if err := c.EditIssueComment(ctx, ref.Repo, id, body); err != nil {
		return fmt.Errorf("editing the claim ledger comment on %s: %w", ref, err)
	}
	c.noteCommentEdited()
	return nil
}

func (c *Client) contributorCanary(repo, body string) error {
	if leak, ok := c.scanCanaryText(body, "contributor-mcp:"+repo); ok && c.canaryFailClosed {
		return fmt.Errorf("ioscan canary leak detected: agent=%s source=%s", leak.Agent, leak.Source)
	}
	return nil
}

var pullPathRe = regexp.MustCompile(`^/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]{0,9})/?$`)

// ParsePullRequestURL reads a pull request web URL on the GitHub host this
// client serves. Any other host, scheme or path is refused, so a caller's
// URL can never choose the server the hive talks to.
func (c *Client) ParsePullRequestURL(raw string) (repo string, number int, err error) {
	if c == nil || c.client == nil {
		return "", 0, ErrNoGitHubClient
	}
	refused := func(why string) error { return &contributorqueue.ErrPR{URL: raw, Reason: why} }
	u, parseErr := url.Parse(raw)
	if parseErr != nil || u.Scheme != "https" || u.User != nil {
		return "", 0, refused("not an https pull request URL")
	}
	host := "github.com"
	if c.client.BaseURL != nil {
		if web, webErr := url.Parse(webBaseURLForAPI(c.client.BaseURL.String())); webErr == nil && web.Host != "" {
			host = web.Host
		}
	}
	if !strings.EqualFold(u.Host, host) {
		return "", 0, refused("not on " + host)
	}
	m := pullPathRe.FindStringSubmatch(u.Path)
	if m == nil {
		return "", 0, refused("not a pull request URL")
	}
	number, err = strconv.Atoi(m[2])
	if err != nil {
		return "", 0, refused("not a pull request URL")
	}
	return m[1], number, nil
}

func (s *contributorStore) PullRequest(ctx context.Context, raw string) (contributorqueue.PullRequest, error) {
	c, err := s.live()
	if err != nil {
		return contributorqueue.PullRequest{}, err
	}
	repo, number, err := c.ParsePullRequestURL(raw)
	if err != nil {
		return contributorqueue.PullRequest{}, err
	}
	owner, name := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:contributor_mcp"), owner, name, number)
	if err != nil {
		if githubStatusOf(err) == http.StatusNotFound {
			return contributorqueue.PullRequest{}, &contributorqueue.ErrPR{URL: raw, Reason: "no such pull request"}
		}
		return contributorqueue.PullRequest{}, fmt.Errorf("reading %s: %w", raw, err)
	}
	full := pr.GetBase().GetRepo().GetFullName()
	if full == "" {
		return contributorqueue.PullRequest{}, errors.New("GitHub answered a pull request without its repository")
	}
	return contributorqueue.PullRequest{
		Repo: full, Number: pr.GetNumber(), URL: pr.GetHTMLURL(), Title: pr.GetTitle(), Body: pr.GetBody(),
		State: pr.GetState(), Draft: pr.GetDraft(), Author: safeGetLogin(pr.GetUser()),
	}, nil
}
