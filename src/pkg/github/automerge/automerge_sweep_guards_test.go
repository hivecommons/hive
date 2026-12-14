package automerge

// Tests for the uncovered guard branches of the self-authored auto-merge
// sweep path (trySweepSelfAuthoredPR), the rate-limit cache refresh, the
// queue-approval trust check (isHiveAppReviewAuthor), and required-checks
// resolution (requiredStatusCheckContexts). These are merge-safety branches:
// each one is a reason the sweep must NOT squash a PR, so each deserves a
// pinned regression test.

import (
	"context"
	"encoding/json"
	"fmt"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// selfSweepFixture drives a one-PR httptest GitHub API for direct
// trySweepSelfAuthoredPR calls. Zero values produce a green, mergeable,
// App-authored open PR that merges cleanly; each field overrides one branch.
type selfSweepFixture struct {
	firstGetStatus   int    // non-zero: first PR fetch returns this HTTP status
	state            string // PR state; default "open"
	draft            bool
	labels           []string
	author           string // default testHiveAppBotLogin
	headSHA          *string
	mergeableState   string // default "clean"
	statusState      string // combined-status state; default "success"
	statusHTTPCode   int    // non-zero: status endpoint returns this HTTP status
	recheckGetStatus int    // non-zero: second PR fetch returns this HTTP status
	recheckHeadSHA   *string
	mergeHTTPCode    int  // non-zero: merge endpoint returns this HTTP status
	mergeApplied     bool // "merged" field in merge response; default true via fixture setup

	// Intent tier gate inputs (#6258). Consulted when the Engine under test
	// installs an IntentGate, or when body carries a diff fence the lane
	// re-checks against the files (hivecommons/hive#19537).
	body  string   // PR body (linked-issue evidence)
	files []string // nil defaults to a nonempty diff unless removedFiles is set
	// removedFiles are changed files the files API reports as removed,
	// served after files.
	removedFiles []string
	// renamedFrom maps a changed file in files to the path it was renamed
	// from; the files API then reports it as renamed.
	renamedFrom   map[string]string
	changedFiles  int  // PR "changed_files" count; 0 defaults to len(files)
	filesHTTPCode int  // non-zero: files endpoint returns this HTTP status
	mergeCalls    *int // incremented on every PUT .../merge
	// reviews is the PR review list; nil serves an empty list.
	reviews []map[string]any
	// permissions maps a login to its collaborator permission for the open
	// change-request gate (hivecommons/hive#20067); anyone else is 404.
	permissions map[string]string
	// Issue-author credit (hivecommons/hive#14581): issueAuthor is who the
	// linked issue's GET reports as its author (default: a bot, so the
	// merge credits nobody); commitMessages are the branch commits served
	// for the squash body; mergeBody receives the last merge request body.
	issueAuthor    string
	issueAuthorID  int64
	commitMessages []string
	// commitAuthorLogin and commitAuthorEmail are the author served on each
	// commit in commitMessages. The DCO gate reads them, so a fixture that
	// wants a signed-off non-Hive head sets both to match its sign-off.
	commitAuthorLogin string
	commitAuthorEmail string
	// commitHeadSHA, when set, is the SHA served for the last commit so the
	// list ends at the PR head the DCO gate compares against.
	commitHeadSHA string
	mergeBody     *map[string]any
}

// withSignedOffCommits seeds the one commit a non-Hive fixture needs to pass
// the contributor DCO gate: authored and signed off by login itself.
func withSignedOffCommits(fx selfSweepFixture, login string) selfSweepFixture {
	if login == "" {
		return fx
	}
	email := login + "@users.noreply.github.com"
	fx.commitAuthorLogin = login
	fx.commitAuthorEmail = email
	fx.commitHeadSHA = "sha7"
	fx.commitMessages = []string{"update\n\nSigned-off-by: " + login + " <" + email + ">"}
	return fx
}

func newSelfSweepGuardAPI(t *testing.T, fx selfSweepFixture) *httptest.Server {
	t.Helper()
	if fx.state == "" {
		fx.state = "open"
	}
	if fx.author == "" {
		fx.author = testHiveAppBotLogin
	}
	if fx.mergeableState == "" {
		fx.mergeableState = "clean"
	}
	if fx.statusState == "" {
		fx.statusState = "success"
	}
	sha := "sha7"
	if fx.headSHA == nil {
		fx.headSHA = &sha
	}
	if fx.recheckHeadSHA == nil {
		fx.recheckHeadSHA = fx.headSHA
	}
	if fx.files == nil && fx.removedFiles == nil {
		fx.files = []string{"src/main.go"}
	}
	if fx.changedFiles == 0 {
		fx.changedFiles = len(fx.files) + len(fx.removedFiles)
	}
	fetches := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
			json.NewEncoder(w).Encode(map[string]any{"name": "main", "protected": false, "commit": map[string]string{"sha": "base1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "Branch not protected"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/rules/branches/main":
			json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/base1/status":
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 1, "statuses": []map[string]string{{"context": "ci/build", "state": "success"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
			fetches++
			if fetches == 1 && fx.firstGetStatus != 0 {
				w.WriteHeader(fx.firstGetStatus)
				return
			}
			if fetches > 2 && fx.recheckGetStatus != 0 {
				w.WriteHeader(fx.recheckGetStatus)
				return
			}
			head := *fx.headSHA
			if fetches > 2 {
				head = *fx.recheckHeadSHA
			}
			var prLabels []map[string]string
			for _, name := range fx.labels {
				prLabels = append(prLabels, map[string]string{"name": name})
			}
			json.NewEncoder(w).Encode(map[string]any{
				"number":          7,
				"state":           fx.state,
				"draft":           fx.draft,
				"title":           "sweep fixture PR",
				"body":            fx.body,
				"labels":          prLabels,
				"changed_files":   fx.changedFiles,
				"mergeable_state": fx.mergeableState,
				"mergeable":       fx.mergeableState == "clean",
				"user":            map[string]string{"login": fx.author},
				"head":            map[string]string{"sha": head},
				"base":            map[string]string{"ref": "main"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/files":
			if fx.filesHTTPCode != 0 {
				w.WriteHeader(fx.filesHTTPCode)
				return
			}
			files := make([]map[string]any, 0, len(fx.files)+len(fx.removedFiles))
			for _, name := range fx.files {
				file := map[string]any{"filename": name, "status": "modified", "additions": 1, "deletions": 0}
				if prev, ok := fx.renamedFrom[name]; ok {
					file["status"], file["previous_filename"] = "renamed", prev
				}
				files = append(files, file)
			}
			for _, name := range fx.removedFiles {
				files = append(files, map[string]any{"filename": name, "status": "removed", "additions": 0, "deletions": 40})
			}
			json.NewEncoder(w).Encode(files)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/7/timeline":
			// The superseded rule looks for a merged PR declaring
			// `Supersedes #7`; this fixture has none.
			json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			// The requires_human release reads the dashboard's head-bound
			// approval comment (hivecommons/hive#19536); none here.
			json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
			reviews := fx.reviews
			if reviews == nil {
				reviews = []map[string]any{}
			}
			json.NewEncoder(w).Encode(reviews)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7/status":
			if fx.statusHTTPCode != 0 {
				w.WriteHeader(fx.statusHTTPCode)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"state":       fx.statusState,
				"total_count": 1,
				"statuses":    []map[string]string{{"context": "ci/build", "state": fx.statusState}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7/check-runs":
			runs := []map[string]string{}
			if fx.statusState == "success" {
				runs = append(runs, map[string]string{"name": "build", "status": "completed", "conclusion": "success"})
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/issues/") && !strings.Contains(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/issues/"), "/"):
			user := map[string]any{"login": "linker[bot]", "id": 1, "type": "Bot"}
			if fx.issueAuthor != "" {
				user = map[string]any{"login": fx.issueAuthor, "id": fx.issueAuthorID, "type": "User"}
			}
			// Open and unlabelled so the linked-issue gate never blocks; the
			// author feeds the issue-author credit (hivecommons/hive#14581).
			json.NewEncoder(w).Encode(map[string]any{"number": 12, "state": "open", "labels": []any{}, "user": user})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/commits":
			commits := make([]map[string]any, 0, len(fx.commitMessages))
			for i, msg := range fx.commitMessages {
				sha := fmt.Sprintf("c%d", i)
				if i == len(fx.commitMessages)-1 && fx.commitHeadSHA != "" {
					sha = fx.commitHeadSHA
				}
				commit := map[string]any{"message": msg}
				entry := map[string]any{"sha": sha, "commit": commit, "parents": []map[string]any{{"sha": "p"}}}
				if fx.commitAuthorLogin != "" || fx.commitAuthorEmail != "" {
					login := map[string]string{"login": fx.commitAuthorLogin}
					email := map[string]string{"name": fx.commitAuthorLogin, "email": fx.commitAuthorEmail}
					entry["author"] = login
					entry["committer"] = login
					commit["author"] = email
					commit["committer"] = email
				}
				commits = append(commits, entry)
			}
			json.NewEncoder(w).Encode(commits)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/collaborators/") && strings.HasSuffix(r.URL.Path, "/permission"):
			login := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/collaborators/"), "/permission")
			perm, ok := fx.permissions[login]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"permission": perm})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widget/pulls/7/merge":
			if fx.mergeCalls != nil {
				*fx.mergeCalls++
			}
			if fx.mergeBody != nil {
				*fx.mergeBody = map[string]any{}
				_ = json.NewDecoder(r.Body).Decode(fx.mergeBody)
			}
			if fx.mergeHTTPCode != 0 {
				w.WriteHeader(fx.mergeHTTPCode)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"merged": fx.mergeApplied, "sha": "merge7"})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/rules/branches/"):
			json.NewEncoder(w).Encode([]any{}) // no rulesets
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7":
			// The head commit predates every fixture review, so an approval
			// on sha7 binds to it (automerge_review_head_binding.go).
			json.NewEncoder(w).Encode(map[string]any{"sha": "sha7", "parents": []map[string]string{{"sha": "sha6"}}, "commit": map[string]any{"committer": map[string]string{"date": "2026-10-01T00:00:00Z"}}})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	}))
}

func TestTrySweepSelfAuthoredPRGuardBranches(t *testing.T) {
	tests := []struct {
		name       string
		fx         selfSweepFixture
		wantReason string
		wantErr    bool
	}{
		{name: "PR deleted between list and eval", fx: selfSweepFixture{firstGetStatus: http.StatusNotFound}, wantReason: "gone"},
		{name: "PR fetch API error propagates", fx: selfSweepFixture{firstGetStatus: http.StatusInternalServerError}, wantReason: "fetch-pr", wantErr: true},
		{name: "closed PR is never merged", fx: selfSweepFixture{state: "closed"}, wantReason: "closed"},
		{name: "draft PR is never merged", fx: selfSweepFixture{draft: true}, wantReason: "draft"},
		{name: "authorship changed between list and eval", fx: selfSweepFixture{author: "mallory"}, wantReason: "not-app-authored"},
		// #5589: a hold label — including one the hold guard re-applied
		// because the branch moved while hold-gated — must stop the App from
		// squashing its own PR on green. This path lists PRs independently of
		// the enumeration hold gate, so it needs its own check.
		{name: "hold label blocks self-merge", fx: selfSweepFixture{labels: []string{"hold"}}, wantReason: "label:hold"},
		{name: "hold-review label blocks self-merge", fx: selfSweepFixture{labels: []string{"hold/review"}}, wantReason: "label:hold"},
		{name: "do-not-merge label blocks self-merge", fx: selfSweepFixture{labels: []string{"do-not-merge"}}, wantReason: "label:do-not-merge"},
		{name: "missing head SHA blocks merge", fx: selfSweepFixture{headSHA: gh.Ptr("")}, wantReason: "missing-head-sha"},
		{name: "not mergeable blocks merge", fx: selfSweepFixture{mergeableState: "dirty"}, wantReason: "conflicting"},
		{name: "commitGreen API error propagates", fx: selfSweepFixture{statusHTTPCode: http.StatusInternalServerError}, wantReason: "status-check", wantErr: true},
		{name: "pending CI blocks merge", fx: selfSweepFixture{statusState: "pending"}, wantReason: "status-pending"},
		{name: "PR deleted between eval and merge", fx: selfSweepFixture{recheckGetStatus: http.StatusNotFound}, wantReason: "gone"},
		{name: "recheck API error propagates", fx: selfSweepFixture{recheckGetStatus: http.StatusInternalServerError}, wantReason: "fetch-pr-recheck", wantErr: true},
		{name: "head SHA vanished at recheck blocks merge", fx: selfSweepFixture{recheckHeadSHA: gh.Ptr("")}, wantReason: "head-changed-since-eval"},
		{name: "push landed between eval and merge blocks merge", fx: selfSweepFixture{recheckHeadSHA: gh.Ptr("newsha")}, wantReason: "head-changed-since-eval"},
		{name: "merge API error propagates", fx: selfSweepFixture{mergeHTTPCode: http.StatusConflict}, wantReason: "merge-failed", wantErr: true},
		{name: "merge accepted but not applied", fx: selfSweepFixture{mergeApplied: false}, wantReason: "merge-not-applied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newSelfSweepGuardAPI(t, tt.fx)
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			event, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tt.wantErr)
			}
			if reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tt.wantReason)
			}
			if event.MergeSHA != "" {
				t.Fatalf("event = %+v, want no merge recorded on skip branch", event)
			}
		})
	}
}

