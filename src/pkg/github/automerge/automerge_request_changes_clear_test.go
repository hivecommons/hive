package automerge

import (
	"context"
	"encoding/json"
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
// so the lanes stop holding on it.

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

func clearEngine(t *testing.T, api *clearReviewsAPI, optIn bool) *Engine {
	t.Helper()
	srv := api.server(t)
	t.Cleanup(srv.Close)
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, srv.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	opts := Options{MergerAuthorizer: func(login string) bool { return strings.EqualFold(login, "maintainer") }}
	if optIn {
		opts.ReviewRequestChanges = func(repo string) bool { return repo == "acme/widget" }
	}
	return New(client, opts)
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
	engine := clearEngine(t, api, true)

	blocked, err := engine.hasOutstandingChangesRequestedOnHead(context.Background(), "acme", "widget", 7, clearHeadNow)
	if err != nil || blocked {
		t.Fatalf("blocked=%v err=%v, want the trusted approval to clear the App's change request", blocked, err)
	}
	if len(api.dismissals) != 1 || !strings.HasPrefix(api.dismissals[0], "21|") || !strings.Contains(api.dismissals[0], "@maintainer") {
		t.Fatalf("dismissals = %v, want one of review 21 naming the approver", api.dismissals)
	}
	if blocked, err := engine.hasOutstandingChangesRequestedOnHead(context.Background(), "acme", "widget", 7, clearHeadNow); err != nil || blocked {
		t.Fatalf("second sweep blocked=%v err=%v, want still clear", blocked, err)
	}
	if len(api.dismissals) != 1 {
		t.Fatalf("dismissals = %v, want no second call", api.dismissals)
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
			blocked, err := engine.hasOutstandingChangesRequestedOnHead(context.Background(), "acme", "widget", 7, clearHeadNow)
			if err != nil || !blocked {
				t.Fatalf("blocked=%v err=%v, want the App's change request to hold", blocked, err)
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
	if blocked, err := engine.hasOutstandingChangesRequestedOnHead(context.Background(), "acme", "widget", 7, clearHeadNow); err != nil || !blocked {
		t.Fatalf("blocked=%v err=%v, want the person's change request to hold", blocked, err)
	}
	if len(api.dismissals) != 0 {
		t.Fatalf("dismissals = %v, want none", api.dismissals)
	}
}
