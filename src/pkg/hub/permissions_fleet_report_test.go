package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fleetreport"
)

// fakeReportGitHub is the slice of the GitHub API the permission fleet report
// uses: issue search, issue create, and the seen-log comment list/create/edit.
// Its state outlives a HubServer, so a test can restart the hub against it.
type fakeReportGitHub struct {
	mu         sync.Mutex
	issues     []fakeReportIssue
	comments   map[int][]hubIssueComment
	nextID     int64
	searchFail bool
	writes     []string
	reads      int
}

type fakeReportIssue struct {
	Number   int        `json:"number"`
	HTMLURL  string     `json:"html_url"`
	Title    string     `json:"title"`
	Body     string     `json:"body"`
	State    string     `json:"state"`
	ClosedAt *time.Time `json:"closed_at,omitempty"`
	Labels   []string   `json:"-"`
}

func newFakeReportGitHub(t *testing.T) *fakeReportGitHub {
	f := &fakeReportGitHub{comments: map[int][]hubIssueComment{}}
	interceptFeedbackGitHub(t, f.serve)
	return f
}

func (f *fakeReportGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	path := r.URL.Path
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+path)
	} else {
		f.reads++
	}
	const repoPrefix = "/repos/hivecommons/hive/issues"
	switch {
	case r.Method == http.MethodGet && path == "/search/issues":
		if f.searchFail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": f.issues})
	case r.Method == http.MethodPost && path == repoPrefix:
		var in struct {
			Title  string   `json:"title"`
			Body   string   `json:"body"`
			Labels []string `json:"labels"`
		}
		_ = json.Unmarshal(body, &in)
		n := len(f.issues) + 1
		f.issues = append(f.issues, fakeReportIssue{Number: n, HTMLURL: fmt.Sprintf("https://github.test/i/%d", n), Title: in.Title, Body: in.Body, State: "open", Labels: in.Labels})
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "html_url": f.issues[n-1].HTMLURL, "id": n})
	case r.Method == http.MethodGet && strings.HasPrefix(path, repoPrefix+"/") && !strings.Contains(strings.TrimPrefix(path, repoPrefix+"/"), "/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(path, repoPrefix+"/"))
		for _, is := range f.issues {
			if is.Number == n {
				_ = json.NewEncoder(w).Encode(is)
				return
			}
		}
		http.Error(w, "not found", http.StatusNotFound)
	case strings.HasPrefix(path, repoPrefix+"/comments/") && r.Method == http.MethodPatch:
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, repoPrefix+"/comments/"), 10, 64)
		var in struct {
			Body string `json:"body"`
		}
		_ = json.Unmarshal(body, &in)
		for n, list := range f.comments {
			for i := range list {
				if list[i].ID == id {
					f.comments[n][i].Body = in.Body
				}
			}
		}
		_, _ = w.Write([]byte(`{}`))
	case strings.HasPrefix(path, repoPrefix+"/") && strings.HasSuffix(path, "/comments"):
		n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, repoPrefix+"/"), "/comments"))
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(f.comments[n])
			return
		}
		var in struct {
			Body string `json:"body"`
		}
		_ = json.Unmarshal(body, &in)
		f.nextID++
		c := hubIssueComment{ID: f.nextID, Body: in.Body}
		c.User.Login = "hub-bot"
		f.comments[n] = append(f.comments[n], c)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	default:
		http.Error(w, "unexpected "+r.Method+" "+path, http.StatusNotFound)
	}
}

func (f *fakeReportGitHub) snapshot() (issues []fakeReportIssue, comments map[int][]hubIssueComment, writes []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	comments = map[int][]hubIssueComment{}
	for n, list := range f.comments {
		comments[n] = append([]hubIssueComment(nil), list...)
	}
	return append([]fakeReportIssue(nil), f.issues...), comments, append([]string(nil), f.writes...)
}

func (f *fakeReportGitHub) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads + len(f.writes)
}

