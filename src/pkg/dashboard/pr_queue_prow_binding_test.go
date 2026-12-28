package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#24356: the operator approved and merged, the dashboard said
// the PR was queued, and Prow never had it: the `prow/lgtm` commit status write
// had failed and Tide kept answering "Not mergeable. Needs approved label."
// The label and the review stand in that case, so the status stays "queued",
// but the response has to carry the gap instead of dropping it.
func TestQueueResponseCarriesProwBindingFailure(t *testing.T) {
	const head = "8a03bf2ac0c53b9346e4d69ed10d2f1dfc517c43"
	const refused = "Prow status reporting: the GitHub App lacks the statuses: write permission"

	bound := prQueueResponse(github.PRAutoMergeQueueResult{HeadSHA: head, ReviewSubmitted: true}, "lgtm")
	if bound["status"] != "queued" {
		t.Fatalf("a bound queue action reports %v", bound["status"])
	}
	if bound["head"] != head || bound["review_submitted"] != true || bound["label"] != "lgtm" {
		t.Fatalf("a bound queue action lost its facts: %v", bound)
	}
	if _, ok := bound["warning"]; ok {
		t.Fatalf("a bound queue action warns: %v", bound)
	}
	if _, ok := bound["prow_reporting_error"]; ok {
		t.Fatalf("a bound queue action carries a Prow error: %v", bound)
	}

	unbound := prQueueResponse(github.PRAutoMergeQueueResult{HeadSHA: head, ReportingError: refused}, "lgtm")
	if unbound["status"] != "queued" {
		t.Fatalf("an unbound Prow status is not a lost approval, status = %v", unbound["status"])
	}
	if unbound["prow_reporting_error"] != refused {
		t.Fatalf("the Prow reporting error is dropped: %v", unbound)
	}
	warning, _ := unbound["warning"].(string)
	if !strings.Contains(warning, refused) {
		t.Fatalf("the warning does not name the failure: %q", warning)
	}
	if !strings.Contains(warning, "OWNERS") {
		t.Fatalf("the warning does not name the step a person still owes: %q", warning)
	}
}

