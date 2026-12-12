package hub

// GitHub plumbing for the self-report relay (hivecommons/hive#11868),
// split out of selfreport_relay.go so that file stays under the Go file-size
// ratchet. The request handler and its validation live in selfreport_relay.go.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/fleetreport"
)

func writeSelfReportRelayResponse(w http.ResponseWriter, status int, resp selfReportRelayResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown"
	}
	return s
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// findSelfReportIssueByFingerprint searches open issues for the fingerprint
// marker. Returns zero Number when nothing matches.
func findSelfReportIssueByFingerprint(ctx context.Context, client *http.Client, apiBase, token, owner, repo, fingerprint string) (feedbackIssueResult, error) {
	return findSelfReportIssueByFingerprintIn(ctx, client, apiBase, token, owner, repo, fingerprint, true)
}

// findSelfReportIssueByFingerprintAnyState is findSelfReportIssueByFingerprint
// over open and closed issues: an open match wins; otherwise the most
// recently closed one is returned with Closed/ClosedAt set.
func findSelfReportIssueByFingerprintAnyState(ctx context.Context, client *http.Client, apiBase, token, owner, repo, fingerprint string) (feedbackIssueResult, error) {
	return findSelfReportIssueByFingerprintIn(ctx, client, apiBase, token, owner, repo, fingerprint, false)
}