// grantEvent is an installation webhook body for one installation.
func grantEvent(id int64, account, perms string) []byte {
	return []byte(fmt.Sprintf(`{"action":"new_permissions_accepted","installation":{"id":%d,"account":{"login":%q},"app_id":7,"permissions":%s}}`, id, account, perms))
}

// hiveHeartbeat sends one heartbeat from hiveID reporting the given org and
// installation of the manifest's App.
func hiveHeartbeat(t *testing.T, s *HubServer, hiveID, org string, installationID int64) {
	t.Helper()
	body := fmt.Sprintf(`{"hive_id":%q,"org":%q,"primary_repo":"r","repos":["r"],"github_app_slug":"hive-app","github_app_id":7,"github_installation_id":%d}`, hiveID, org, installationID)
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, hiveID))
	rec := httptest.NewRecorder()
	s.handleHeartbeat(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat %s: status %d body=%s", hiveID, rec.Code, rec.Body.String())
	}
}

// reportHub is a hub with manifest body loaded and the given grants recorded.
func reportHub(t *testing.T, manifestPath, manifest string, grants ...[]byte) *HubServer {
	t.Helper()
	writeManifest(t, manifestPath, manifest)
	s := newActivityHub()
	if err := s.reloadPermissionsManifest(); err != nil {
		t.Fatal(err)
	}
	for _, g := range grants {
		s.handleInstallationEvent(g)
	}
	return s
}

func issuesFor(issues []fakeReportIssue, fp string) []fakeReportIssue {
	var out []fakeReportIssue
	for _, it := range issues {
		if strings.Contains(it.Body, "hive-fleet-fingerprint:"+fp) {
			out = append(out, it)
		}
	}
	return out
}

func TestPermissionFleetReportDedupedAcrossHivesAndDeliveries(t *testing.T) {
	t.Setenv(permissionReportRepoEnv, "")
	path := useManifestFile(t)
	gh := newFakeReportGitHub(t)
	acme := grantEvent(42, "acme", `{"issues":"read"}`)
	beta := grantEvent(43, "beta", `{"issues":"read","workflows":"write"}`)
	s := reportHub(t, path, manifestV1, acme, beta)
	ctx := context.Background()

	// Two hives on acme's installation, each heartbeating twice, then beta.
	for range 2 {
		hiveHeartbeat(t, s, "hive-a", "acme", 42)
		hiveHeartbeat(t, s, "hive-a2", "acme", 42)
	}
	s.runPermissionReports(ctx)
	for range 2 {
		hiveHeartbeat(t, s, "hive-b", "beta", 43)
		hiveHeartbeat(t, s, "hive-a", "acme", 42)
	}
	s.runPermissionReports(ctx)
	s.runPermissionReports(ctx)

	issues, comments, writes := gh.snapshot()
	issuesFP := fleetreport.PermissionGapFingerprint("hive-app", "issues", 1)
	workflowsFP := fleetreport.PermissionGapFingerprint("hive-app", "workflows", 1)
	if len(issues) != 2 || len(issuesFor(issues, issuesFP)) != 1 || len(issuesFor(issues, workflowsFP)) != 1 {
		t.Fatalf("filed %d issues, want exactly one per short permission; writes=%v", len(issues), writes)
	}
	report := issuesFor(issues, issuesFP)[0]
	if !strings.Contains(report.Body, "| acme | 42 | `read` |") || strings.Contains(report.Body, "beta") {
		t.Errorf("issues report body should list acme only (beta came later):\n%s", report.Body)
	}
	if !strings.Contains(report.Title, "issues: write") || !strings.Contains(report.Title, "manifest v1") {
		t.Errorf("title = %q", report.Title)
	}
	if strings.Join(report.Labels, ",") != "fleet-report,needs-triage" {
		t.Errorf("labels = %v", report.Labels)
	}
	// beta joined the existing report through the hub's single seen-log
	// comment, not a second issue; the workflows report has no comment.
	if got := comments[report.Number]; len(got) != 1 || !strings.Contains(got[0].Body, "**beta** (installation 43)") {
		t.Fatalf("issues report comments = %+v, want one seen-log naming beta", got)
	}
	if got := comments[issuesFor(issues, workflowsFP)[0].Number]; len(got) != 0 {
		t.Errorf("workflows report comments = %+v, want none", got)
	}

	// Repeat deliveries of known gaps cost nothing on GitHub.
	before := gh.requests()
	hiveHeartbeat(t, s, "hive-a", "acme", 42)
	hiveHeartbeat(t, s, "hive-b", "beta", 43)
	s.runPermissionReports(ctx)
	if after := gh.requests(); after != before {
		_, _, w := gh.snapshot()
		t.Fatalf("repeat heartbeats made %d GitHub requests; writes=%v", after-before, w)
	}

	// A restarted hub has no memory, but finds the open report by its
	// fingerprint and files nothing new.
	restarted := reportHub(t, path, manifestV1, acme, beta)
	hiveHeartbeat(t, restarted, "hive-a", "acme", 42)
	hiveHeartbeat(t, restarted, "hive-b", "beta", 43)
	restarted.runPermissionReports(ctx)
	issues, comments, _ = gh.snapshot()
	if len(issues) != 2 {
		t.Fatalf("restarted hub filed again: %d issues", len(issues))
	}
	// The seen log is edited in place: still one comment on the report.
	if got := comments[report.Number]; len(got) != 1 {
		t.Fatalf("issues report has %d comments after restart, want the one seen log", len(got))
	}
}