// TestQueuePRAutoMergeHandlerReportsProwBinding exercises the handler wiring,
// not just the response helper: POST /queue-automerge against a GitHub API
// whose `prow/lgtm` commit status write is refused (403, the App without
// Commit statuses write) must answer "queued" while carrying
// prow_reporting_error and the warning, and the audit line must record
// prow_lgtm=unbound. A bound write answers clean and audits no prow_lgtm
// pair, so the unbound branch is provably the handler's, not the client's.
func TestQueuePRAutoMergeHandlerReportsProwBinding(t *testing.T) {
	for _, tc := range []struct {
		name          string
		statusesFail  bool
		wantProwError bool
	}{
		{"bound prow status", false, false},
		{"unbound prow status", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The handler fetches the PR twice (author, sentinel labels);
			// bypass the shared PR-detail cache like the role-gate test.
			t.Setenv(config.GitHubPRDetailTTLEnv, "0")
			var labelAdded, reviewCreated, warningCommented bool
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
					json.NewEncoder(w).Encode(map[string]any{
						"number": 7,
						"user":   map[string]string{"login": "bob"},
						"head":   map[string]string{"sha": "head7"},
					})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
					// No reviews: the open change-request gate (#20067) passes.
					json.NewEncoder(w).Encode([]any{})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/labels/approved":
					json.NewEncoder(w).Encode(map[string]string{"name": "approved"})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/labels/"+github.AutoMergeQueuedLabel:
					http.NotFound(w, r)
				case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/labels":
					w.WriteHeader(http.StatusCreated)
					json.NewEncoder(w).Encode(map[string]any{"name": github.AutoMergeQueuedLabel})
				case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/labels":
					labelAdded = true
					json.NewEncoder(w).Encode([]map[string]any{{"name": github.AutoMergeQueuedLabel}, {"name": "approved"}})
				case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
					reviewCreated = true
					w.WriteHeader(http.StatusCreated)
					json.NewEncoder(w).Encode(map[string]any{"id": 1, "state": "APPROVED"})
				case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/statuses/head7":
					if tc.statusesFail {
						// The App installation lacks Commit statuses write:
						// the binding fails, the label and review stand.
						http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
						return
					}
					w.WriteHeader(http.StatusCreated)
					json.NewEncoder(w).Encode(map[string]any{"id": 1})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/7/comments":
					// No marker comment yet, so the unbound warning posts.
					json.NewEncoder(w).Encode([]any{})
				case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
					warningCommented = true
					w.WriteHeader(http.StatusCreated)
					json.NewEncoder(w).Encode(map[string]any{"id": 2})
				default:
					t.Errorf("unexpected GitHub API call: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer api.Close()

			s := NewServer(0, slog.Default())
			s.deps = &Dependencies{
				GHClient: github.NewClient("token", "acme", []string{"widget"}, slog.Default(), api.URL),
				Config:   &config.Config{Project: config.ProjectConfig{Org: "acme", Repos: []string{"widget"}}, Dashboard: config.DashboardConfig{AuthorizedUsers: []string{"alice:owner"}}},
			}
			req := httptest.NewRequest(http.MethodPost, "/api/prs/acme/widget/7/queue-automerge", nil)
			req.Header.Set("X-Hive-Role", config.RoleOwner)
			req.Header.Set(ownerRoleVerifiedHeader, "true")
			req.Header.Set("X-Hive-User", "alice")
			req.SetPathValue("owner", "acme")
			req.SetPathValue("repo", "widget")
			req.SetPathValue("number", "7")
			rr := httptest.NewRecorder()
			s.handleQueuePRAutoMerge(rr, req)

			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d body %s, want 200: the queue stands even when Prow's binding did not", rr.Code, rr.Body.String())
			}
			if !labelAdded || !reviewCreated {
				t.Fatalf("labelAdded=%v reviewCreated=%v, want both true", labelAdded, reviewCreated)
			}
			var out map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
				t.Fatalf("decoding response %q: %v", rr.Body.String(), err)
			}
			if out["status"] != "queued" || out["repo"] != "acme/widget" || out["number"] != float64(7) {
				t.Fatalf("response lost its queue facts: %v", out)
			}
			entries := s.audit.Recent(1)
			if len(entries) != 1 || entries[0].Action != "queue-pr-automerge" {
				t.Fatalf("audit entry = %#v, want queue-pr-automerge", entries)
			}
			detail := entries[0].Detail
			if !strings.Contains(detail, "pr="+strconv.Itoa(7)) || !strings.Contains(detail, "author=bob") {
				t.Fatalf("audit detail %q lost the PR facts", detail)
			}
			prowErr, _ := out["prow_reporting_error"].(string)
			warning, _ := out["warning"].(string)
			if tc.wantProwError {
				if prowErr == "" {
					t.Fatalf("response dropped the Prow reporting error: %v", out)
				}
				if !strings.Contains(warning, prowErr) || !strings.Contains(warning, "OWNERS") {
					t.Fatalf("warning %q does not name the failure and the step a person still owes", warning)
				}
				if !strings.Contains(detail, "prow_lgtm="+queueProwBindingUnbound) {
					t.Fatalf("audit detail %q does not record prow_lgtm=%s", detail, queueProwBindingUnbound)
				}
				if !warningCommented {
					t.Fatalf("the unbound Prow binding posted no warning comment on the PR")
				}
				return
			}
			if prowErr != "" || warning != "" {
				t.Fatalf("a bound queue action warns: prow_reporting_error=%q warning=%q", prowErr, warning)
			}
			if strings.Contains(detail, "prow_lgtm=") {
				t.Fatalf("a bound queue action audits a Prow binding state: %q", detail)
			}
			if warningCommented {
				t.Fatalf("a bound queue action posted a warning comment")
			}
		})
	}
}

// TestQueueResponseNamesTheNextMergeTrain (hivecommons/hive#27720): on a
// base the hive lands with merge trains, the queue approval's answer says
// the approval is recorded and the pull request lands with the next merge
// train — Tide is kept off it, so nothing in the answer may read as a
// Prow queue.
func TestQueueResponseNamesTheNextMergeTrain(t *testing.T) {
	const head = "8a03bf2ac0c53b9346e4d69ed10d2f1dfc517c43"
	out := prQueueResponse(github.PRAutoMergeQueueResult{HeadSHA: head, ReviewSubmitted: true, TrainQueued: true}, "lgtm")
	if out["status"] != "queued" {
		t.Fatalf("a train queue action reports %v", out["status"])
	}
	answer, _ := out["answer"].(string)
	if answer != "approved, lands with the next merge train" {
		t.Fatalf("answer = %q, want the merge train wording", answer)
	}
	if out["tide_hold_label"] != github.TrainPRTideHoldLabel {
		t.Fatalf("tide hold label = %v, want %s", out["tide_hold_label"], github.TrainPRTideHoldLabel)
	}
	if _, ok := out["warning"]; ok {
		t.Fatalf("a train queue action warns: %v", out)
	}
}
