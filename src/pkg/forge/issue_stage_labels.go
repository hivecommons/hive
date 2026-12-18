package forge

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// IssueStageLabels supplies label I/O for one Enforce on an open issue.
// It must not be used for PRs: contributor write-back needs a separate gate
// and on GitLab issue and merge-request numbers are separate namespaces.
type IssueStageLabels interface {
	OpenIssueLabeler(authorize func(Issue) error) stagelabels.Labeler
}

type issueLabeler struct {
	observed  Issue
	read      func(context.Context, string, int) (Issue, error)
	authorize func(Issue) error
	add       func(context.Context, string, int, []string) error
	remove    func(context.Context, string, int, string) error
}

func (l *issueLabeler) Labels(ctx context.Context, owner, repo string, number int) ([]string, error) {
	l.observed = Issue{}
	issue, err := l.read(ctx, owner+"/"+repo, number)
	if err != nil {
		return nil, err
	}
	l.observed = issue
	return issue.Labels, nil
}

func (l *issueLabeler) allowed(repo string, number int) error {
	if l.authorize == nil || l.observed.Number != number || l.observed.Repo != repo {
		return fmt.Errorf("forge issue stages: no write-back policy or fresh read for %s#%d", repo, number)
	}
	return l.authorize(l.observed)
}

func (l *issueLabeler) AddLabels(ctx context.Context, owner, repo string, number int, labels []string) error {
	if err := l.allowed(owner+"/"+repo, number); err != nil {
		return err
	}
	return l.add(ctx, owner+"/"+repo, number, labels)
}

func (l *issueLabeler) RemoveLabel(ctx context.Context, owner, repo string, number int, label string) error {
	if err := l.allowed(owner+"/"+repo, number); err != nil {
		return err
	}
	return l.remove(ctx, owner+"/"+repo, number, label)
}

func (f *giteaForge) OpenIssueLabeler(authorize func(Issue) error) stagelabels.Labeler {
	// Use the IDs from Enforce's fresh read. Stage names contain a slash
	// and must not become extra path segments in a DELETE by name.
	ids := make(map[string]int64)
	return &issueLabeler{
		authorize: authorize,
		read: func(ctx context.Context, repo string, number int) (Issue, error) {
			owner, name := f.ownerRepo(repo)
			endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(name), number)
			var issue gtIssue
			if err := f.getJSON(ctx, endpoint, nil, &issue); err != nil {
				return Issue{}, err
			}
			if issue.Number != number || issue.PullRequest != nil || issue.State != "open" {
				return Issue{}, fmt.Errorf("%s#%d is not an open issue", repo, number)
			}
			for _, label := range issue.Labels {
				ids[label.Name] = label.ID
			}
			return Issue{Repo: repo, Number: number, Author: issue.User.Login, CreatedAt: issue.CreatedAt, Labels: labelNames(issue.Labels)}, nil
		},
		add: f.AddLabels,
		remove: func(ctx context.Context, repo string, number int, label string) error {
			id := ids[label]
			if id <= 0 {
				return fmt.Errorf("%s#%d: no ID for label %q", repo, number, label)
			}
			return f.RemoveLabel(ctx, repo, number, strconv.FormatInt(id, 10)) // writeback:gated by issueLabeler.RemoveLabel
		},
	}
}

func (f *gitLabForge) OpenIssueLabeler(authorize func(Issue) error) stagelabels.Labeler {
	return &issueLabeler{
		authorize: authorize,
		read: func(ctx context.Context, repo string, number int) (Issue, error) {
			endpoint := fmt.Sprintf("/projects/%s/issues/%d", url.PathEscape(f.projectSlug(repo)), number)
			var issue glIssue
			if err := f.getJSON(ctx, endpoint, nil, &issue); err != nil {
				return Issue{}, err
			}
			if issue.IID != number || issue.State != "opened" {
				return Issue{}, fmt.Errorf("%s#%d is not an open issue", repo, number)
			}
			return Issue{Repo: repo, Number: number, Author: issue.Author.Username, CreatedAt: issue.CreatedAt, Labels: normalizeLabels(issue.Labels)}, nil
		},
		add: f.AddLabels, remove: f.RemoveLabel,
	}
}