func findSelfReportIssueByFingerprintIn(ctx context.Context, client *http.Client, apiBase, token, owner, repo, fingerprint string, openOnly bool) (feedbackIssueResult, error) {
	ctx = hubGitHubCallerContext(ctx, "selfreport_search")
	state := " is:open"
	if !openOnly {
		state = ""
	}
	q := fmt.Sprintf("repo:%s/%s is:issue%s in:body %q", owner, repo, state, "hive-fleet-fingerprint:"+fingerprint)
	u := strings.TrimRight(apiBase, "/") + "/search/issues?per_page=10&sort=updated&order=desc&q=" + url.QueryEscape(q)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return feedbackIssueResult{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return feedbackIssueResult{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return feedbackIssueResult{}, fmt.Errorf("github search: %d", resp.StatusCode)
	}
	var out struct {
		Items []struct {
			Number   int        `json:"number"`
			HTMLURL  string     `json:"html_url"`
			Body     string     `json:"body"`
			State    string     `json:"state"`
			ClosedAt *time.Time `json:"closed_at"`
			Labels   []struct {
				Name string `json:"name"`
			} `json:"labels"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return feedbackIssueResult{}, err
	}
	var closed feedbackIssueResult
	for _, it := range out.Items {
		if !strings.Contains(it.Body, "hive-fleet-fingerprint:"+fingerprint) {
			continue
		}
		labels := make([]string, 0, len(it.Labels))
		for _, l := range it.Labels {
			labels = append(labels, l.Name)
		}
		res := feedbackIssueResult{Number: it.Number, URL: it.HTMLURL, Body: it.Body, Labels: labels}
		if it.State == "closed" {
			if openOnly {
				continue
			}
			res.Closed = true
			if it.ClosedAt != nil {
				res.ClosedAt = it.ClosedAt.UTC()
			} else {
				res.ClosedAt = time.Now().UTC()
			}
			if closed.Number == 0 || res.ClosedAt.After(closed.ClosedAt) {
				closed = res
			}
			continue
		}
		return res, nil
	}
	return closed, nil
}

func postHubGitHubIssueComment(ctx context.Context, client *http.Client, apiBase, token, owner, repo string, number int, body string) (int, error) {
	ctx = hubGitHubCallerContext(ctx, "selfreport_comment")
	data, _ := json.Marshal(map[string]string{"body": body})
	u := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments", strings.TrimRight(apiBase, "/"), owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("github create comment: %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

// upsertHubSelfReportSeenLog folds one relayed "also seen" sighting into the
// hub's single seen-log comment on the issue (hivecommons/hive#18608): the
// first join posts it, later joins edit it in place, so a fleet-report issue
// no longer gains a notifying comment per relayed sighting. Only a comment
// the hub's App wrote (botLogin) is edited; with no known login any author
// carrying the marker is accepted. A failed comment listing falls back to a
// new comment so a join is never lost.
func upsertHubSelfReportSeenLog(ctx context.Context, client *http.Client, apiBase, token, owner, repo string, number int, botLogin, sighting string) error {
	existing, err := findHubSelfReportSeenLog(ctx, client, apiBase, token, owner, repo, number, botLogin)
	if err == nil && existing.ID > 0 {
		body := fleetreport.SeenLog(existing.Body, sighting)
		if body == existing.Body {
			return nil
		}
		return patchHubGitHubIssueComment(ctx, client, apiBase, token, owner, repo, existing.ID, body)
	}
	_, err = postHubGitHubIssueComment(ctx, client, apiBase, token, owner, repo, number, fleetreport.SeenLog("", sighting))
	return err
}

type hubIssueComment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

// hubSeenLogMaxPages bounds the comment pages scanned for the seen log.
const hubSeenLogMaxPages = 10

func findHubSelfReportSeenLog(ctx context.Context, client *http.Client, apiBase, token, owner, repo string, number int, botLogin string) (hubIssueComment, error) {
	ctx = hubGitHubCallerContext(ctx, "selfreport_seen_log")
	for page := 1; page <= hubSeenLogMaxPages; page++ {
		u := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments?per_page=100&page=%d", strings.TrimRight(apiBase, "/"), owner, repo, number, page)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return hubIssueComment{}, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return hubIssueComment{}, err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return hubIssueComment{}, fmt.Errorf("github list comments: %d", resp.StatusCode)
		}
		var comments []hubIssueComment
		if err := json.Unmarshal(raw, &comments); err != nil {
			return hubIssueComment{}, err
		}
		for _, cm := range comments {
			if !strings.Contains(cm.Body, fleetreport.SeenLogMarker) {
				continue
			}
			if botLogin != "" && !strings.EqualFold(cm.User.Login, botLogin) {
				continue
			}
			return cm, nil
		}
		if len(comments) < 100 {
			break
		}
	}
	return hubIssueComment{}, nil
}

func patchHubGitHubIssueComment(ctx context.Context, client *http.Client, apiBase, token, owner, repo string, id int64, body string) error {
	ctx = hubGitHubCallerContext(ctx, "selfreport_seen_log")
	data, _ := json.Marshal(map[string]string{"body": body})
	u := fmt.Sprintf("%s/repos/%s/%s/issues/comments/%d", strings.TrimRight(apiBase, "/"), owner, repo, id)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, u, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github edit comment: %d", resp.StatusCode)
	}
	return nil
}

func patchHubGitHubIssueBody(ctx context.Context, client *http.Client, apiBase, token, owner, repo string, number int, body string) error {
	ctx = hubGitHubCallerContext(ctx, "selfreport_affected")
	data, _ := json.Marshal(map[string]string{"body": body})
	u := fmt.Sprintf("%s/repos/%s/%s/issues/%d", strings.TrimRight(apiBase, "/"), owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, u, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github edit issue: %d", resp.StatusCode)
	}
	return nil
}

func closeHubGitHubIssue(ctx context.Context, client *http.Client, apiBase, token, owner, repo string, number int) error {
	ctx = hubGitHubCallerContext(ctx, "selfreport_recover")
	data, _ := json.Marshal(map[string]string{"state": "closed", "state_reason": "completed"})
	u := fmt.Sprintf("%s/repos/%s/%s/issues/%d", strings.TrimRight(apiBase, "/"), owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, u, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github close issue: %d", resp.StatusCode)
	}
	return nil
}

func postHubGitHubIssueLabels(ctx context.Context, client *http.Client, apiBase, token, owner, repo string, number int, labels []string) error {
	ctx = hubGitHubCallerContext(ctx, "selfreport_labels")
	data, _ := json.Marshal(map[string][]string{"labels": labels})
	u := fmt.Sprintf("%s/repos/%s/%s/issues/%d/labels", strings.TrimRight(apiBase, "/"), owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github add labels: %d", resp.StatusCode)
	}
	return nil
}

// findSimilarSelfReportIssue is the hub's class-level join-first search,
// mirroring the github package's: open hive/selfreport issues mentioning the
// class, then open issues whose title/body mention one of its keywords. A
// class without keywords (the catch-all) never joins by class alone
// (#14256). Bounded to two searches.
func findSimilarSelfReportIssue(ctx context.Context, client *http.Client, apiBase, token, owner, repo, class string) (feedbackIssueResult, error) {
	class = logscrub.ScrubString(strings.TrimSpace(class))
	spec, ok := fleetreport.Classes[class]
	if !ok || len(spec.Keywords) == 0 {
		return feedbackIssueResult{}, nil
	}
	q := fmt.Sprintf("repo:%s/%s is:issue is:open label:%s %q", owner, repo, selfReportRelayLabel, class)
	if res, err := firstOpenSelfReportIssueMatching(ctx, client, apiBase, token, q); err != nil || res.Number > 0 {
		return res, err
	}
	parts := make([]string, 0, len(spec.Keywords))
	for _, kw := range spec.Keywords {
		parts = append(parts, fmt.Sprintf("%q", kw))
	}
	q = fmt.Sprintf("repo:%s/%s is:issue is:open in:title,body %s", owner, repo, strings.Join(parts, " OR "))
	return firstOpenSelfReportIssueMatching(ctx, client, apiBase, token, q)
}

func firstOpenSelfReportIssueMatching(ctx context.Context, client *http.Client, apiBase, token, q string) (feedbackIssueResult, error) {
	ctx = hubGitHubCallerContext(ctx, "selfreport_search")
	u := strings.TrimRight(apiBase, "/") + "/search/issues?per_page=10&sort=created&order=asc&q=" + url.QueryEscape(q)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return feedbackIssueResult{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return feedbackIssueResult{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return feedbackIssueResult{}, fmt.Errorf("github search: %d", resp.StatusCode)
	}
	var out struct {
		Items []struct {
			Number      int             `json:"number"`
			HTMLURL     string          `json:"html_url"`
			Body        string          `json:"body"`
			State       string          `json:"state"`
			PullRequest json.RawMessage `json:"pull_request"`
			Labels      []struct {
				Name string `json:"name"`
			} `json:"labels"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return feedbackIssueResult{}, err
	}
	for _, it := range out.Items {
		if len(it.PullRequest) > 0 || it.State == "closed" {
			continue
		}
		labels := make([]string, 0, len(it.Labels))
		for _, l := range it.Labels {
			labels = append(labels, l.Name)
		}
		return feedbackIssueResult{Number: it.Number, URL: it.HTMLURL, Body: it.Body, Labels: labels}, nil
	}
	return feedbackIssueResult{}, nil
}
