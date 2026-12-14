//go:build gitlab_smoke

// GitLab smoke: runs the minimal governor loop (read issue → kick → merge via
// forge.Merger) against a live, throwaway self-managed GitLab CE instance
// seeded by .github/workflows/gitlab-smoke.yml. It mirrors
// forgejo_smoke_test.go, is excluded from the normal test run by the
// gitlab_smoke build tag and needs:
//
//	GITLAB_URL   instance root, e.g. http://127.0.0.1:8929
//	GITLAB_TOKEN personal access token with the api scope
//	GITLAB_REPO  seeded "namespace/path" project slug
//	GITLAB_ISSUE seeded issue iid
//	GITLAB_MR    seeded merge request iid
package forge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/forge"
)

const gitLabSmokeKickLabel = "hive/kicked"

func gitLabSmokeEnv(t *testing.T, key string) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		t.Fatalf("%s is required for the GitLab smoke", key)
	}
	return v
}

func gitLabSmokeEnvInt(t *testing.T, key string) int {
	t.Helper()
	n, err := strconv.Atoi(gitLabSmokeEnv(t, key))
	if err != nil || n <= 0 {
		t.Fatalf("%s must be a positive integer: %v", key, err)
	}
	return n
}

// gitLabSmokeGet reads a REST v4 endpoint straight from the API, so the
// adapter's writes are verified independently of the adapter itself.
func gitLabSmokeGet(ctx context.Context, baseURL, token, endpoint string, out any) error {
	u := strings.TrimRight(baseURL, "/") + "/api/v4" + endpoint
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("PRIVATE-TOKEN", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %d", endpoint, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func TestGitLabSmoke(t *testing.T) {
	baseURL := gitLabSmokeEnv(t, "GITLAB_URL")
	token := gitLabSmokeEnv(t, "GITLAB_TOKEN")
	repo := gitLabSmokeEnv(t, "GITLAB_REPO")
	issueNum := gitLabSmokeEnvInt(t, "GITLAB_ISSUE")
	mrNum := gitLabSmokeEnvInt(t, "GITLAB_MR")
	project := url.PathEscape(repo)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	f, err := forge.NewForge(forge.KindGitLab, token, forge.Options{BaseURL: baseURL})
	if err != nil {
		t.Fatalf("NewForge(%q): %v", forge.KindGitLab, err)
	}
	if f.Kind() != forge.KindGitLab {
		t.Fatalf("Kind() = %q, want %q", f.Kind(), forge.KindGitLab)
	}
	merger, ok := f.(forge.Merger)
	if !ok {
		t.Fatalf("%T does not implement forge.Merger", f)
	}

	r, err := f.GetRepo(ctx, repo)
	if err != nil {
		t.Fatalf("GetRepo: %v", err)
	}
	if r.FullName != repo {
		t.Fatalf("GetRepo FullName = %q, want %q", r.FullName, repo)
	}

	// 1. Read: the governor's scan finds the seeded issue and merge request.
	issues, err := f.ListOpenIssues(ctx, repo)
	if err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	foundIssue := false
	for _, is := range issues {
		if is.Number == issueNum {
			foundIssue = true
		}
	}
	if !foundIssue {
		t.Fatalf("seeded issue #%d not among %d open issues", issueNum, len(issues))
	}
	crs, err := f.ListOpenChangeRequests(ctx, repo)
	if err != nil {
		t.Fatalf("ListOpenChangeRequests: %v", err)
	}
	var cr *forge.ChangeRequest
	for i := range crs {
		if crs[i].Number == mrNum {
			cr = &crs[i]
		}
	}
	if cr == nil {
		t.Fatalf("seeded MR !%d not among %d open change requests", mrNum, len(crs))
	}
	if cr.HeadSHA == "" {
		t.Fatalf("seeded MR !%d has no head SHA", mrNum)
	}

	// 2. Kick: the governor's forge writes on a kick are "post the evidence,
	// then label it" (forge.IssueWriter).
	kickBody := fmt.Sprintf("hive gitlab smoke kick %d", time.Now().UnixNano())
	if err := f.CreateIssueComment(ctx, repo, issueNum, kickBody); err != nil {
		t.Fatalf("CreateIssueComment: %v", err)
	}
	if err := f.AddLabels(ctx, repo, issueNum, []string{gitLabSmokeKickLabel}); err != nil {
		t.Fatalf("AddLabels: %v", err)
	}
	var notes []struct {
		Body string `json:"body"`
	}
	if err := gitLabSmokeGet(ctx, baseURL, token, fmt.Sprintf("/projects/%s/issues/%d/notes?per_page=100", project, issueNum), &notes); err != nil {
		t.Fatalf("reading kick comment back: %v", err)
	}
	kicked := false
	for _, n := range notes {
		if n.Body == kickBody {
			kicked = true
		}
	}
	if !kicked {
		t.Fatalf("kick comment not found on issue #%d", issueNum)
	}
	issues, err = f.ListOpenIssues(ctx, repo)
	if err != nil {
		t.Fatalf("ListOpenIssues after kick: %v", err)
	}
	labelled := false
	for _, is := range issues {
		if is.Number != issueNum {
			continue
		}
		for _, l := range is.Labels {
			if l == gitLabSmokeKickLabel {
				labelled = true
			}
		}
	}
	if !labelled {
		t.Fatalf("issue #%d missing %q label after kick", issueNum, gitLabSmokeKickLabel)
	}

	// 3. Merge via forge.Merger, through the hold gate. The hold label must
	// land on the merge request itself: GitLab numbers issues and merge
	// requests independently.
	opts := forge.MergeOptions{Strategy: string(forge.MergeStrategyMerge), HeadSHA: cr.HeadSHA}
	if err := f.SetHold(ctx, repo, mrNum, true); err != nil {
		t.Fatalf("SetHold(true): %v", err)
	}
	if err := merger.Merge(ctx, repo, mrNum, opts); !errors.Is(err, forge.ErrHoldActive) {
		t.Fatalf("Merge with hold = %v, want ErrHoldActive", err)
	}
	if err := f.SetHold(ctx, repo, mrNum, false); err != nil {
		t.Fatalf("SetHold(false): %v", err)
	}
	// GitLab computes mergeability asynchronously (Sidekiq), so a freshly
	// seeded merge request can briefly report not-mergeable.
	deadline := time.Now().Add(3 * time.Minute)
	for {
		err = merger.Merge(ctx, repo, mrNum, opts)
		if err == nil || !errors.Is(err, forge.ErrNotMergeable) || time.Now().After(deadline) {
			break
		}
		t.Logf("MR !%d not mergeable yet, retrying: %v", mrNum, err)
		select {
		case <-ctx.Done():
			t.Fatalf("context done while waiting for mergeability: %v", ctx.Err())
		case <-time.After(5 * time.Second):
		}
	}
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}

	var mr struct {
		State string `json:"state"`
	}
	if err := gitLabSmokeGet(ctx, baseURL, token, fmt.Sprintf("/projects/%s/merge_requests/%d", project, mrNum), &mr); err != nil {
		t.Fatalf("reading MR !%d back: %v", mrNum, err)
	}
	if mr.State != "merged" {
		t.Fatalf("MR !%d state = %q after merge, want merged", mrNum, mr.State)
	}
	crs, err = f.ListOpenChangeRequests(ctx, repo)
	if err != nil {
		t.Fatalf("ListOpenChangeRequests after merge: %v", err)
	}
	for _, c := range crs {
		if c.Number == mrNum {
			t.Fatalf("MR !%d still open after merge", mrNum)
		}
	}
	if err := merger.Merge(ctx, repo, mrNum, opts); !errors.Is(err, forge.ErrAlreadyMerged) {
		t.Fatalf("second Merge = %v, want ErrAlreadyMerged", err)
	}
}
