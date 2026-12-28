package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

type guardPR struct {
	Number int
	Ref    string
	Body   string
	User   string
	Merged bool
	Draft  bool
	Files  []string
	Labels []string
	// MergeableState is reported as mergeable_state on the single-PR GET only,
	// mirroring GitHub, which omits it from list-pulls responses.
	MergeableState string
	// RedFor, when non-zero, reports one failing check run on the PR's head
	// that completed RedFor ago; GreenCI reports one passing run instead.
	RedFor  time.Duration
	GreenCI bool
	// HeadAge, when non-zero, dates the PR's head commit HeadAge ago.
	HeadAge time.Duration
}

type guardServer struct {
	open, closed []guardPR
	headFiles    []string
	// openIssues lists issue numbers GET /issues/N reports as open; every
	// other issue is closed.
	openIssues []int
	// baseAge, when non-zero, dates the base branch tip commit baseAge ago.
	baseAge time.Duration
	// existingComments is returned for every GET .../comments.
	existingComments []string
	// failStatus, when non-zero, is returned for any path containing failPath.
	// failMethod, when set, narrows the injected failure to that HTTP method so
	// a GET and a POST on the same path can fail independently.
	failPath   string
	failStatus int
	failMethod string
	// failExact, when set, requires the path to equal failPath suffix-wise
	// (after the /repos/o/r prefix) instead of merely containing it.
	failExact bool

	mu       sync.Mutex
	created  int
	comments int
	edits    int
	// commentPaths records the path of every comment POST, so a test can
	// tell a note on an issue from the redirect on the existing PR.
	commentPaths []string
	// closedPRs records the numbers PATCHed to state=closed.
	closedPRs []int
}

