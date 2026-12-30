package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// repoItemDecisionMock is the slice of GitHub the decision endpoint touches:
// permission lookups, one issue (#7, parked) and one PR (#8), label writes,
// comments and the close edit.
type repoItemDecisionMock struct {
	mu          sync.Mutex
	issueLabels []string
	added       []string
	removed     []string
	comments    []string
	edits       []map[string]any
	// prForeign makes PR #8 look like a human opened it; prLabels are the
	// labels pulls/8 reports. prIssueLabels are the labels the issues API
	// reports for PR #8/#9 (a model reply on a PR reads them).
	prForeign     bool
	prLabels      []string
	prIssueLabels []string
	// prAuthor, when set, is PR #8's author login (a Bot); prHeadRef is
	// its head ref. Together they make a dependency bot's branch.
	prAuthor  string
	prHeadRef string
	// prMergeState is PR #8's mergeable_state ("" = clean); prRedCI and
	// prNoCI shape the head's combined status when the state alone does not
	// settle CI (e.g. "blocked").
	prFork bool
	// prNoMaintainerEdits clears maintainer_can_modify on PR #8.
	prNoMaintainerEdits bool
	workflowPath        string
	// prFiles are the filenames GET pulls/8/files lists.
	prFiles      []string
	prMergeState string
	prHeadSHA    string
	updates      int
	prRedCI      bool
	prNoCI       bool
	// prOwners, when set, is the OWNERS file content the base branch's tree
	// lists (approval-label checks read it through GET /git/blobs).
	prOwners string
	// prLabelsPosted records the labels POSTed on PR 8/9, so a later
	// pulls/{n} read shows them sticking, as GitHub would (the
	// approval-label write reads the pull request back).
	prLabelsPosted map[int][]string
	// prTidePending is hivecommons/hive#15722's head: every check green,
	// only the tide merge-metadata context pending (GitHub: "unstable").
	prTidePending bool
	// prCIRunning is hivecommons/hive#18889's head: a real check still
	// running with none failed (GitHub: "unstable"/"blocked", status pending).
	prCIRunning bool
	// prDCORed / prDCOPending shape the head's DCO context alongside a green
	// ci/test: a failing sign-off and one that has not concluded.
	prDCORed     bool
	prDCOPending bool
	// priorComments are the comment bodies GET /comments lists (a prior
	// delegated decision makes a repeat click a no-op).
	priorComments []string
	// issueComments, when set, replaces that listing verbatim, authors and
	// author_associations included: the later write-access comment
	// hivecommons/hive#26502 reads.
	issueComments []map[string]any
	// merges records PUT /pulls/8/merge bodies; reviews the POST /reviews
	// bodies (merge-now / queue-merge, hivecommons/hive#15078).
	merges  []map[string]any
	reviews []map[string]any
	// supersederState / supersederMerged shape GET pulls/90, the hive copy
	// an adoption marker on #8 may name (hivecommons/hive#15052); "" is 404.
	supersederState  string
	supersederMerged bool
	// timeline is what GET /issues/N/timeline answers (nil = empty): the
	// re-park read of hivecommons/hive#15021.
	timeline []map[string]any
	// commitBy maps a head SHA to the login GET /commits/{sha} reports as
	// its committer; an unlisted SHA reads as a person's push.
	commitBy map[string]string
	// prBody is PR #8's body; fixedIssueClosedBy > 0 makes GET /issues/42
	// a closed issue whose closedByPullRequestsReferences names that merged
	// PR (GET /pulls/<n> answers merged with a merge_commit_sha): the
	// already-fixed rung of hivecommons/hive#15289.
	prBody             string
	fixedIssueClosedBy int
	// closedUnmergedPR, when > 0, makes GET /pulls/<n> answer a PR that is
	// closed without merging — a direction that is gone, unlike the merged
	// PR fixedIssueClosedBy serves — for the closed-PR caution of
	// hivecommons/hive#26502.
	closedUnmergedPR int
	// issueTitle / issueBody shape issue #7 (empty = untitled, no body).
	issueTitle, issueBody string
	// issueState shapes GET /issues/7 (empty means open).
	issueState string
	// commentError / editError refuse POST /comments or PATCH /issues/N;
	// removeError refuses every label DELETE, so a park lift can be made to
	// fail as it does when the stage writer cannot take the label off.
	commentError, editError, removeError int
	statusError                          int
	commentBlockText                     string
	commentStarted                       chan struct{}
	// editPaths records each PATCH path alongside edits.
	editPaths []string
	// editEcho, when set, is the issue body PATCH /issues/N answers with.
	editEcho string
	// checkRunsFailures is how many GET /check-runs answer 500 before the
	// mock recovers (api.github.com's intermittent 500 on a long head);
	// checkRunsCalls counts every GET /check-runs.
	checkRunsFailures int
	checkRunsCalls    int
	// prReviews is what GET /pulls/8/reviews answers (empty = no reviews):
	// the open change-request gate of hivecommons/hive#20067.
	prReviews string
}

