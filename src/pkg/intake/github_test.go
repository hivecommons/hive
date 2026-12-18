package intake

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

type fakeCreator struct {
	req github.CreateIssueRequest
	res github.CreateIssueResult
	err error
}

func (f *fakeCreator) CreateIssue(_ context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error) {
	f.req = req
	return f.res, f.err
}

func TestGitHubFiler_NilClientFailsClosed(t *testing.T) {
	if _, err := (GitHubFiler{}).FileIssue(context.Background(), Draft{Repo: "acme/widgets", Title: "x"}); !errors.Is(err, ErrNoClient) {
		t.Fatalf("err = %v, want ErrNoClient", err)
	}
}

func TestGitHubFiler_FilesThroughCentralCreateIssue(t *testing.T) {
	c := &fakeCreator{res: github.CreateIssueResult{Number: 42, URL: "https://example.test/issues/42", AlreadyExisted: true}}
	d := Draft{Repo: "acme/widgets", Title: "🐛 stale badge", Body: "details", Labels: []string{"triage/accepted"}}

	filed, err := GitHubFiler{Client: c}.FileIssue(context.Background(), d)
	if err != nil {
		t.Fatalf("FileIssue: %v", err)
	}
	if filed.Number != 42 || filed.URL != "https://example.test/issues/42" || !filed.AlreadyExisted {
		t.Errorf("filed = %+v", filed)
	}
	if c.req.Repo != d.Repo || c.req.Title != d.Title || c.req.Body != d.Body {
		t.Errorf("request = %+v, want the draft's repo/title/body", c.req)
	}
	if len(c.req.Labels) != 1 || c.req.Labels[0] != "triage/accepted" {
		t.Errorf("labels = %v", c.req.Labels)
	}
	if c.req.Origin != config.OriginSourceIntake {
		t.Errorf("origin = %q, want %q", c.req.Origin, config.OriginSourceIntake)
	}
	if !c.req.SkipSharedPathFold {
		t.Error("SkipSharedPathFold must be set so an operator note is never folded into an open finding")
	}
}

func TestGitHubFiler_ClientErrorPropagates(t *testing.T) {
	want := errors.New("github: 502")
	c := &fakeCreator{err: want}
	if _, err := (GitHubFiler{Client: c}).FileIssue(context.Background(), Draft{Repo: "acme/widgets", Title: "x"}); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

func TestGitHubFiler_RejectedTwinIsAnError(t *testing.T) {
	c := &fakeCreator{res: github.CreateIssueResult{Number: 7, RejectedTwin: true, RejectedReason: "not planned"}}
	filed, err := GitHubFiler{Client: c}.FileIssue(context.Background(), Draft{Repo: "acme/widgets", Title: "x"})
	if err == nil {
		t.Fatal("a rejected twin must surface as an error, not a filed issue")
	}
	if filed.Number != 0 {
		t.Errorf("filed = %+v, want zero", filed)
	}
	for _, want := range []string{"not planned", "#7"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