func (g *guardServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	// Every guardServer PR's head sha is "sha<number>", and prChangedFiles
	// caches file lists package-wide keyed on repo#number@sha. Two tests
	// that give one PR number different files would otherwise read each
	// other's list: the overlap check then saw a cached [app.py] for #640
	// instead of [Justfile] (hivecommons/hive#27022).
	resetDupCache()
	t.Cleanup(resetDupCache)
	enc := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	prJSON := func(p guardPR) map[string]any {
		m := map[string]any{
			"number": p.Number, "body": p.Body, "html_url": fmt.Sprintf("https://github.com/o/r/pull/%d", p.Number),
			"head": map[string]any{"ref": p.Ref, "sha": fmt.Sprintf("sha%d", p.Number)},
			"base": map[string]any{"ref": "main"},
			"user": map[string]any{"login": p.User},
		}
		if p.Merged {
			m["merged_at"] = "2026-01-01T00:00:00Z"
		}
		if p.Draft {
			m["draft"] = true
		}
		if len(p.Labels) > 0 {
			labels := []map[string]any{}
			for _, l := range p.Labels {
				labels = append(labels, map[string]any{"name": l})
			}
			m["labels"] = labels
		}
		return m
	}
	// singlePR matches GET /repos/o/r/pulls/<n> (not /files, /pulls or
	// /pulls?head=…) and returns the number.
	singlePR := func(r *http.Request) (int, bool) {
		if r.Method != "GET" {
			return 0, false
		}
		rest := strings.TrimPrefix(r.URL.Path, "/repos/o/r/pulls/")
		if rest == r.URL.Path || rest == "" || strings.Contains(rest, "/") {
			return 0, false
		}
		var num int
		if _, err := fmt.Sscanf(rest, "%d", &num); err != nil {
			return 0, false
		}
		return num, true
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		failHit := strings.Contains(path+"?"+r.URL.RawQuery, g.failPath)
		if g.failExact {
			failHit = strings.TrimPrefix(path, "/repos/o/r") == g.failPath
		}
		if g.failStatus != 0 && g.failPath != "" && failHit &&
			(g.failMethod == "" || g.failMethod == r.Method) {
			w.WriteHeader(g.failStatus)
			_, _ = io.WriteString(w, `{"message":"injected"}`)
			return
		}
		if num, ok := singlePR(r); ok {
			for _, p := range append(append([]guardPR{}, g.open...), g.closed...) {
				if p.Number == num {
					m := prJSON(p)
					if p.MergeableState != "" {
						m["mergeable_state"] = p.MergeableState
					}
					enc(w, m)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch {
		case r.Method == "GET" && strings.HasSuffix(path, "/check-runs"):
			runs := []map[string]any{}
			for _, p := range g.open {
				if !strings.Contains(path, fmt.Sprintf("/commits/sha%d/", p.Number)) {
					continue
				}
				switch {
				case p.RedFor > 0:
					runs = append(runs, map[string]any{"id": 1, "name": "build-and-test", "status": "completed", "conclusion": "failure",
						"head_sha": fmt.Sprintf("sha%d", p.Number), "app": map[string]any{"id": 1},
						"completed_at": time.Now().Add(-p.RedFor).UTC().Format(time.RFC3339)})
				case p.GreenCI:
					runs = append(runs, map[string]any{"id": 1, "name": "build-and-test", "status": "completed", "conclusion": "success",
						"head_sha": fmt.Sprintf("sha%d", p.Number), "app": map[string]any{"id": 1},
						"completed_at": time.Now().Add(-72 * time.Hour).UTC().Format(time.RFC3339)})
				}
			}
			enc(w, map[string]any{"total_count": len(runs), "check_runs": runs})
		case r.Method == "GET" && strings.HasSuffix(path, "/status"):
			enc(w, map[string]any{"state": "success", "sha": "x", "total_count": 0, "statuses": []any{}})
		case r.Method == "POST" && strings.HasSuffix(path, "/labels") && strings.Contains(path, "/issues/"):
			enc(w, []map[string]any{{"name": SupersededLabel}})
		case r.Method == "PATCH" && strings.HasPrefix(path, "/repos/o/r/issues/") && !strings.Contains(path, "/comments/"):
			var num int
			fmt.Sscanf(strings.TrimPrefix(path, "/repos/o/r/issues/"), "%d", &num)
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["state"] == "closed" {
				g.mu.Lock()
				g.closedPRs = append(g.closedPRs, num)
				g.mu.Unlock()
			}
			enc(w, map[string]any{"number": num, "state": req["state"]})
		case r.Method == "GET" && strings.Contains(path, "/git/ref/heads/"):
			enc(w, map[string]any{"ref": "x", "object": map[string]any{"sha": "headsha"}})
		case r.Method == "GET" && strings.Contains(path, "/git/commits/"):
			sha := path[strings.LastIndex(path, "/")+1:]
			m := map[string]any{"sha": sha, "tree": map[string]any{"sha": "tree-" + sha}}
			age := time.Duration(0)
			if sha == "headsha" {
				age = g.baseAge
			}
			for _, p := range g.open {
				if sha == fmt.Sprintf("sha%d", p.Number) {
					age = p.HeadAge
				}
			}
			if age > 0 {
				m["committer"] = map[string]any{"date": time.Now().Add(-age).UTC().Format(time.RFC3339)}
			}
			enc(w, m)
		case r.Method == "GET" && strings.Contains(path, "/compare/"):
			files := []map[string]any{}
			for _, f := range g.headFiles {
				files = append(files, map[string]any{"filename": f})
			}
			enc(w, map[string]any{"files": files})
		case r.Method == "GET" && strings.HasSuffix(path, "/files"):
			var num int
			fmt.Sscanf(strings.TrimPrefix(path, "/repos/o/r/pulls/"), "%d", &num)
			files := []map[string]any{}
			for _, p := range g.open {
				if p.Number == num {
					for _, f := range p.Files {
						files = append(files, map[string]any{"filename": f, "patch": "p"})
					}
				}
			}
			enc(w, files)
		case r.Method == "GET" && strings.HasSuffix(path, "/pulls"):
			if r.URL.Query().Get("head") != "" {
				enc(w, []any{})
				return
			}
			src := g.open
			if r.URL.Query().Get("state") == "closed" {
				src = g.closed
			}
			out := []map[string]any{}
			for _, p := range src {
				out = append(out, prJSON(p))
			}
			enc(w, out)
		case r.Method == "GET" && strings.HasSuffix(path, "/comments"):
			out := []map[string]any{}
			for i, body := range g.existingComments {
				out = append(out, map[string]any{"id": i + 1, "body": body, "user": map[string]any{"login": "hive-app[bot]", "type": "Bot"}})
			}
			enc(w, out)
		case r.Method == "GET" && strings.HasPrefix(path, "/repos/o/r/labels/"):
			enc(w, map[string]any{"name": "x"})
		case r.Method == "GET" && strings.Contains(path, "/issues/"):
			var num int
			fmt.Sscanf(strings.TrimPrefix(path, "/repos/o/r/issues/"), "%d", &num)
			state := "closed"
			for _, n := range g.openIssues {
				if n == num {
					state = "open"
				}
			}
			enc(w, map[string]any{"number": num, "state": state})
		case r.Method == "POST" && strings.HasSuffix(path, "/comments"):
			g.mu.Lock()
			g.comments++
			g.commentPaths = append(g.commentPaths, path)
			g.mu.Unlock()
			_, _ = io.WriteString(w, `{"id":1}`)
		case r.Method == "PATCH" && strings.Contains(path, "/issues/comments/"):
			g.mu.Lock()
			g.edits++
			g.mu.Unlock()
			_, _ = io.WriteString(w, `{"id":1}`)
		case r.Method == "POST" && strings.HasSuffix(path, "/pulls"):
			g.mu.Lock()
			g.created++
			g.mu.Unlock()
			enc(w, map[string]any{"number": 99, "html_url": "https://github.com/o/r/pull/99"})
		case r.Method == "GET" && strings.HasSuffix(path, "/repos/o/r"):
			enc(w, map[string]any{"name": "r", "default_branch": "main"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCreatePR_DuplicateGuard(t *testing.T) {
	const bot = "hive[bot]"
	tests := []struct {
		name         string
		g            *guardServer
		body         string
		wantReason   string
		wantNumber   int
		wantComments int
		holdLabels   []string
	}{
		{
			name:         "open PR already closes same issue",
			g:            &guardServer{open: []guardPR{{Number: 7, Ref: "a", Body: "Fixes #42", User: "human"}}},
			body:         "Closes #42",
			wantReason:   DuplicateReasonClosesIssue,
			wantNumber:   7,
			wantComments: 1,
		},
		{
			name:         "overlapping file set with bot PR",
			g:            &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}}}, headFiles: []string{"a.go"}},
			body:         "no keyword",
			wantReason:   DuplicateReasonOverlappingFiles,
			wantNumber:   8,
			wantComments: 1,
		},
		{
			name:       "held bot PR containing the head's file does not absorb it",
			g:          &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{"hold"}}}, headFiles: []string{"a.go"}},
			body:       "no keyword",
			wantNumber: 99,
		},
		{
			name:       "stalled bot PR does not absorb the head",
			g:          &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{"stage/stalled"}}}, headFiles: []string{"a.go"}},
			body:       "no keyword",
			wantNumber: 99,
		},
		{
			name:       "dirty bot PR does not absorb the head",
			g:          &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, MergeableState: "dirty"}}, headFiles: []string{"a.go"}},
			body:       "no keyword",
			wantNumber: 99,
		},
		{
			name:         "failed single-PR GET does not hide an overlapping PR",
			g:            &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, MergeableState: "dirty"}}, headFiles: []string{"a.go"}, failPath: "/pulls/8", failStatus: 500, failExact: true},
			body:         "no keyword",
			wantReason:   DuplicateReasonOverlappingFiles,
			wantNumber:   8,
			wantComments: 1,
		},
		{
			name:       "label the automerge sweep treats as held does not absorb the head",
			g:          &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{"area/stakeholder"}}}, headFiles: []string{"a.go"}},
			body:       "no keyword",
			wantNumber: 99,
		},
		{
			name:       "hold/review bot PR does not absorb the head",
			g:          &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{"hold/review"}}}, headFiles: []string{"a.go"}},
			body:       "no keyword",
			wantNumber: 99,
		},
		{
			name:       "configured extra hold label does not absorb the head",
			g:          &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{"blocked/customer"}}}, headFiles: []string{"a.go"}},
			body:       "no keyword",
			wantNumber: 99,
			holdLabels: []string{"blocked/customer"},
		},
		{
			name:         "label configured as hold elsewhere still overlaps when not configured here",
			g:            &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{"blocked/customer"}}}, headFiles: []string{"a.go"}},
			body:         "no keyword",
			wantReason:   DuplicateReasonOverlappingFiles,
			wantNumber:   8,
			wantComments: 1,
		},
		{
			name:       "do-not-merge/hold bot PR does not absorb the head",
			g:          &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{"do-not-merge/hold"}}}, headFiles: []string{"a.go"}},
			body:       "no keyword",
			wantNumber: 99,
		},
		{
			name:         "unrelated label and clean state still overlap",
			g:            &guardServer{open: []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{"kind/bug"}, MergeableState: "clean"}}, headFiles: []string{"a.go"}},
			body:         "no keyword",
			wantReason:   DuplicateReasonOverlappingFiles,
			wantNumber:   8,
			wantComments: 1,
		},
		{
			name:         "held PR still counts for the closes-issue check",
			g:            &guardServer{open: []guardPR{{Number: 7, Ref: "a", Body: "Fixes #42", User: bot, Labels: []string{"hold"}}}},
			body:         "Closes #42",
			wantReason:   DuplicateReasonClosesIssue,
			wantNumber:   7,
			wantComments: 1,
		},
		{
			name:       "merged PR already fixed issue",
			g:          &guardServer{closed: []guardPR{{Number: 5, Ref: "c", Body: "resolves #42", Merged: true}}},
			body:       "Closes #42",
			wantReason: DuplicateReasonMergedFix,
			wantNumber: 5,
		},
		{
			name: "different issue and disjoint files opens a PR",
			g: &guardServer{
				open:      []guardPR{{Number: 9, Ref: "d", Body: "Closes #1", User: bot, Files: []string{"x.go", "y.go"}}},
				closed:    []guardPR{{Number: 4, Ref: "e", Body: "Closes #2", Merged: true}},
				headFiles: []string{"a.go", "x.go"},
			},
			body:       "Closes #42",
			wantNumber: 99,
		},
		{
			name: "single shared file by a non-bot PR does not block",
			g: &guardServer{
				open:      []guardPR{{Number: 9, Ref: "d", User: "human", Files: []string{"a.go"}}},
				headFiles: []string{"a.go"},
			},
			body:       "x",
			wantNumber: 99,
		},
		{
			// hivecommons/hive#22664: sharing only a code-example number is
			// not sharing a closing issue.
			name:       "open PR whose only shared number is a code example does not block",
			g:          &guardServer{open: []guardPR{{Number: 7, Ref: "a", Body: "Syntax: `Fixes #42`. Closes #1", User: "human"}}},
			body:       "Closes #42",
			wantNumber: 99,
		},
		{
			name:       "head whose only shared number is a code example is not a duplicate",
			g:          &guardServer{open: []guardPR{{Number: 7, Ref: "a", Body: "Fixes #42", User: "human"}}},
			body:       "Demonstrates `Fixes #42`.\n\nCloses #43",
			wantNumber: 99,
		},
		{
			name:       "merged PR whose only shared number is a fenced example is not a merged fix",
			g:          &guardServer{closed: []guardPR{{Number: 5, Ref: "c", Body: "```\nresolves #42\n```\nresolves #1", Merged: true}}},
			body:       "Closes #42",
			wantNumber: 99,
		},
		{
			name:       "merged fix for a reopened issue does not block the follow-up",
			g:          &guardServer{closed: []guardPR{{Number: 5, Ref: "c", Body: "resolves #42", Merged: true}}, openIssues: []int{42}},
			body:       "Closes #42",
			wantNumber: 99,
		},
		{
			name:       "closed but unmerged PR is not a merged fix",
			g:          &guardServer{closed: []guardPR{{Number: 5, Ref: "c", Body: "resolves #42", Merged: false}}},
			body:       "Closes #42",
			wantNumber: 99,
		},
		{
			name:       "draft PR closing the same issue is skipped",
			g:          &guardServer{open: []guardPR{{Number: 7, Ref: "a", Body: "Fixes #42", User: "human", Draft: true}}},
			body:       "Closes #42",
			wantNumber: 99,
		},
		{
			// hivecommons/hive#27696: a draft-first repository opens every
			// hive PR as a draft.
			name:         "the hive's own draft closing the same issue is a duplicate",
			g:            &guardServer{open: []guardPR{{Number: 7, Ref: "a", Body: "Fixes #42", User: bot, Draft: true, Labels: []string{wipMirrorLabel}}}},
			body:         "Closes #42",
			wantReason:   DuplicateReasonClosesIssue,
			wantNumber:   7,
			wantComments: 1,
		},
		{
			name:       "the hive's own stalled draft closing the same issue is skipped",
			g:          &guardServer{open: []guardPR{{Number: 7, Ref: "a", Body: "Fixes #42", User: bot, Draft: true, Labels: []string{"stage/stalled"}}}},
			body:       "Closes #42",
			wantNumber: 99,
		},
		{
			// hivecommons/hive#27696: the hive parked its own PR on a question
			// for the owner, then opened a second PR that answered it.
			name:         "the hive's own PR parked on a question absorbs a head on the same finding",
			g:            &guardServer{open: []guardPR{{Number: 8, Ref: "b", Body: "Refs #42", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{DefaultDecisionNeededLabel}}}, headFiles: []string{"a.go"}},
			body:         "Part of #42",
			wantReason:   DuplicateReasonOverlappingFiles,
			wantNumber:   8,
			wantComments: 1,
		},
		{
			name:       "the hive's own parked PR on another finding does not absorb the head",
			g:          &guardServer{open: []guardPR{{Number: 8, Ref: "b", Body: "Refs #41", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{DefaultDecisionNeededLabel}}}, headFiles: []string{"a.go"}},
			body:       "Part of #42",
			wantNumber: 99,
		},
		{
			name:       "a person's hold on the hive's own PR still keeps the head apart",
			g:          &guardServer{open: []guardPR{{Number: 8, Ref: "b", Body: "Refs #42", User: bot, Files: []string{"a.go", "b.go"}, Labels: []string{DefaultDecisionNeededLabel, "hold"}}}, headFiles: []string{"a.go"}},
			body:       "Part of #42",
			wantNumber: 99,
		},
		{
			name: "redirect comment is not stacked on retry",
			g: &guardServer{
				open:             []guardPR{{Number: 7, Ref: "a", Body: "Fixes #42", User: "human"}},
				existingComments: []string{duplicateGuardMarker + " from `new-branch`"},
			},
			body:         "Closes #42",
			wantReason:   DuplicateReasonClosesIssue,
			wantNumber:   7,
			wantComments: 0,
		},
		{
			name: "head file set containing the bot PR's set is a duplicate",
			g: &guardServer{
				open:      []guardPR{{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}}},
				headFiles: []string{"a.go", "b.go"},
			},
			body:         "no keyword",
			wantReason:   DuplicateReasonOverlappingFiles,
			wantNumber:   8,
			wantComments: 1,
		},
		{
			// hivecommons/hive#22514: a person's PR fixing the same cross-repo
			// tracker without a closing keyword, on the same file.
			name: "person PR referencing the same cross-repo issue on the same files is a duplicate",
			g: &guardServer{
				open:      []guardPR{{Number: 7, Ref: "a", Body: "Fixes the r half of x/console#25376.", User: "human", Files: []string{"CONTRIBUTING.md"}}},
				headFiles: []string{"CONTRIBUTING.md"},
			},
			body:         "Related: x/console#25376",
			wantReason:   DuplicateReasonSameIssueFiles,
			wantNumber:   7,
			wantComments: 1,
		},
		{
			name: "person PR on the same issue that misses a file the head edits does not block",
			g: &guardServer{
				open:      []guardPR{{Number: 7, Ref: "a", Body: "Refs x/console#25376", User: "human", Files: []string{"CONTRIBUTING.md"}}},
				headFiles: []string{"CONTRIBUTING.md", "README.md"},
			},
			body:       "Related: https://github.com/x/console/issues/25376",
			wantNumber: 99,
		},
		{
			name: "person PR on the same files for a different issue does not block",
			g: &guardServer{
				open:      []guardPR{{Number: 7, Ref: "a", Body: "Refs x/console#1", User: "human", Files: []string{"CONTRIBUTING.md"}}},
				headFiles: []string{"CONTRIBUTING.md"},
			},
			body:       "Related: x/console#25376",
			wantNumber: 99,
		},
		{
			name: "other bot PR on the same issue and files is not a person",
			g: &guardServer{
				open:      []guardPR{{Number: 7, Ref: "a", Body: "Refs #12", User: "renovate[bot]", Files: []string{"go.mod"}}},
				headFiles: []string{"go.mod"},
			},
			body:       "Part of #12",
			wantNumber: 99,
		},
		{
			name: "terminal lookup failure degrades to opening the PR",
			g: &guardServer{
				open:       []guardPR{{Number: 7, Ref: "a", Body: "Fixes #42", User: "human"}},
				failPath:   "per_page=100&state=open",
				failStatus: http.StatusForbidden,
			},
			body:       "Closes #42",
			wantNumber: 99,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := tt.g
			srv := g.start(t)
			c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
			c.SetAppBotLogin(bot)
			c.SetHoldLabels(tt.holdLabels)
			res, err := c.CreatePR(context.Background(), "o/r", "new-branch", "main", "title", tt.body)
			if err != nil {
				t.Fatalf("CreatePR: %v", err)
			}
			if res.Number != tt.wantNumber || res.DuplicateReason != tt.wantReason {
				t.Errorf("got #%d reason %q, want #%d reason %q", res.Number, res.DuplicateReason, tt.wantNumber, tt.wantReason)
			}
			if wantDup := tt.wantReason != ""; res.IsDuplicate() != wantDup || res.AlreadyExisted != wantDup {
				t.Errorf("IsDuplicate=%v AlreadyExisted=%v, want %v", res.IsDuplicate(), res.AlreadyExisted, wantDup)
			}
			wantCreated := 0
			if tt.wantReason == "" {
				wantCreated = 1
			}
			if g.created != wantCreated {
				t.Errorf("created %d PRs, want %d", g.created, wantCreated)
			}
			if g.comments != tt.wantComments {
				t.Errorf("posted %d comments, want %d", g.comments, tt.wantComments)
			}
		})
	}
}