func newRepoItemDecisionServer(t *testing.T, m *repoItemDecisionMock) *Server {
	t.Helper()
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && (strings.HasSuffix(path, "/collaborators/writer/permission") || strings.HasSuffix(path, "/collaborators/someone/permission")):
			_, _ = io.WriteString(w, `{"permission":"write"}`)
		case r.Method == http.MethodPost && strings.Contains(path, "/statuses/"):
			if m.statusError != 0 {
				w.WriteHeader(m.statusError)
				_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
				return
			}
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/collaborators/reader/permission"):
			_, _ = io.WriteString(w, `{"permission":"read"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/issues/7"):
			labels := make([]map[string]string, 0, len(m.issueLabels))
			for _, label := range m.issueLabels {
				labels = append(labels, map[string]string{"name": label})
			}
			state := m.issueState
			if state == "" {
				state = "open"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": state, "title": m.issueTitle, "body": m.issueBody, "labels": labels, "user": map[string]any{"login": "hive[bot]", "type": "Bot"}})
		case r.Method == http.MethodGet && (strings.HasSuffix(path, "/issues/8") || strings.HasSuffix(path, "/issues/9")):
			n := 8
			if strings.HasSuffix(path, "/issues/9") {
				n = 9
			}
			// prIssueLabels are the labels the issues API reports for the PR
			// (what a model reply on a PR resolves its state from); empty is
			// the label-free PR every other test expects.
			prLabels := make([]map[string]string, 0, len(m.prIssueLabels))
			for _, label := range m.prIssueLabels {
				prLabels = append(prLabels, map[string]string{"name": label})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": "open", "labels": prLabels, "pull_request": map[string]any{"url": "x"}, "user": map[string]any{"login": "hive[bot]", "type": "Bot"}})
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/issues/42"):
			state := "open"
			if m.fixedIssueClosedBy > 0 {
				state = "closed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 42, "state": state, "labels": []any{}, "user": map[string]any{"login": "someone", "type": "User"}})
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/graphql"):
			if m.fixedIssueClosedBy == 0 {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"issue": map[string]any{"closedByPullRequestsReferences": map[string]any{"nodes": []map[string]any{{"number": m.fixedIssueClosedBy, "url": "https://github.com/testorg/testrepo/pull/" + strconv.Itoa(m.fixedIssueClosedBy), "merged": true, "mergedAt": "2026-10-28T11:00:00Z"}}}}}}})
		case r.Method == http.MethodGet && m.fixedIssueClosedBy > 0 && strings.HasSuffix(path, "/pulls/"+strconv.Itoa(m.fixedIssueClosedBy)):
			_ = json.NewEncoder(w).Encode(map[string]any{"number": m.fixedIssueClosedBy, "state": "closed", "merged": true, "merged_at": "2026-10-28T11:00:00Z", "merge_commit_sha": "25de3ba24fa0c0ffee0000000000000000000000", "user": map[string]any{"login": "hive[bot]", "type": "Bot"}, "head": map[string]any{"sha": "cafecafecafecafecafecafecafecafecafecafe"}, "base": map[string]any{"ref": "main"}})
		case r.Method == http.MethodGet && m.closedUnmergedPR > 0 && strings.HasSuffix(path, "/pulls/"+strconv.Itoa(m.closedUnmergedPR)):
			// Closed without merging: the pluk#656 shape — approving the
			// option that names it would follow a direction that is gone
			// (hivecommons/hive#26502). No merged_at, so the merged-PR skip
			// in closedPRRefsInText does not fire.
			_ = json.NewEncoder(w).Encode(map[string]any{"number": m.closedUnmergedPR, "state": "closed", "merged": false, "user": map[string]any{"login": "hive[bot]", "type": "Bot"}, "head": map[string]any{"sha": "deaddeaddeaddeaddeaddeaddeaddeaddeaddead"}, "base": map[string]any{"ref": "main"}})
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls/90"):
			if m.supersederState == "" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 90, "state": m.supersederState, "merged": m.supersederMerged, "user": map[string]any{"login": "hive[bot]", "type": "Bot"}, "head": map[string]any{"sha": "beefbeefbeefbeefbeefbeefbeefbeefbeefbeef"}})
		case r.Method == http.MethodGet && (strings.HasSuffix(path, "/pulls/8") || strings.HasSuffix(path, "/pulls/9")):
			// PR #9 is a second hive PR nested under issue #7 (the per-PR
			// delegated decision); it reads like #8.
			n := 8
			if strings.HasSuffix(path, "/pulls/9") {
				n = 9
			}
			author := map[string]any{"login": "hive[bot]", "type": "Bot"}
			if m.prForeign {
				author = map[string]any{"login": "someone", "type": "User"}
			}
			if m.prAuthor != "" {
				author = map[string]any{"login": m.prAuthor, "type": "Bot"}
			}
			mergeState := m.prMergeState
			if mergeState == "" {
				mergeState = "clean"
			}
			prLabels := make([]map[string]string, 0, len(m.prLabels)+len(m.prLabelsPosted[n]))
			for _, label := range append(slices.Clone(m.prLabels), m.prLabelsPosted[n]...) {
				prLabels = append(prLabels, map[string]string{"name": label})
			}
			headRepo := "testorg/testrepo"
			if m.prFork {
				headRepo = "someone/testrepo"
			}
			headSHA := m.prHeadSHA
			if headSHA == "" {
				headSHA = "feedfacefeedfacefeedfacefeedfacefeedface"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": "open", "body": m.prBody, "labels": prLabels, "user": author, "mergeable": mergeState != "dirty", "mergeable_state": mergeState, "maintainer_can_modify": !m.prNoMaintainerEdits,
				"head": map[string]any{"sha": headSHA, "ref": m.prHeadRef, "repo": map[string]any{"full_name": headRepo}},
				"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "testorg/testrepo"}}})
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/git/ref/heads/main"):
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":"base-tip"}}`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/git/trees/base-tip"):
			tree := "[]"
			if m.prOwners != "" {
				tree = `[{"path":"OWNERS","mode":"100644","type":"blob","sha":"ownersblob"}]`
			}
			_, _ = io.WriteString(w, `{"sha":"base-tip","tree":`+tree+`}`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/git/blobs/ownersblob"):
			_, _ = io.WriteString(w, m.prOwners)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls/8/files"):
			files := make([]map[string]any, 0, len(m.prFiles))
			for _, f := range m.prFiles {
				files = append(files, map[string]any{"filename": f, "status": "modified"})
			}
			_ = json.NewEncoder(w).Encode(files)
		case r.Method == http.MethodGet && strings.Contains(path, "/compare/"):
			files := []map[string]string{}
			if m.workflowPath != "" {
				files = append(files, map[string]string{"filename": m.workflowPath})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
		case r.Method == http.MethodPut && strings.HasSuffix(path, "/pulls/8/update-branch"):
			m.updates++
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"message":"Updating pull request branch."}`)
		case r.Method == http.MethodPut && strings.HasSuffix(path, "/pulls/8/merge"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.merges = append(m.merges, body)
			_, _ = io.WriteString(w, `{"sha":"0ddba11","merged":true,"message":"Pull Request successfully merged"}`)
		case r.Method == http.MethodGet && (strings.HasSuffix(path, "/pulls/8/reviews") || strings.HasSuffix(path, "/pulls/9/reviews")):
			if m.prReviews != "" {
				_, _ = io.WriteString(w, m.prReviews)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/pulls/8/reviews"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.reviews = append(m.reviews, body)
			_, _ = io.WriteString(w, `{"id":1,"state":"APPROVED"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/commits/feedfacefeedfacefeedfacefeedfacefeedface/status"):
			switch {
			case m.prRedCI:
				_, _ = io.WriteString(w, `{"state":"failure","statuses":[{"context":"ci/test","state":"failure"}]}`)
			case m.prNoCI:
				_, _ = io.WriteString(w, `{"state":"pending","statuses":[]}`)
			case m.prCIRunning:
				_, _ = io.WriteString(w, `{"state":"pending","statuses":[{"context":"ci/test","state":"pending"}]}`)
			case m.prTidePending:
				_, _ = io.WriteString(w, `{"state":"pending","statuses":[{"context":"ci/test","state":"success"},{"context":"tide","state":"pending"}]}`)
			case m.prDCORed:
				_, _ = io.WriteString(w, `{"state":"failure","statuses":[{"context":"ci/test","state":"success"},{"context":"DCO","state":"failure"}]}`)
			case m.prDCOPending:
				_, _ = io.WriteString(w, `{"state":"pending","statuses":[{"context":"ci/test","state":"success"},{"context":"DCO","state":"pending"}]}`)
			default:
				_, _ = io.WriteString(w, `{"state":"success","statuses":[{"context":"ci/test","state":"success"}]}`)
			}
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/commits/feedfacefeedfacefeedfacefeedfacefeedface/check-runs"):
			m.checkRunsCalls++
			if m.checkRunsFailures > 0 {
				m.checkRunsFailures--
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, `{"total_count":0,"check_runs":[]}`)
		case r.Method == http.MethodGet && strings.Contains(path, "/commits/") && !strings.HasSuffix(path, "/status") && !strings.HasSuffix(path, "/check-runs"):
			sha := path[strings.LastIndex(path, "/")+1:]
			login, typ := "someone", "User"
			if by, ok := m.commitBy[sha]; ok {
				login = by
				if strings.HasSuffix(by, "[bot]") {
					typ = "Bot"
				}
			}
			who := map[string]any{"login": login, "type": typ}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "author": who, "committer": who, "commit": map[string]any{"author": map[string]any{"name": login, "email": login + "@example.com"}, "committer": map[string]any{"name": login, "email": login + "@example.com"}}})
		case r.Method == http.MethodGet && strings.Contains(path, "/timeline"):
			if m.timeline == nil {
				_, _ = io.WriteString(w, `[]`)
			} else {
				_ = json.NewEncoder(w).Encode(m.timeline)
			}
		case r.Method == http.MethodGet && (strings.HasSuffix(path, "/pulls/8/commits") || strings.HasSuffix(path, "/pulls/8/reviews")):
			// No author activity: the contributor reads as offline.
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/comments"):
			if m.issueComments != nil {
				_ = json.NewEncoder(w).Encode(m.issueComments)
				return
			}
			prior := make([]map[string]any, 0, len(m.priorComments))
			for i, body := range m.priorComments {
				item := map[string]any{"id": i + 1, "body": body, "created_at": "2026-10-28T12:01:00Z"}
				if i == 0 || github.IsAcceptedDecisionReply(body) {
					item["user"] = map[string]any{"login": "hive[bot]"}
				}
				prior = append(prior, item)
			}
			_ = json.NewEncoder(w).Encode(prior)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/comments"):
			if m.commentError != 0 {
				http.Error(w, `{"message":"comment denied"}`, m.commentError)
				return
			}
			var c map[string]string
			_ = json.NewDecoder(r.Body).Decode(&c)
			if m.commentBlockText != "" && strings.Contains(c["body"], m.commentBlockText) {
				close(m.commentStarted)
				<-r.Context().Done()
				return
			}
			m.comments = append(m.comments, c["body"])
			_, _ = io.WriteString(w, `{"id":1}`)
		case r.Method == http.MethodGet && strings.Contains(path, "/labels/"):
			http.NotFound(w, r)
		case r.Method == http.MethodPost && strings.Contains(path, "/issues/") && strings.HasSuffix(path, "/labels"):
			var labels []string
			_ = json.NewDecoder(r.Body).Decode(&labels)
			m.added = append(m.added, labels...)
			// A label POSTed on one of the mocked pull requests shows on its
			// next read, as it would on GitHub.
			if prNum := pathNumberOf(path, "/issues/", "/labels"); prNum == 8 || prNum == 9 {
				if m.prLabelsPosted == nil {
					m.prLabelsPosted = map[int][]string{}
				}
				m.prLabelsPosted[prNum] = append(m.prLabelsPosted[prNum], labels...)
			}
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/labels"):
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodDelete && strings.Contains(path, "/labels/"):
			if m.removeError != 0 {
				http.Error(w, `{"message":"label denied"}`, m.removeError)
				return
			}
			m.removed = append(m.removed, path[strings.LastIndex(path, "/")+1:])
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodPatch && strings.Contains(path, "/issues/"):
			if m.editError != 0 {
				http.Error(w, `{"message":"close denied"}`, m.editError)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.edits = append(m.edits, body)
			m.editPaths = append(m.editPaths, path)
			_ = json.NewEncoder(w).Encode(map[string]any{"body": m.editEcho})
		default:
			t.Logf("unexpected GitHub API request: %s %s", r.Method, path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ghSrv.Close)
	// The decision routes run on a contribute hub whose activity feed is
	// saved by a fire-and-forget goroutine (go h.saveActivity,
	// contribute_ws.go) into the contributors dir the server derives from
	// its temp AgentsDir. That goroutine is not tracked by CloseContributeHub,
	// so it can still be writing when t.TempDir's RemoveAll runs and fails
	// the test at cleanup ("unlinkat …/contributors: directory not empty").
	// Drop the async save and point the hub's disk at a scratch dir, the
	// same hermetic idiom setupContributeEnv and covK2Hub use.
	redirectContributeWSDisk(t, filepath.Join(t.TempDir(), "ws-state"))
	srv := newFullServer(t)
	srv.deps.Config.HiveID = "h1"
	srv.deps.GHClient = github.NewClient("token", "testorg", []string{"testrepo"}, slog.Default(), ghSrv.URL)
	srv.deps.GHClient.SetAppBotLogin("hive[bot]")
	// The PR-detail cache is process-global and keyed by repo+number, so a PR
	// #8 cached by another test (with a different author or labels) would
	// answer GetPRAuthor/GetPRState here instead of this mock. A zero TTL
	// turns cache reads off for this client (hivecommons/hive#15461).
	srv.deps.GHClient.SetPRDetailTTLFunc(func() time.Duration { return 0 })
	store := review.NewHumanChangeRequests("")
	prev := repoItemDecisionChangeRequests
	repoItemDecisionChangeRequests = func() review.HumanChangeRequestStore { return store }
	t.Cleanup(func() { repoItemDecisionChangeRequests = prev })
	return srv
}

func postRepoItemDecision(t *testing.T, srv *Server, number int, user, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/repos/testorg/testrepo/items/"+strconv.Itoa(number)+"/decision", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)
	return w
}

// pathNumberOf extracts the number between two path markers, 0 when there is
// none: pathNumberOf("/repos/o/r/issues/8/labels", "/issues/", "/labels") == 8.
func pathNumberOf(path, before, after string) int {
	i := strings.LastIndex(path, before)
	if i < 0 {
		return 0
	}
	rest := path[i+len(before):]
	j := strings.Index(rest, after)
	if j < 0 {
		return 0
	}
	n, err := strconv.Atoi(rest[:j])
	if err != nil {
		return 0
	}
	return n
}

func decisionAuditActions(srv *Server) []string {
	var out []string
	for _, e := range srv.GetAudit().Recent(20) {
		out = append(out, e.Action)
	}
	return out
}

func TestRepoItemDecisionAuthorizationAndValidation(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"stage/045-needs-decision"}}
	srv := newRepoItemDecisionServer(t, mock)

	if w := postRepoItemDecision(t, srv, 7, "", `{"decision":"approve"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: code=%d want 401", w.Code)
	}
	if w := postRepoItemDecision(t, srv, 7, "reader", `{"decision":"approve"}`); w.Code != http.StatusForbidden {
		t.Fatalf("reader: code=%d want 403", w.Code)
	}
	if w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"merge"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown verb: code=%d want 400 body=%s", w.Code, w.Body.String())
	}
	if len(mock.added)+len(mock.comments)+len(mock.edits) != 0 {
		t.Fatalf("refused requests must write nothing: added=%v comments=%v edits=%v", mock.added, mock.comments, mock.edits)
	}
}

// TestRepoItemApproveResultWording (owner, hivecommons/dibs#510 — "that's
// a confusing response"): the approve toast leads with the outcome in
// plain words, says who merges next, flags the sentinel alert only while
// it is still open, and lists what was posted as a secondary line.
func TestRepoItemApproveResultWording(t *testing.T) {
	cases := []struct {
		name      string
		facts     repoItemApproveFacts
		outcome   string
		next      string
		posted    string
		cleared   bool
		stillOpen bool
	}{
		{
			name:    "sentinel released, lane merges",
			facts:   repoItemApproveFacts{User: "clubanderson", Released: []string{"approval-recorded", "sentinel-label", "sentinel-acknowledged", "admitted"}, SentinelLabel: "sentinel-alert", SoakMinutes: 30},
			outcome: "Approved #510 as @clubanderson · sentinel alert cleared by your review.",
			next:    "Hive merges it on its next merge pass once CI is green and the head has soaked (≈30 min).",
			posted:  "`/lgtm` posted|`/approve` posted|`sentinel-alert` label removed|head admitted as-is on your approval",
			cleared: true,
		},
		{
			name:      "sentinel still open",
			facts:     repoItemApproveFacts{User: "clubanderson", Released: []string{"approval-recorded"}, SentinelOpen: true, SentinelLabel: "sentinel-alert", SoakMinutes: 30},
			outcome:   "Approved #510 as @clubanderson · sentinel alert still open.",
			next:      "The `sentinel-alert` label is still on the PR: a maintainer must review the flagged head and take the label off on GitHub before hive's next merge pass will touch it.",
			posted:    "`/lgtm` posted|`/approve` posted",
			stillOpen: true,
		},
		{
			name:    "human must merge",
			facts:   repoItemApproveFacts{User: "clubanderson", Released: []string{"approval-recorded", "needs-human"}, Stage: stagelabels.ReadyForHumanMerge.Label(), SoakMinutes: 3},
			outcome: "Approved #510 as @clubanderson.",
			next:    "Hive cannot merge this one (trust or role blocks it): use Approve and let hive merge, merge it now as maintainer, or merge it on GitHub yourself.",
			posted:  "`/lgtm` posted|`/approve` posted|`needs-human` label removed",
		},
		{
			name:    "prow-managed repo: approval recorded, not claimed approved for prow",
			facts:   repoItemApproveFacts{User: "clubanderson", Released: []string{"approval-recorded"}, SoakMinutes: 3, Prow: true},
			outcome: "Approval of #510 recorded in hive as @clubanderson.",
			next:    "Prow approval still needs an OWNERS reviewer: the relayed `/approve` came from hive's account, which Prow does not count. Hive merges it on its next merge pass once CI is green and the head has soaked (≈3 min).",
			posted:  "`/lgtm` posted|`/approve` posted",
		},
		{
			name:    "no user, no soak figure",
			facts:   repoItemApproveFacts{Released: []string{"approval-recorded"}},
			outcome: "Approved #510.",
			next:    "Hive merges it on its next merge pass once CI is green and the head has soaked.",
			posted:  "`/lgtm` posted|`/approve` posted",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := repoItemDecisionResultWith("hivecommons/dibs", 510, "pr", repoItemDecisionApprove, "", "", "", tc.facts)
			if got.Action != rowActionApproved || got.Outcome != tc.outcome || got.Next != tc.next {
				t.Fatalf("result = %+v", got)
			}
			if p := strings.Join(got.Posted, "|"); p != tc.posted {
				t.Fatalf("posted = %q", p)
			}
			if got.SentinelCleared != tc.cleared || got.SentinelOpen != tc.stillOpen {
				t.Fatalf("sentinel flags cleared=%v open=%v", got.SentinelCleared, got.SentinelOpen)
			}
			for _, bad := range []string{"released:", "merges nothing", "merge gate takes it", "sweep"} {
				if strings.Contains(strings.ToLower(got.Outcome+got.Next), bad) {
					t.Fatalf("old wording %q survives: %+v", bad, got)
				}
			}
			if !tc.facts.Prow && strings.Contains(got.Outcome+got.Next, "Prow") {
				t.Fatalf("non-prow repo mentions Prow: %+v", got)
			}
		})
	}
	// The legacy builder keeps the same shape for callers without facts.
	if got := repoItemDecisionResult("o/r", 1, "pr", repoItemDecisionApprove, "", "", "", nil); got.Outcome != "Approved #1." {
		t.Fatalf("legacy = %+v", got)
	}
}

// TestRepoItemDecisionWordingNeverSaysSweep is the ratchet for
// hivecommons/hive#15575's follow-up: "sweep" is the lane's internal name for
// its pass and never reaches a person. The ⋯ decision `Next` sentences, the
// "Approve and let hive merge" consequence and the GitHub approval note all
// say "merge pass" instead.
func TestRepoItemDecisionWordingNeverSaysSweep(t *testing.T) {
	var texts []string
	for _, decision := range []string{repoItemDecisionApprove, repoItemDecisionQueueMerge, repoItemDecisionMergeNow, repoItemDecisionAdopt, repoItemDecisionReauthor, repoItemDecisionDirection, repoItemDecisionCloseSuperseded} {
		for _, facts := range []repoItemApproveFacts{
			{User: "clubanderson", Released: []string{"approval-recorded", "admitted"}, SoakMinutes: 10},
			{User: "clubanderson", Released: []string{"approval-recorded"}, Prow: true, SoakMinutes: 3},
			{User: "clubanderson", Released: []string{"approval-recorded"}, SentinelLabel: "sentinel-alert", SentinelOpen: true},
		} {
			got := repoItemDecisionResultWith("hivecommons/dibs", 510, "pr", decision, "", "", "", facts)
			texts = append(texts, decision+": "+got.Outcome+" "+got.Next+" "+strings.Join(got.Posted, " "))
		}
	}
	in := delegatedecision.Input{Repo: "hivecommons/dibs", Kind: delegatedecision.KindPR, Number: 510}
	approve := delegatedecision.Decision{Verdict: delegatedecision.VerdictApprove, Rule: "approve-human-merge", Text: "approve #510"}
	for _, notes := range [][]string{nil, {"`/lgtm` + `/approve` recorded"}, {"queued for auto-merge"}} {
		got := delegatedRowActionResult(in, approve, notes)
		texts = append(texts, "delegated: "+got.Outcome+" "+got.Next)
	}
	for _, opt := range delegatedHumanMergeOptions(in, 510, true, config.AuthorLabelsConfig{}) {
		texts = append(texts, "option "+opt.Action+": "+opt.Consequence)
	}
	texts = append(texts, "note: "+renderRepoItemDecisionQueueNote("clubanderson", ""))
	for _, text := range texts {
		if strings.Contains(strings.ToLower(text), "sweep") {
			t.Errorf("user-facing decision text says \"sweep\" (hivecommons/hive#15575): %s", text)
		}
	}
}

// A Prow rejection of the relayed commands must not read as "approved"
// (hivecommons/hive#17475).
func TestRepoItemApproveResultSurfacesProwRejection(t *testing.T) {
	out := &RowActionResult{}
	repoItemApproveResult(out, 17359, repoItemApproveFacts{User: "alice", ProwRejected: true})
	if strings.HasPrefix(out.Outcome, "Approved #") || !strings.Contains(out.Outcome, "recorded in hive") {
		t.Fatalf("outcome = %q, want the hive-only approval wording", out.Outcome)
	}
	if got := strings.Join(out.Posted, "\n"); !strings.Contains(got, "Prow rejected") || strings.Contains(got, "`/lgtm` posted") {
		t.Fatalf("posted = %q, want Prow's rejection named", got)
	}
	if !strings.Contains(out.Next, "OWNERS reviewer") {
		t.Fatalf("next = %q, want the OWNERS note", out.Next)
	}
}

// An approver Prow's rules do not count (not an OWNERS approver for the
// changed paths, or the pull request's own author) gets no approval labels:
// the approval stands in hive, the refusal is named, and the row still asks
// for a reviewer Prow counts (the review of hivecommons/hive#27882).
func TestRepoItemApproveResultNamesARefusedApprovalLabel(t *testing.T) {
	for _, tc := range []struct {
		name        string
		facts       repoItemApproveFacts
		wantPosted  string
		wantNext    string
		wantNextOut string
	}{
		{
			name:        "not an OWNERS approver",
			facts:       repoItemApproveFacts{User: "alice", Prow: true, ApprovalLabelsRefused: "alice is not an OWNERS approver for src/a.go"},
			wantPosted:  "no `lgtm`/`approved` labels: alice is not an OWNERS approver for src/a.go",
			wantNext:    "a reviewer its rules count: alice is not an OWNERS approver for src/a.go",
			wantNextOut: "OWNERS reviewer: the relayed",
		},
		{
			name:        "the pull request's own author",
			facts:       repoItemApproveFacts{User: "alice", Prow: true, ApprovalLabelsRefused: "the pull request's author cannot approve it"},
			wantPosted:  "no `lgtm`/`approved` labels: the pull request's author cannot approve it",
			wantNext:    "a reviewer its rules count: the pull request's author cannot approve it",
			wantNextOut: "OWNERS reviewer: the relayed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &RowActionResult{}
			repoItemApproveResult(out, 17359, tc.facts)
			if strings.HasPrefix(out.Outcome, "Approved #") || !strings.Contains(out.Outcome, "recorded in hive") {
				t.Fatalf("outcome = %q, want the hive-only approval wording", out.Outcome)
			}
			if got := strings.Join(out.Posted, "\n"); !strings.Contains(got, tc.wantPosted) || strings.Contains(got, "`lgtm` and `approved` labels on the pull request") {
				t.Fatalf("posted = %q, want %q and no label claim", got, tc.wantPosted)
			}
			if !strings.Contains(out.Next, tc.wantNext) || strings.Contains(out.Next, tc.wantNextOut) {
				t.Fatalf("next = %q, want %q without the relayed-command note", out.Next, tc.wantNext)
			}
		})
	}
}

// projectbluefin/utah-packages#1309: a direction the relay routed to the
// hive's own fixer (a contributor's PR the hive adopted in place and owns)
// says the hive's fixer pushes the change, not "the author agent". Without
// that confirmation the wording is today's: the author agent for the hive's
// own PR, the contributor's hive when the relay returned it to them.
func TestRepoItemDecisionDirectionNextNamesWhoPushes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts repoItemApproveFacts
		want  string
	}{
		{"hive's fixer", repoItemApproveFacts{HiveFixer: true}, "The hive adopted this PR, so its own fixer pushes the change; the row moves when the new head lands."},
		{"author agent", repoItemApproveFacts{}, "The author agent pushes a new head; the row moves when it lands."},
		{"contributor's hive", repoItemApproveFacts{ToContributor: "clankerdev"}, "Returned to @clankerdev's hive with your direction; the row moves when it pushes a new head."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := repoItemDecisionResultWith("o/r", 1309, "pr", repoItemDecisionDirection, "make CI green", "", "", tc.facts)
			if got.Next != tc.want {
				t.Fatalf("Next = %q, want %q", got.Next, tc.want)
			}
		})
	}
}

// Write access alone does not carry Prow's labels: the approval stays in the
// hive, the answer says why it changes nothing on GitHub, and the action is
// recorded — not failed — so the row asks again for a reviewer Prow counts
// (the ruled option B on hivecommons/hive#27979).
func TestApproveByAWriterOutsideOwnersIsRecordedNotApplied(t *testing.T) {
	m := &repoItemDecisionMock{prLabels: []string{"size/XS"}, prForeign: true, prAuthor: "sam", prFiles: []string{"src/a.go"}}
	s := newRepoItemDecisionServer(t, m)
	rec := postRepoItemDecision(t, s, 8, "writer", `{"type":"pr","decision":"approve"}`)
	body := rec.Body.Bytes()
	outcome, _, _, recorded := operatorActionOutcome(rec.Code, body)
	if !recorded || outcome == operatorActionOutcomeFailed {
		t.Fatalf("outcome = %q, want the refusal recorded, not failed; body %s", outcome, body)
	}
	if !strings.Contains(string(body), "recorded in the hive; it changes nothing on GitHub: writer is not an OWNERS approver for src/a.go") {
		t.Fatalf("body does not name the refusal: %s", body)
	}
	if slices.Contains(m.added, "lgtm") || slices.Contains(m.added, "approved") {
		t.Fatalf("labels added: %v", m.added)
	}
}

// The label write itself is the owner's confirmation
// (review.operator_approval_labels.label_write, off by default): with it off,
// an approver Prow would take gets no labels either — the commands are
// relayed as before — and with it on, the approval ends with Prow's labels.
func TestApprovalLabelWriteIsTheOwnersConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		labelWrite bool
		wantAdded  []string
	}{
		{name: "off by default"},
		{name: "on when the owner confirms", labelWrite: true, wantAdded: []string{"lgtm", "approved"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &repoItemDecisionMock{prLabels: []string{"size/XS"}, prForeign: true, prAuthor: "sam", prFiles: []string{"src/a.go"}, prOwners: "approvers: [writer]"}
			s := newRepoItemDecisionServer(t, m)
			s.deps.Config.Review.OperatorApprovalLabels.LabelWrite = tc.labelWrite
			rec := postRepoItemDecision(t, s, 8, "writer", `{"type":"pr","decision":"approve"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("code = %d, body %s", rec.Code, rec.Body.Bytes())
			}
			if got := m.added; !slices.Equal(got, tc.wantAdded) {
				t.Fatalf("labels added %v, want %v", got, tc.wantAdded)
			}
		})
	}
}
