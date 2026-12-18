package intake

import (
	"context"
	"errors"
	"fmt"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// IssueCreator is the slice of *github.Client the filer needs.
type IssueCreator interface {
	CreateIssue(ctx context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error)
}

// GitHubFiler files through the hive's central CreateIssue path, so an intake
// issue gets the same label ensure, exact-title dedupe and provenance label
// (origin/intake) as every other hive-filed issue.
type GitHubFiler struct {
	Client IssueCreator
}

// ErrNoClient is returned when the filer has no GitHub client.
var ErrNoClient = errors.New("intake: no GitHub client")

func (f GitHubFiler) FileIssue(ctx context.Context, d Draft) (Filed, error) {
	if f.Client == nil {
		return Filed{}, ErrNoClient
	}
	// SkipSharedPathFold: an operator's note is its own issue even when it
	// names the same file as an open finding; the exact-title reuse still
	// applies, which is what makes a resent message harmless.
	res, err := f.Client.CreateIssue(ctx, github.CreateIssueRequest{ // writeback:solicited a configured operator typed this message to file it
		Repo: d.Repo, Title: d.Title, Body: d.Body, Labels: append([]string(nil), d.Labels...),
		Origin: config.OriginSourceIntake, SkipSharedPathFold: true,
	})
	if err != nil {
		return Filed{}, err
	}
	if res.RejectedTwin {
		return Filed{}, fmt.Errorf("a maintainer closed an earlier issue like this one as %s (#%d)", res.RejectedReason, res.Number)
	}
	return Filed{Number: res.Number, URL: res.URL, AlreadyExisted: res.AlreadyExisted}, nil
}