func TestCreatePR_DuplicateGuardRetryableFailuresFailClosed(t *testing.T) {
	for _, tc := range []struct{ name, failPath string }{
		{"open PR list", "per_page=100&state=open"},
		{"compare", "/compare/"},
		{"merged fix list", "state=closed"},
		{"issue state", "/issues/42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &guardServer{
				open:      []guardPR{{Number: 8, Ref: "b", User: "hive[bot]", Files: []string{"a.go"}}},
				closed:    []guardPR{{Number: 5, Ref: "c", Body: "resolves #42", Merged: true}},
				headFiles: []string{"z.go"},
				failPath:  tc.failPath, failStatus: http.StatusBadGateway,
			}
			srv := g.start(t)
			c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
			c.SetAppBotLogin("hive[bot]")
			_, err := c.CreatePR(context.Background(), "o/r", "new-branch", "main", "title", "Closes #42")
			// The open-PR list is shared with the duplicate-tree guard, which
			// may report the failure first; either way the request stays queued.
			if err == nil || !strings.Contains(err.Error(), "lookup failed with retryable error") {
				t.Fatalf("CreatePR err = %v, want retryable lookup error", err)
			}
			if g.created != 0 {
				t.Errorf("created %d PRs, want 0 (request must stay queued)", g.created)
			}
		})
	}
}

