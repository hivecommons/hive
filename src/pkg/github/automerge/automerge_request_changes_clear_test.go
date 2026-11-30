package automerge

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

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// review_event: request_changes (hivecommons/hive#20137): a trusted person's
// approval of the current head dismisses the App's standing change request,
// so neither the lanes nor required-review branch protection hold on it.

const (
	clearHeadOld = "1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa"
	clearHeadNow = "2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb"
)

type clearReviewsAPI struct {
	mu         sync.Mutex
	reviews    []map[string]any
	dismissals []string
}

func (a *clearReviewsAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls":
			_, _ = io.WriteString(w, `[{"number":7,"state":"open","head":{"sha":"`+clearHeadNow+`"},"user":{"login":"outside-contributor","type":"User"}}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
			_ = json.NewEncoder(w).Encode(a.reviews)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/7/reviews/") && strings.HasSuffix(r.URL.Path, "/dismissals"):
			var body struct {
				Message string `json:"message"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/pulls/7/reviews/"), "/dismissals")
			a.dismissals = append(a.dismissals, id+"|"+body.Message)
			// GitHub now lists the review as dismissed.
			for _, rv := range a.reviews {
				if jsonID(rv["id"]) == id {
					rv["state"] = "DISMISSED"
				}
			}
			_, _ = io.WriteString(w, `{"id":`+id+`,"state":"DISMISSED"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func jsonID(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// clearAuditTransport records the audit hook calls the sweep makes.
type clearAuditTransport struct {
	*hgithub.Client
	mu      sync.Mutex
	audited []string // "<repo>#<number>|<review id>|<head>|<approver>"
}

func (t *clearAuditTransport) RecordPRReviewDismissedAudit(repo string, number int, reviewID int64, head, approver string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.audited = append(t.audited, fmt.Sprintf("%s#%d|%d|%s|%s", repo, number, reviewID, head, approver))
}

func clearEngineWith(t *testing.T, api *clearReviewsAPI, optIn bool, opts Options) (*Engine, *clearAuditTransport) {
	t.Helper()
	srv := api.server(t)
	t.Cleanup(srv.Close)
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, srv.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	transport := &clearAuditTransport{Client: client}
	opts.MergerAuthorizer = func(login string) bool { return strings.EqualFold(login, "maintainer") }
	if optIn {
		opts.ReviewRequestChanges = func(repo string) bool { return repo == "acme/widget" }
	}
	return New(transport, opts), transport
}

func clearEngine(t *testing.T, api *clearReviewsAPI, optIn bool) *Engine {
	t.Helper()
	engine, _ := clearEngineWith(t, api, optIn, Options{})
	return engine
}

// clearThenCheck runs the sweep's clear for PR 7 at head, then the lanes'
// read-only review-state predicate.
func clearThenCheck(t *testing.T, engine *Engine, head string) bool {
	t.Helper()
	ctx := context.Background()
	if err := engine.clearPRChangeRequestsApprovedByTrustedHuman(ctx, "acme", "widget", 7, head); err != nil {
		t.Fatalf("clear: %v", err)
	}
	blocked, err := engine.hasOutstandingChangesRequested(ctx, "acme", "widget", 7)
	if err != nil {
		t.Fatalf("review state: %v", err)
	}
	return blocked
}

func appChangeRequest() map[string]any {
	return map[string]any{"id": 21, "state": "CHANGES_REQUESTED", "commit_id": clearHeadOld,
		"submitted_at": "2026-11-01T10:00:00Z", "user": map[string]string{"login": testHiveAppBotLogin, "type": "Bot"}}
}

func humanApproval(login, head, at string) map[string]any {
	return map[string]any{"id": 22, "state": "APPROVED", "commit_id": head,
		"submitted_at": at, "user": map[string]string{"login": login, "type": "User"}}
}

// A trusted human's APPROVED on the current head, after the App's change
// request, dismisses it, and the review-state gate no longer holds. A second
// sweep sees the dismissal and makes no further call.
func TestTrustedApprovalDismissesAppChangeRequest(t *testing.T) {
	api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine, transport := clearEngineWith(t, api, true, Options{})

	if clearThenCheck(t, engine, clearHeadNow) {
		t.Fatal("blocked, want the trusted approval to clear the App's change request")
	}
	if len(api.dismissals) != 1 || !strings.HasPrefix(api.dismissals[0], "21|") || !strings.Contains(api.dismissals[0], "@maintainer") {
		t.Fatalf("dismissals = %v, want one of review 21 naming the approver", api.dismissals)
	}
	want := "acme/widget#7|21|" + clearHeadNow + "|maintainer"
	if len(transport.audited) != 1 || transport.audited[0] != want {
		t.Fatalf("audited = %v, want [%s]", transport.audited, want)
	}
	if clearThenCheck(t, engine, clearHeadNow) {
		t.Fatal("second sweep blocked, want still clear")
	}
	if len(api.dismissals) != 1 || len(transport.audited) != 1 {
		t.Fatalf("dismissals = %v audited = %v, want no second call", api.dismissals, transport.audited)
	}
}

// The sweep pass clears on an opted-in repo even where auto_merge is off,
// so no lane would ever evaluate the PR: a person still needs the App's
// block lifted to merge it under required-review branch protection.
func TestTrustedApprovalClearsWhenAutoMergeOff(t *testing.T) {
	api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine, transport := clearEngineWith(t, api, true, Options{RepoAutoMergeEnabled: func(string) bool { return false }})
	if engine.repoAutoMergeAllowed("acme/widget") {
		t.Fatal("auto-merge allowed, want the repo off for this test")
	}
	engine.clearTrustedApprovedChangeRequests(context.Background(), nil)
	if len(api.dismissals) != 1 || !strings.HasPrefix(api.dismissals[0], "21|") {
		t.Fatalf("dismissals = %v, want review 21 dismissed with auto_merge off", api.dismissals)
	}
	if len(transport.audited) != 1 {
		t.Fatalf("audited = %v, want one audit record", transport.audited)
	}
}

// The sweep pass leaves a repo that did not opt in alone: no PR list, no
// review read, no dismissal.
func TestSweepClearSkipsRepoNotOptedIn(t *testing.T) {
	api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine, transport := clearEngineWith(t, api, false, Options{})
	engine.clearTrustedApprovedChangeRequests(context.Background(), nil)
	if len(api.dismissals) != 0 || len(transport.audited) != 0 {
		t.Fatalf("dismissals = %v audited = %v, want none", api.dismissals, transport.audited)
	}
}

// Each of these leaves the App's change request standing.
func TestAppChangeRequestStandsWithoutTrustedApprovalOfHead(t *testing.T) {
	for _, tc := range []struct {
		name     string
		optIn    bool
		approval map[string]any
	}{
		{name: "setting off", optIn: false, approval: humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")},
		{name: "untrusted approver", optIn: true, approval: humanApproval("drive-by", clearHeadNow, "2026-11-02T10:00:00Z")},
		{name: "approval of an older head", optIn: true, approval: humanApproval("maintainer", clearHeadOld, "2026-11-02T10:00:00Z")},
		{name: "approval before the change request", optIn: true, approval: humanApproval("maintainer", clearHeadNow, "2026-11-01T09:00:00Z")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest(), tc.approval}}
			engine := clearEngine(t, api, tc.optIn)
			if !clearThenCheck(t, engine, clearHeadNow) {
				t.Fatal("not blocked, want the App's change request to hold")
			}
			if len(api.dismissals) != 0 {
				t.Fatalf("dismissals = %v, want none", api.dismissals)
			}
		})
	}
}

// A person's own change request is never dismissed by the hive, even when
// another trusted person approved the head.
func TestTrustedApprovalNeverDismissesHumanChangeRequest(t *testing.T) {
	human := map[string]any{"id": 23, "state": "CHANGES_REQUESTED", "commit_id": clearHeadNow,
		"submitted_at": "2026-11-01T10:00:00Z", "user": map[string]string{"login": "other-maintainer", "type": "User"}}
	api := &clearReviewsAPI{reviews: []map[string]any{human, humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine := clearEngine(t, api, true)
	if !clearThenCheck(t, engine, clearHeadNow) {
		t.Fatal("not blocked, want the person's change request to hold")
	}
	if len(api.dismissals) != 0 {
		t.Fatalf("dismissals = %v, want none", api.dismissals)
	}
}