func TestPermissionFleetReportNewManifestVersionFilesAnew(t *testing.T) {
	t.Setenv(permissionReportRepoEnv, "")
	path := useManifestFile(t)
	gh := newFakeReportGitHub(t)
	const v1 = `{"app_slug":"hive-app","version":1,"permissions":[{"name":"issues","level":"write"}]}`
	const v2 = `{"app_slug":"hive-app","version":2,"permissions":[{"name":"issues","level":"write","rationale":"still needed"}]}`
	s := reportHub(t, path, v1, grantEvent(42, "acme", `{"issues":"read"}`))
	ctx := context.Background()

	hiveHeartbeat(t, s, "hive-a", "acme", 42)
	s.runPermissionReports(ctx)
	writeManifest(t, path, v2)
	if err := s.reloadPermissionsManifest(); err != nil {
		t.Fatal(err)
	}
	hiveHeartbeat(t, s, "hive-a", "acme", 42)
	s.runPermissionReports(ctx)

	issues, _, writes := gh.snapshot()
	if len(issues) != 2 {
		t.Fatalf("filed %d issues, want one per manifest version; writes=%v", len(issues), writes)
	}
	for v := 1; v <= 2; v++ {
		got := issuesFor(issues, fleetreport.PermissionGapFingerprint("hive-app", "issues", v))
		if len(got) != 1 || !strings.Contains(got[0].Title, fmt.Sprintf("manifest v%d", v)) {
			t.Errorf("manifest v%d: issues = %+v", v, got)
		}
	}
}

func TestPermissionFleetReportClosedReportIsFinal(t *testing.T) {
	t.Setenv(permissionReportRepoEnv, "")
	path := useManifestFile(t)
	gh := newFakeReportGitHub(t)
	closedAt := time.Now().Add(-90 * 24 * time.Hour)
	fp := fleetreport.PermissionGapFingerprint("hive-app", "issues", 1)
	gh.issues = []fakeReportIssue{{Number: 7, Body: "<!-- hive-fleet-fingerprint:" + fp + " -->", State: "closed", ClosedAt: &closedAt}}
	s := reportHub(t, path, `{"app_slug":"hive-app","version":1,"permissions":[{"name":"issues","level":"write"}]}`,
		grantEvent(42, "acme", `{}`), grantEvent(43, "beta", `{}`))
	ctx := context.Background()

	hiveHeartbeat(t, s, "hive-a", "acme", 42)
	s.runPermissionReports(ctx)
	hiveHeartbeat(t, s, "hive-b", "beta", 43)
	s.runPermissionReports(ctx)

	issues, comments, writes := gh.snapshot()
	if len(issues) != 1 || len(writes) != 0 || len(comments) != 0 {
		t.Fatalf("closed report was written to: issues=%d comments=%v writes=%v", len(issues), comments, writes)
	}
}