// A candidate whose file set cannot be read definitively (files endpoint
// failing, or an empty list GitHub may return for a capped diff) is skipped
// rather than blocking the PR, and the failure is not escalated to a retryable
// lookup error: the request must not stay queued on one unreadable sibling.
// PR numbers are unique to this test because prChangedFiles caches fingerprints
// process-wide by repo/number/head SHA.
func TestCreatePR_DuplicateGuardSkipsUnreadableCandidate(t *testing.T) {
	const bot = "hive[bot]"
	for _, tc := range []struct {
		name string
		g    *guardServer
	}{
		{
			name: "files endpoint fails for the candidate",
			g: &guardServer{
				open:       []guardPR{{Number: 801, Ref: "b", User: bot, Files: []string{"a.go"}}},
				headFiles:  []string{"a.go"},
				failPath:   "/pulls/801/files",
				failStatus: http.StatusBadGateway,
			},
		},
		{
			name: "candidate reports no files",
			g: &guardServer{
				open:      []guardPR{{Number: 802, Ref: "b", User: bot}},
				headFiles: []string{"a.go"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := tc.g.start(t)
			c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
			c.SetAppBotLogin("hive[bot]")
			res, err := c.CreatePR(context.Background(), "o/r", "new-branch", "main", "title", "no keyword")
			if err != nil {
				t.Fatalf("CreatePR: %v", err)
			}
			if res.Number != 99 || res.IsDuplicate() {
				t.Errorf("got #%d reason %q, want a freshly opened #99", res.Number, res.DuplicateReason)
			}
			if tc.g.created != 1 {
				t.Errorf("created %d PRs, want 1", tc.g.created)
			}
		})
	}
}

// The file-set walk reads at most maxDuplicateTreeCandidates bot PRs: a
// duplicate sitting past the cap is not detected, so the PR opens. Pins the
// bound so a change to it is a deliberate one.
func TestCreatePR_DuplicateGuardStopsAtCandidateCap(t *testing.T) {
	const bot = "hive[bot]"
	g := &guardServer{headFiles: []string{"dup.go"}}
	for i := 0; i < maxDuplicateTreeCandidates; i++ {
		n := 1000 + i
		g.open = append(g.open, guardPR{Number: n, Ref: fmt.Sprintf("b%d", n), User: bot, Files: []string{fmt.Sprintf("f%d.go", n)}})
	}
	// Identical file set, but only reachable as candidate index == cap.
	g.open = append(g.open, guardPR{Number: 1999, Ref: "b1999", User: bot, Files: []string{"dup.go"}})
	srv := g.start(t)
	c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
	c.SetAppBotLogin("hive[bot]")
	res, err := c.CreatePR(context.Background(), "o/r", "new-branch", "main", "title", "no keyword")
	if err != nil {
		t.Fatalf("CreatePR: %v", err)
	}
	if res.Number != 99 || res.IsDuplicate() {
		t.Errorf("got #%d reason %q, want a freshly opened #99 (candidate past the cap must not be inspected)", res.Number, res.DuplicateReason)
	}
	// Move the duplicate inside the cap and the same guard refuses the PR.
	g.open = append([]guardPR{g.open[len(g.open)-1]}, g.open[:len(g.open)-1]...)
	g.created = 0
	res, err = c.CreatePR(context.Background(), "o/r", "new-branch", "main", "title", "no keyword")
	if err != nil {
		t.Fatalf("CreatePR (dup inside cap): %v", err)
	}
	if res.Number != 1999 || res.DuplicateReason != DuplicateReasonOverlappingFiles {
		t.Errorf("got #%d reason %q, want #1999 %q", res.Number, res.DuplicateReason, DuplicateReasonOverlappingFiles)
	}
	if g.created != 0 {
		t.Errorf("created %d PRs, want 0", g.created)
	}
}

// The redirect comment is courtesy; the refusal is the enforcement. A failure
// reading or posting the comment must not surface as a CreatePR error, and
// must not turn the refusal into a freshly opened PR.
func TestCreatePR_DuplicateGuardRedirectCommentFailureIsNotFatal(t *testing.T) {
	for _, tc := range []struct {
		name, method string
	}{
		{"listing existing comments fails", http.MethodGet},
		{"posting the comment fails", http.MethodPost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &guardServer{
				open:       []guardPR{{Number: 7, Ref: "a", Body: "Fixes #42", User: "human"}},
				failPath:   "/issues/7/comments",
				failMethod: tc.method,
				failStatus: http.StatusInternalServerError,
			}
			srv := g.start(t)
			c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
			res, err := c.CreatePR(context.Background(), "o/r", "new-branch", "main", "title", "Closes #42")
			if err != nil {
				t.Fatalf("CreatePR: %v", err)
			}
			if res.Number != 7 || res.DuplicateReason != DuplicateReasonClosesIssue {
				t.Errorf("got #%d reason %q, want #7 %q", res.Number, res.DuplicateReason, DuplicateReasonClosesIssue)
			}
			if g.created != 0 {
				t.Errorf("created %d PRs, want 0", g.created)
			}
			if g.comments != 0 {
				t.Errorf("recorded %d posted comments, want 0", g.comments)
			}
		})
	}
}

