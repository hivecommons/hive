package forge

import (
	"context"
	"fmt"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// ChangeRequestStageLabels supplies label I/O for one Enforce on an open
// change request: the change-request counterpart of IssueStageLabels, with
// its own read and its own authorize hook, so a caller's write-back gate
// decides on the pull request's own facts (the separate gate
// IssueStageLabels' contract demands). Implemented by the adapters that can
// both read and label change requests: today only Forgejo, which has the
// PullFacts read and whose /issues/:number endpoints address pull requests
// too (Forgejo numbers issues and pull requests in one space). The Gitea
// adapter has no PullFacts read yet, and the GitLab adapter
// does not implement it — its label writes target the issue tree
// (gitlab_forge.go's write-path note) — so callers skip change-request
// staging there rather than label the wrong namespace.
type ChangeRequestStageLabels interface {
	OpenChangeRequestLabeler(authorize func(PullFacts) error) stagelabels.Labeler
}

// changeRequestLabeler is the Labeler Enforce drives for one change
// request: labels from a fresh PullFacts read, writes only after that read
// and only when authorize accepts it.
type changeRequestLabeler struct {
	observed  PullFacts
	repo      string
	read      func(context.Context, string, int) (PullFacts, error)
	authorize func(PullFacts) error
	add       func(context.Context, string, int, []string) error
	remove    func(context.Context, string, int, string) error
}

func (l *changeRequestLabeler) Labels(ctx context.Context, owner, repo string, number int) ([]string, error) {
	l.observed, l.repo = PullFacts{}, ""
	pf, err := l.read(ctx, owner+"/"+repo, number)
	if err != nil {
		return nil, err
	}
	l.observed, l.repo = pf, owner+"/"+repo
	return pf.Labels, nil
}

func (l *changeRequestLabeler) allowed(repo string, number int) error {
	if l.authorize == nil || l.observed.Number != number || l.repo != repo {
		return fmt.Errorf("forge change request stages: no write-back policy or fresh read for %s#%d", repo, number)
	}
	return l.authorize(l.observed)
}

func (l *changeRequestLabeler) AddLabels(ctx context.Context, owner, repo string, number int, labels []string) error {
	if err := l.allowed(owner+"/"+repo, number); err != nil {
		return err
	}
	return l.add(ctx, owner+"/"+repo, number, labels)
}

func (l *changeRequestLabeler) RemoveLabel(ctx context.Context, owner, repo string, number int, label string) error {
	if err := l.allowed(owner+"/"+repo, number); err != nil {
		return err
	}
	return l.remove(ctx, owner+"/"+repo, number, label)
}

// OpenChangeRequestLabeler returns the Labeler for one Enforce on an open
// change request of this Forgejo repository. The read is
// PullFacts (so it addresses the pull request, not the issue that shares
// its number); the writes are the family's AddLabels and RemoveLabel, whose
// /issues/:number endpoints address pull requests as well.
func (f *forgejoForge) OpenChangeRequestLabeler(authorize func(PullFacts) error) stagelabels.Labeler {
	return &changeRequestLabeler{
		authorize: authorize,
		read: func(ctx context.Context, repo string, number int) (PullFacts, error) {
			pf, err := f.PullFacts(ctx, repo, number)
			if err != nil {
				return PullFacts{}, err
			}
			if pf.Number != number || pf.State != "open" || pf.Merged {
				return PullFacts{}, fmt.Errorf("%s#%d is not an open change request", repo, number)
			}
			return pf, nil
		},
		add:    f.AddLabels,
		remove: f.RemoveLabel,
	}
}