func TestTrySweepSelfAuthoredPRMergesGreenPR(t *testing.T) {
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true})
	defer api.Close()
	c := newAutoMergeSweepClient(api.URL)
	event, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
	if err != nil || reason != "" {
		t.Fatalf("trySweepSelfAuthoredPR = (reason %q, err %v), want clean merge", reason, err)
	}
	if event.MergeSHA != "merge7" || event.HeadSHA != "sha7" || event.QueuedBy != "" {
		t.Fatalf("event = %+v, want merge7 at sha7 with no queuer", event)
	}
}

func TestRefreshRateLimitCache(t *testing.T) {
	t.Run("success refreshes the cached verdict", func(t *testing.T) {
		hits := 0
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/rate_limit" {
				t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
			}
			hits++
			json.NewEncoder(w).Encode(map[string]any{
				"resources": map[string]any{"core": map[string]int{"limit": 5000, "remaining": 4999, "reset": 0}},
			})
		}))
		defer api.Close()
		c := newAutoMergeSweepClient(api.URL)
		c.refreshRateLimitCache(context.Background())
		if hits != 1 {
			t.Fatalf("rate_limit endpoint hit %d times, want exactly 1", hits)
		}
	})

	t.Run("API error is swallowed with a warning", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer api.Close()
		c := newAutoMergeSweepClient(api.URL)
		c.refreshRateLimitCache(context.Background()) // must not panic or retry
	})
}