func TestFileSetContained(t *testing.T) {
	head := map[string]bool{"a.go": true, "b.go": true}
	for _, tc := range []struct {
		name  string
		other []string
		want  bool
	}{
		{"empty other is never contained", nil, false},
		{"other inside head", []string{"a.go"}, true},
		{"identical sets", []string{"a.go", "b.go"}, true},
		{"head inside other", []string{"a.go", "b.go", "c.go"}, true},
		{"partial overlap", []string{"a.go", "c.go"}, false},
		{"disjoint", []string{"c.go"}, false},
	} {
		if got := fileSetContained(head, tc.other); got != tc.want {
			t.Errorf("%s: fileSetContained(head, %v) = %v, want %v", tc.name, tc.other, got, tc.want)
		}
	}
}

func TestDuplicateGuardComment(t *testing.T) {
	pr := &gh.PullRequest{Number: gh.Ptr(7)}
	for _, tc := range []struct {
		reason, want string
	}{
		{DuplicateReasonClosesIssue, "this PR already closes #42"},
		{DuplicateReasonMergedFix, "this merged PR already closed #42"},
		{DuplicateReasonOverlappingFiles, "overlapping set of files"},
		{DuplicateReasonSameIssueFiles, "same files for x/y#42"},
	} {
		got := duplicateGuardComment(&duplicateFinding{pr: pr, reason: tc.reason, issue: 42, ref: "x/y#42"}, "new-branch")
		if !strings.Contains(got, duplicateGuardMarker) || !strings.Contains(got, "`new-branch`") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: comment %q lacks marker, head or %q", tc.reason, got, tc.want)
		}
	}
}

func TestClosingIssueRefs(t *testing.T) {
	got := closingIssueRefs("Closes #1, fixes O/R#2, Resolved: https://github.com/o/r/issues/3, closes x/y#4, Refs #5, fixed #6, closed #7", "o", "r")
	for _, n := range []int{1, 2, 3, 6, 7} {
		if !got[n] {
			t.Errorf("missing #%d in %v", n, got)
		}
	}
	if got[4] || got[5] {
		t.Errorf("foreign-repo or non-closing refs leaked: %v", got)
	}
}

