package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// heldOverlapIssue is one row the fake GitHub returns for the open-issue list.
type heldOverlapIssue struct {
	number int
	body   string
	isPR   bool
}

// heldOverlapServer answers the two reads prFiledForHelpHeldOverlap makes: the
// open-issue list (it records the labels filter it was asked for) and the
// base...head comparison.
func heldOverlapServer(t *testing.T, issues []heldOverlapIssue, changed []string, gotLabels *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues":
			*gotLabels = r.URL.Query().Get("labels")
			out := make([]map[string]any, 0, len(issues))
			for _, is := range issues {
				entry := map[string]any{
					"number": is.number, "state": "open",
					"title": "[scanner] A slow end-of-run screenshot fails a passing run",
					"body":  is.body, "created_at": "2026-12-01T00:00:00Z",
				}
				if is.isPR {
					entry["pull_request"] = map[string]any{"url": "https://github.example/o/r/pull/9"}
				}
				out = append(out, entry)
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/compare/"):
			files := make([]map[string]any, 0, len(changed))
			for _, f := range changed {
				files = append(files, map[string]any{"filename": f})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
}

const heldOverlapFinding = "`_take_fastfetch_screenshot_via_ssh` in `tests/shared/screenshot.py` does not catch the timeout. Add a test in `tests/unit/test_screenshot_capture.py`."

// projectbluefin/testsuite#1678: the scanner filed the issue for outside
// help, a contributor took it, and the scanner then opened its own pull
// request for the same fix from a branch and text that never name the issue.
// The hive merged it and the contributor's pull request was closed. The
// filer's pull request changes a file the issue cites while someone else
// holds the issue, so it is refused.
func TestPRFiledForHelpHeldOverlap_RefusesTheFilersUnnamedPR(t *testing.T) {
	var gotLabels string
	api := heldOverlapServer(t,
		[]heldOverlapIssue{{number: 9, body: heldOverlapFinding + "\n\n" + FiledForHelpMarker("scanner")}},
		[]string{"tests/shared/screenshot.py", "tests/unit/test_screenshot.py"}, &gotLabels)
	defer api.Close()
	c := claimValidationClient(t, api)

	target, filer, file := c.prFiledForHelpHeldOverlap(context.Background(), "o", "r", "main", "scanner/fix-fastfetch-ssh-timeout", "scanner-2", nil)
	if target != "o/r#9" || filer != "scanner" || file != "tests/shared/screenshot.py" {
		t.Fatalf("target=%q filer=%q file=%q, want o/r#9, scanner, tests/shared/screenshot.py", target, filer, file)
	}
	if gotLabels != "agent/scanner,hive/claimed-by-human" {
		t.Errorf("open-issue list asked for labels %q, want agent/scanner,hive/claimed-by-human", gotLabels)
	}
}

// The refusal is narrow. None of these may refuse.
func TestPRFiledForHelpHeldOverlap_LetsOtherPRsOpen(t *testing.T) {
	marked := heldOverlapFinding + "\n\n" + FiledForHelpMarker("scanner")
	shared := []string{"tests/shared/screenshot.py"}
	always := func(time.Time) bool { return true }
	for _, tt := range []struct {
		name     string
		agent    string
		issues   []heldOverlapIssue
		changed  []string
		released func(time.Time) bool
	}{
		{name: "another lane's PR", agent: "reviewer", issues: []heldOverlapIssue{{number: 9, body: marked}}, changed: shared},
		{name: "the issue has no filed-for-help marker", agent: "scanner", issues: []heldOverlapIssue{{number: 9, body: heldOverlapFinding}}, changed: shared},
		{name: "the PR changes no file the issue cites", agent: "scanner", issues: []heldOverlapIssue{{number: 9, body: marked}}, changed: []string{"tests/unit/test_other.py"}},
		{name: "the release setting handed the issue back", agent: "scanner", issues: []heldOverlapIssue{{number: 9, body: marked}}, changed: shared, released: always},
		{name: "the listed row is a pull request", agent: "scanner", issues: []heldOverlapIssue{{number: 9, body: marked, isPR: true}}, changed: shared},
		{name: "no open issue is held", agent: "scanner", changed: shared},
		{name: "no agent on the request", agent: "", issues: []heldOverlapIssue{{number: 9, body: marked}}, changed: shared},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var gotLabels string
			api := heldOverlapServer(t, tt.issues, tt.changed, &gotLabels)
			defer api.Close()
			c := claimValidationClient(t, api)
			target, filer, file := c.prFiledForHelpHeldOverlap(context.Background(), "o", "r", "main", "scanner/fix-other", tt.agent, tt.released)
			if target != "" || filer != "" || file != "" {
				t.Fatalf("target=%q filer=%q file=%q, want no refusal", target, filer, file)
			}
		})
	}
}

// A failed read never blocks a pull request: this check is an extra guard on
// top of the claim gates, so it lets the request through and the failure is
// logged.
func TestPRFiledForHelpHeldOverlap_FailedReadLetsThePROpen(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer api.Close()
	c := claimValidationClient(t, api)
	target, filer, file := c.prFiledForHelpHeldOverlap(context.Background(), "o", "r", "main", "scanner/fix-other", "scanner", nil)
	if target != "" || filer != "" || file != "" {
		t.Fatalf("target=%q filer=%q file=%q, want no refusal when GitHub cannot be read", target, filer, file)
	}
}

// projectbluefin/utah-packages#1512: the scanner filed an issue for outside
// help that cites a shared list of download sources, and a contributor took it.
// The scanner's finished work on other issues was then refused for days because
// it changed the same list. A request that says which issue it is for goes
// through; one that names no issue is still refused.
func TestPRRequestHeldOverlap_OnlyRefusesARequestThatNamesNoIssue(t *testing.T) {
	held := []heldOverlapIssue{{number: 9, body: heldOverlapFinding + "\n\n" + FiledForHelpMarker("scanner")}}
	for _, tt := range []struct {
		name   string
		body   string
		issues []int
		want   string
	}{
		{name: "closes an issue in another repository", body: "Closes o/other#1853", want: ""},
		{name: "closes another issue in this repository", body: "Fixes #12", want: ""},
		{name: "declares the issue it is for", body: "Refs #12", issues: []int{12}, want: ""},
		{name: "only refers to something", body: "Refs #1675", want: "o/r#9"},
		{name: "names nothing", body: "Catch the timeout.", want: "o/r#9"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var gotLabels string
			api := heldOverlapServer(t, held, []string{"tests/shared/screenshot.py"}, &gotLabels)
			defer api.Close()
			c := claimValidationClient(t, api)
			target, _, _ := c.prRequestHeldOverlap(context.Background(), "o", "r", PRRequest{
				Repo: "o/r", Base: "main", Head: "scanner/fix-other", Agent: "scanner",
				Title: "fix: something", Body: tt.body, IssueN: tt.issues,
			}, nil)
			if target != tt.want {
				t.Fatalf("held issue = %q, want %q", target, tt.want)
			}
		})
	}
}