func TestIsHiveAppReviewAuthorGuards(t *testing.T) {
	review := &gh.PullRequestReview{User: &gh.User{Login: gh.Ptr(testHiveAppBotLogin)}}

	var nilClient *Engine
	if nilClient.isHiveAppReviewAuthor(review) {
		t.Fatal("nil client must never trust a review author")
	}
	hc := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "")
	hc.SetAppBotLogin(testHiveAppBotLogin)
	c := New(hc, Options{})
	if c.isHiveAppReviewAuthor(nil) {
		t.Fatal("nil review must never be trusted")
	}
	blank := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "")
	blank.SetAppBotLogin("  ")
	if New(blank, Options{}).isHiveAppReviewAuthor(review) {
		t.Fatal("blank appBotLogin must never trust any review author")
	}
	if !c.isHiveAppReviewAuthor(review) {
		t.Fatal("App bot review author must be trusted")
	}
	forged := &gh.PullRequestReview{User: &gh.User{Login: gh.Ptr("mallory")}}
	if c.isHiveAppReviewAuthor(forged) {
		t.Fatal("non-App review author must never be trusted")
	}
}

func TestRequiredStatusCheckContextsBranches(t *testing.T) {
	t.Run("blank branch cannot resolve a required set", func(t *testing.T) {
		c := newAutoMergeSweepClient("http://127.0.0.1:0")
		if set, known := c.requiredStatusCheckContexts(context.Background(), "acme", "widget", "  "); known || set != nil {
			t.Fatalf("blank branch = (%v,%v), want unresolved", set, known)
		}
	})

	t.Run("unprotected branch is a known empty set", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "Branch not protected"})
		}))
		defer api.Close()
		c := newAutoMergeSweepClient(api.URL)
		set, known := c.requiredStatusCheckContexts(context.Background(), "acme", "widget", "main")
		if !known || len(set) != 0 {
			t.Fatalf("unprotected branch = (%v,%v), want known empty set", set, known)
		}
	})

	t.Run("API error means required set is unknown", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer api.Close()
		c := newAutoMergeSweepClient(api.URL)
		if set, known := c.requiredStatusCheckContexts(context.Background(), "acme", "widget", "main"); known || set != nil {
			t.Fatalf("API error = (%v,%v), want unresolved so caller fails closed", set, known)
		}
	})

	t.Run("contexts and checks both populate the required set", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{
				"strict":   true,
				"contexts": []string{"build-gate"},
				"checks":   []map[string]any{{"context": "lint"}, nil},
			})
		}))
		defer api.Close()
		c := newAutoMergeSweepClient(api.URL)
		set, known := c.requiredStatusCheckContexts(context.Background(), "acme", "widget", "main")
		if !known || !set["build-gate"] || !set["lint"] || len(set) != 2 {
			t.Fatalf("required set = (%v,%v), want {build-gate,lint} known", set, known)
		}
	})
}