// TestClosingIssueRefsIgnoresCodeExamples covers hivecommons/hive#22664: a
// closing keyword inside an inline code span or a fenced block demonstrates
// the syntax and closes nothing, while a real trailer beside it still counts.
func TestClosingIssueRefsIgnoresCodeExamples(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []int
	}{
		{"inline example only", "`Fixes #12`, `o/r#12` and `Fixes the bug in #12` are unchanged.", nil},
		{"fenced example only", "Usage:\n\n```markdown\nCloses #12\nfixes https://github.com/o/r/issues/13\n```\n", nil},
		{"inline example beside a real trailer", "`Fixes #12`, `o/r#12` and `Fixes the bug in #12` are unchanged.\n\nCloses #22654", []int{22654}},
		{"fenced example beside a real trailer", "```\nFixes #12\n```\nFixes o/r#22654", []int{22654}},
		{"real URL trailer still counts", "Example: `closes #12`.\nResolves https://github.com/o/r/issues/22654", []int{22654}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := closingIssueRefs(tt.body, "o", "r")
			if len(got) != len(tt.want) {
				t.Fatalf("closingIssueRefs = %v, want %v", got, tt.want)
			}
			for _, n := range tt.want {
				if !got[n] {
					t.Fatalf("closingIssueRefs = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestIssueReferences(t *testing.T) {
	got := issueReferences("Fixes the half of X/Console#25376; see https://github.com/a/b/issues/3 and #5 (not &#39; or ## 6)", "o", "r")
	for _, k := range []string{"x/console#25376", "a/b#3", "o/r#5"} {
		if !got[k] {
			t.Errorf("missing %s in %v", k, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("unexpected refs: %v", got)
	}
}

// TestCreatePR_DuplicateGuardSupersedesRedBotPR covers hivecommons/hive#22013:
// a new PR that declares `Supersedes #N` for an overlapping App-bot PR that
// has been red for 24h opens and closes #N; the same claim against a green,
// recently-red or other-repo PR is still refused, and nothing is closed.
func TestCreatePR_DuplicateGuardSupersedesRedBotPR(t *testing.T) {
	const bot = "dependabot[bot]"
	tests := []struct {
		name       string
		pr         guardPR
		baseAge    time.Duration
		body       string
		wantNumber int
		wantReason string
		wantClosed []int
	}{
		{
			name:       "red for over 24h is superseded and closed",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, RedFor: 30 * time.Hour},
			body:       "Supersedes #8\n\nCloses #42",
			wantNumber: 99,
			wantClosed: []int{8},
		},
		{
			name:       "bot PR dirty for over 24h is superseded and closed",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, MergeableState: "dirty", HeadAge: 30 * time.Hour},
			baseAge:    26 * time.Hour,
			body:       "Supersedes #8",
			wantNumber: 99,
			wantClosed: []int{8},
		},
		{
			// hivecommons/hive#22026 review: the base moved an hour ago, so
			// the conflict may be minutes old and the PR is not yet exempt.
			name:       "bot PR whose conflict may be recent is still refused",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, MergeableState: "dirty", HeadAge: 30 * time.Hour},
			baseAge:    time.Hour,
			body:       "Supersedes #8",
			wantNumber: 8,
			wantReason: DuplicateReasonOverlappingFiles,
		},
		{
			name:       "bot PR with a recent head and a conflict is still refused",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, MergeableState: "dirty", HeadAge: time.Hour},
			baseAge:    30 * time.Hour,
			body:       "Supersedes #8",
			wantNumber: 8,
			wantReason: DuplicateReasonOverlappingFiles,
		},
		{
			name:       "recently dirty bot PR red for over 24h is superseded and closed",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, MergeableState: "dirty", RedFor: 30 * time.Hour},
			baseAge:    time.Hour,
			body:       "Supersedes #8",
			wantNumber: 99,
			wantClosed: []int{8},
		},
		{
			name:       "red bot PR sharing the closed issue is superseded and closed",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Body: "Fixes #42", RedFor: 48 * time.Hour},
			body:       "Supersedes #8\nCloses #42",
			wantNumber: 99,
			wantClosed: []int{8},
		},
		{
			name:       "green PR is still refused",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, GreenCI: true},
			body:       "Supersedes #8",
			wantNumber: 8,
			wantReason: DuplicateReasonOverlappingFiles,
		},
		{
			name:       "recently red PR is still refused",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, RedFor: 2 * time.Hour},
			body:       "Supersedes #8",
			wantNumber: 8,
			wantReason: DuplicateReasonOverlappingFiles,
		},
		{
			name:       "red PR not named by Supersedes is still refused",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, RedFor: 30 * time.Hour},
			body:       "Supersedes #7",
			wantNumber: 8,
			wantReason: DuplicateReasonOverlappingFiles,
		},
		{
			name:       "Supersedes naming another repository's PR is still refused",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, RedFor: 30 * time.Hour},
			body:       "Supersedes other/repo#8",
			wantNumber: 8,
			wantReason: DuplicateReasonOverlappingFiles,
		},
		{
			// Merged contract: the overlap guard only considers hive-agent PRs,
			// or another bot's PR when the body carries a Supersedes claim
			// (see findOverlappingBotPR and projectbluefin/server#637). A
			// dependency-bot PR with no claim and no hive-agent identity is
			// not a candidate, so the head opens rather than being refused.
			name:       "red dependency bot PR without a Supersedes claim does not block the head",
			pr:         guardPR{Number: 8, Ref: "b", User: bot, Files: []string{"a.go"}, RedFor: 30 * time.Hour},
			body:       "no keyword",
			wantNumber: 99,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &guardServer{open: []guardPR{tt.pr}, headFiles: []string{"a.go"}, baseAge: tt.baseAge}
			srv := g.start(t)
			c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
			res, err := c.CreatePR(context.Background(), "o/r", "new-branch", "main", "title", tt.body)
			if err != nil {
				t.Fatalf("CreatePR: %v", err)
			}
			if res.Number != tt.wantNumber || res.DuplicateReason != tt.wantReason {
				t.Fatalf("got #%d reason %q, want #%d reason %q", res.Number, res.DuplicateReason, tt.wantNumber, tt.wantReason)
			}
			wantCreated := 0
			if tt.wantReason == "" {
				wantCreated = 1
			}
			if g.created != wantCreated {
				t.Errorf("created %d PRs, want %d", g.created, wantCreated)
			}
			if fmt.Sprint(g.closedPRs) != fmt.Sprint(tt.wantClosed) {
				t.Errorf("closed PRs %v, want %v", g.closedPRs, tt.wantClosed)
			}
			// A refusal leaves a redirect on the blocking PR and a
			// supersession leaves a notice on the closed PR; a head that
			// simply opens (no candidate found) posts nothing.
			wantComments := 0
			if tt.wantReason != "" || len(tt.wantClosed) > 0 {
				wantComments = 1
			}
			if g.comments != wantComments {
				t.Errorf("posted %d comments, want %d", g.comments, wantComments)
			}
		})
	}
}