// A report a maintainer closes while the hub runs is final too: the cached
// issue number must not keep receiving seen-log edits until a restart.
func TestPermissionFleetReportClosedWhileRunningIsFinal(t *testing.T) {
	t.Setenv(permissionReportRepoEnv, "")
	path := useManifestFile(t)
	gh := newFakeReportGitHub(t)
	s := reportHub(t, path, `{"app_slug":"hive-app","version":1,"permissions":[{"name":"issues","level":"write"}]}`,
		grantEvent(42, "acme", `{}`), grantEvent(43, "beta", `{}`))
	ctx := context.Background()

	hiveHeartbeat(t, s, "hive-a", "acme", 42)
	s.runPermissionReports(ctx)
	gh.mu.Lock()
	if len(gh.issues) != 1 {
		gh.mu.Unlock()
		t.Fatalf("filed %d issues, want 1", len(gh.issues))
	}
	closedAt := time.Now()
	gh.issues[0].State, gh.issues[0].ClosedAt = "closed", &closedAt
	writesBefore := len(gh.writes)
	gh.mu.Unlock()

	hiveHeartbeat(t, s, "hive-b", "beta", 43)
	s.runPermissionReports(ctx)
	_, comments, writes := gh.snapshot()
	if len(writes) != writesBefore || len(comments) != 0 {
		t.Fatalf("closed report was written to: comments=%v writes=%v", comments, writes[writesBefore:])
	}
	s.permissionReports.mu.Lock()
	defer s.permissionReports.mu.Unlock()
	for k, e := range s.permissionReports.entries {
		if !e.closed || len(e.pending) != 0 {
			t.Errorf("%v: closed=%v pending=%d, want closed with nothing pending", k, e.closed, len(e.pending))
		}
	}
}

func TestPermissionFleetReportSearchFailureNeverCreates(t *testing.T) {
	t.Setenv(permissionReportRepoEnv, "")
	path := useManifestFile(t)
	gh := newFakeReportGitHub(t)
	gh.searchFail = true
	s := reportHub(t, path, `{"app_slug":"hive-app","version":1,"permissions":[{"name":"issues","level":"write"}]}`,
		grantEvent(42, "acme", `{}`))
	ctx := context.Background()

	hiveHeartbeat(t, s, "hive-a", "acme", 42)
	s.runPermissionReports(ctx)
	if _, _, writes := gh.snapshot(); len(writes) != 0 {
		t.Fatalf("failed search fell through to writes %v; that files duplicates", writes)
	}
	// The key waits out permissionReportRetry instead of searching on every pass.
	before := gh.requests()
	s.runPermissionReports(ctx)
	if gh.requests() != before {
		t.Fatal("failed key retried before permissionReportRetry elapsed")
	}

	gh.mu.Lock()
	gh.searchFail = false
	gh.mu.Unlock()
	s.permissionReports.mu.Lock()
	for _, e := range s.permissionReports.entries {
		e.retryAt = time.Time{}
	}
	s.permissionReports.mu.Unlock()
	s.runPermissionReports(ctx)
	if issues, _, _ := gh.snapshot(); len(issues) != 1 {
		t.Fatalf("after the retry window: %d issues, want 1", len(issues))
	}
}

func TestPermissionFleetReportRepoOverride(t *testing.T) {
	s := newActivityHub()
	t.Setenv(permissionReportRepoEnv, "acme/ops")
	if owner, repo := s.permissionReportRepo(); owner != "acme" || repo != "ops" {
		t.Errorf("override: %s/%s, want acme/ops", owner, repo)
	}
	t.Setenv(permissionReportRepoEnv, "not a repo")
	if owner, repo := s.permissionReportRepo(); owner+"/"+repo != selfReportDefaultRepo {
		t.Errorf("invalid override: %s/%s, want the default %s", owner, repo, selfReportDefaultRepo)
	}
}