func TestSupersedesSameRepoPR(t *testing.T) {
	for _, tt := range []struct {
		body string
		want bool
	}{
		{"Supersedes #8", true},
		{"supersedes: #8", true},
		{"Supersedes o/r#8", true},
		{"Supersedes https://github.com/o/r/pull/8", true},
		{"Supersedes other/repo#8", false},
		{"Supersedes https://github.com/other/repo/pull/8", false},
		{"Supersedes #80", false},
		{"Closes #8", false},
	} {
		if got := supersedesSameRepoPR(tt.body, "o", "r", 8); got != tt.want {
			t.Errorf("supersedesSameRepoPR(%q) = %v, want %v", tt.body, got, tt.want)
		}
	}
}

// TestPRRedSince covers how the supersede exemption dates a PR's red head:
// failing check runs across pages, failing commit statuses (created_at, or
// updated_at when created_at is missing), and the reads that leave the PR
// not red.
func TestPRRedSince(t *testing.T) {
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	run := func(id int, name, conclusion string, d time.Duration) map[string]any {
		return map[string]any{"id": id, "name": name, "status": "completed", "conclusion": conclusion,
			"head_sha": "sha8", "app": map[string]any{"id": 1}, "completed_at": ago(d)}
	}
	tests := []struct {
		name      string
		sha       string
		page1     []map[string]any
		page2     []map[string]any
		statuses  []map[string]any
		runsFail  bool
		wantOK    bool
		wantAtMin time.Duration
	}{
		{name: "no head sha", sha: "", wantOK: false},
		{name: "check runs unreadable", sha: "sha8", runsFail: true, wantOK: false},
		{name: "green only", sha: "sha8", page1: []map[string]any{run(1, "build", "success", 30*time.Hour)}, wantOK: false},
		{name: "unnamed red run ignored", sha: "sha8", page1: []map[string]any{run(1, "", "failure", 30*time.Hour)}, wantOK: false},
		{
			name: "red run on second page", sha: "sha8",
			page1:  []map[string]any{run(1, "build", "success", 30*time.Hour)},
			page2:  []map[string]any{run(2, "test", "failure", 30*time.Hour)},
			wantOK: true, wantAtMin: 29 * time.Hour,
		},
		{
			name: "failing status dated by created_at", sha: "sha8",
			statuses: []map[string]any{{"state": "failure", "context": "ci", "created_at": ago(40 * time.Hour)}},
			wantOK:   true, wantAtMin: 39 * time.Hour,
		},
		{
			name: "erroring status dated by updated_at", sha: "sha8",
			statuses: []map[string]any{{"state": "error", "context": "ci", "updated_at": ago(26 * time.Hour)}},
			wantOK:   true, wantAtMin: 25 * time.Hour,
		},
		{
			name: "earliest of run and status wins", sha: "sha8",
			page1:    []map[string]any{run(1, "build", "failure", 2*time.Hour)},
			statuses: []map[string]any{{"state": "failure", "context": "ci", "created_at": ago(50 * time.Hour)}, {"state": "success", "context": "ok"}},
			wantOK:   true, wantAtMin: 49 * time.Hour,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var srvURL string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					if tt.runsFail {
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = io.WriteString(w, `{"message":"injected"}`)
						return
					}
					runs := tt.page1
					if r.URL.Query().Get("page") == "2" {
						runs = tt.page2
					} else if tt.page2 != nil {
						w.Header().Set("Link", fmt.Sprintf(`<%s%s?page=2>; rel="next"`, srvURL, r.URL.Path))
					}
					if runs == nil {
						runs = []map[string]any{}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
				case strings.HasSuffix(r.URL.Path, "/status"):
					sts := tt.statuses
					if sts == nil {
						sts = []map[string]any{}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"state": "failure", "sha": tt.sha, "statuses": sts})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)
			srvURL = srv.URL
			c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
			pr := &gh.PullRequest{Number: gh.Ptr(8), Head: &gh.PullRequestBranch{SHA: gh.Ptr(tt.sha)}}
			since, ok := c.prRedSince(context.Background(), "o", "r", pr)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (since %v)", ok, tt.wantOK, since)
			}
			if tt.wantOK && time.Since(since) < tt.wantAtMin {
				t.Errorf("red since %v ago, want at least %v", time.Since(since), tt.wantAtMin)
			}
		})
	}
}

// TestSupersedeExemptRefusals covers the claims the exemption rejects before
// reading any CI: no PR, a human author, a held label, the policy switched
// off, and a non-positive PR number.
func TestSupersedeExemptRefusals(t *testing.T) {
	bot := &gh.User{Login: gh.Ptr("dependabot[bot]")}
	tests := []struct {
		name     string
		pr       *gh.PullRequest
		disabled bool
	}{
		{name: "nil PR", pr: nil},
		{name: "human author", pr: &gh.PullRequest{Number: gh.Ptr(8), User: &gh.User{Login: gh.Ptr("alice")}}},
		{name: "do-not-merge label", pr: &gh.PullRequest{Number: gh.Ptr(8), User: bot, Labels: []*gh.Label{{Name: gh.Ptr("do-not-merge")}}}},
		{name: "policy disabled", pr: &gh.PullRequest{Number: gh.Ptr(8), User: bot}, disabled: true},
		{name: "zero number", pr: &gh.PullRequest{Number: gh.Ptr(0), User: bot}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &guardServer{open: []guardPR{{Number: 8, User: "dependabot[bot]", MergeableState: "dirty"}}}
			srv := g.start(t)
			c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
			if tt.disabled {
				c.SetSupersededAutoClosePolicy(func(string) (bool, int) { return false, 0 })
			}
			if c.supersedeExempt(context.Background(), "o", "r", tt.pr, "Supersedes #8\nSupersedes #0", true) {
				t.Errorf("supersedeExempt = true, want false")
			}
		})
	}
}

// TestCloseSupersededAtCreateFailures covers the best-effort close: a notice
// or label that cannot be written leaves the superseded PR open.
func TestCloseSupersededAtCreateFailures(t *testing.T) {
	tests := []struct {
		name         string
		failPath     string
		wantComments int
	}{
		{name: "notice fails", failPath: "/issues/8/comments", wantComments: 0},
		{name: "label fails", failPath: "/issues/8/labels", wantComments: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &guardServer{failPath: tt.failPath, failStatus: http.StatusInternalServerError, failMethod: "POST"}
			srv := g.start(t)
			c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
			c.closeSupersededAtCreate(context.Background(), "o", "r", &gh.PullRequest{Number: gh.Ptr(99)},
				[]*gh.PullRequest{{Number: gh.Ptr(8)}})
			if len(g.closedPRs) != 0 {
				t.Errorf("closed PRs %v, want none", g.closedPRs)
			}
			if g.comments != tt.wantComments {
				t.Errorf("posted %d comments, want %d", g.comments, tt.wantComments)
			}
		})
	}
}

// raceCreateServer is a GitHub stand-in for the create race: it serves the
// lookups createPR makes (per-head PRs, head commit trees, the open and
// closed PR lists, the issue) and, on POST /pulls, adds the created PR to the
// open list the way GitHub would, so a later check sees it. Every per-head
// lookup waits at a barrier until a second head has reached its checks, which
// pins the check-then-create window open: without the per-repository create
// lock, both callers are inside their checks at once while the other's PR does
// not exist yet, and both create. With the lock the second caller cannot
// arrive, so the barrier gives up after a bounded wait (a deliberate negative
// wait: proving the second caller is held out) and the first proceeds.
type raceCreateServer struct {
	mu      sync.Mutex
	created int
	open    []map[string]any

	heads    map[string]bool
	bothSeen chan struct{}
}

// awaitSecondHead records head as having reached its checks and blocks until
// two distinct heads have, or until the negative-wait bound passes.
func (s *raceCreateServer) awaitSecondHead(head string) {
	s.mu.Lock()
	if s.heads == nil {
		s.heads = map[string]bool{}
		s.bothSeen = make(chan struct{})
	}
	if !s.heads[head] {
		s.heads[head] = true
		if len(s.heads) == 2 {
			close(s.bothSeen)
		}
	}
	both := s.bothSeen
	s.mu.Unlock()
	select {
	case <-both:
	case <-time.After(150 * time.Millisecond):
	}
}

func (s *raceCreateServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := func(v any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
		}
		path := r.URL.Path
		switch {
		case r.Method == "GET" && strings.HasSuffix(path, "/comments"):
			fmt.Fprint(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(path, "/comments"):
			fmt.Fprint(w, `{"id":1}`)
		case r.Method == "GET" && strings.HasSuffix(path, "/pulls") && r.URL.Query().Get("head") != "":
			s.awaitSecondHead(r.URL.Query().Get("head"))
			fmt.Fprint(w, `[]`)
		case r.Method == "GET" && strings.HasSuffix(path, "/pulls"):
			s.mu.Lock()
			defer s.mu.Unlock()
			if r.URL.Query().Get("state") == "closed" {
				fmt.Fprint(w, `[]`)
				return
			}
			enc(s.open)
		case r.Method == "POST" && strings.HasSuffix(path, "/pulls"):
			var req struct{ Title, Head, Base, Body string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			s.mu.Lock()
			s.created++
			num := 100 + s.created
			pr := map[string]any{
				"number": num, "title": req.Title, "body": req.Body,
				"html_url": fmt.Sprintf("https://github.com/o/r/pull/%d", num),
				"head":     map[string]any{"ref": req.Head, "sha": "sha-" + req.Head},
				"base":     map[string]any{"ref": req.Base},
				"user":     map[string]any{"login": "hive[bot]"},
			}
			s.open = append(s.open, pr)
			s.mu.Unlock()
			enc(pr)
		case r.Method == "GET" && strings.Contains(path, "/git/ref/heads/"):
			head := strings.TrimPrefix(path, "/repos/o/r/git/ref/heads/")
			enc(map[string]any{"ref": "refs/heads/" + head, "object": map[string]any{"sha": "sha-" + head}})
		case r.Method == "GET" && strings.Contains(path, "/git/commits/"):
			sha := path[strings.LastIndex(path, "/")+1:]
			enc(map[string]any{"sha": sha, "tree": map[string]any{"sha": "tree-" + sha}})
		case r.Method == "GET" && strings.Contains(path, "/issues/"):
			enc(map[string]any{"number": 42, "state": "open"})
		case r.Method == "GET" && path == "/repos/o/r":
			enc(map[string]any{"name": "r", "default_branch": "main"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// hivecommons/hive#26367: the dedupe checks and the create are one step.
// createPR is reachable from the request-file watcher, the agent-runtime
// callback server and the publishing passes, so two of them can run
// concurrently in one hive; both used to pass the checks — the other's PR did
// not exist yet — and both opened, which is the duplicate pair the checks
// exist to prevent. The per-repository create lock serialises them: one
// request opens the PR, the other is redirected to it.
func TestCreatePR_ConcurrentSameIssueRequestsOpenOnePR(t *testing.T) {
	s := &raceCreateServer{}
	srv := s.start(t)
	c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
	c.SetAppBotLogin("hive[bot]")

	const workers = 2
	var wg sync.WaitGroup
	results := make([]CreatePRResult, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			head := fmt.Sprintf("fix-%d", i)
			results[i], errs[i] = c.CreatePR(context.Background(), "o/r", head, "main", "fix: the thing", "Closes #42")
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("CreatePR %d: %v", i, err)
		}
	}
	s.mu.Lock()
	created := s.created
	s.mu.Unlock()
	if created != 1 {
		t.Fatalf("%d PRs created, want 1: the check and the create must be one step", created)
	}
	opened, redirected := 0, 0
	for _, res := range results {
		if res.IsDuplicate() || res.AlreadyExisted {
			redirected++
		} else {
			opened++
		}
	}
	if opened != 1 || redirected != 1 {
		t.Fatalf("%d requests opened and %d were redirected, want 1 and 1", opened, redirected)
	}
}
