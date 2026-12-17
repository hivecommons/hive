package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/inbox"
)

// completeIssuePath is the GitHub API path of the issue the complete tests
// link (myorg/repo1#50, a repo the test hive knows).
const completeIssuePath = "/repos/myorg/repo1/issues/50"

// completeGHServer serves the issue the complete API verifies: 200 with the
// issue JSON, or 404 when gone tells the mock to hide it.
func completeGHServer(t *testing.T, issueExists bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == completeIssuePath && issueExists {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"number":50,"title":"RFC: outrigger search exclusions","state":"open","html_url":"https://github.com/myorg/repo1/issues/50"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

// newCompleteServer wires an Inbox service with the plaud rec-1 item and a
// GitHub client on the mock server.
func newCompleteServer(t *testing.T, issueExists bool, withGH bool) (*Server, *Dependencies, *httptest.Server) {
	t.Helper()
	gh := completeGHServer(t, issueExists)
	s, deps := apiServer(t)
	deps.Inbox = newInboxTestService(t, config.InboxConfig{})
	if withGH {
		logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
		deps.GHClient = ghpkg.NewClientForTest(gh.URL, "myorg", []string{"repo1"}, logger)
	}
	return s, deps, gh
}

func completeBody(url string, children ...string) map[string]any {
	body := map[string]any{"source": "plaud", "item_id": "rec-1", "url": url}
	if len(children) > 0 {
		body["children"] = children
	}
	return body
}

func TestInboxCompleteLink(t *testing.T) {
	s, _, gh := newCompleteServer(t, true, true)
	defer gh.Close()

	// Read-only viewers may not write (same admission as route/dismiss).
	if rec := doPostNoOwner(s, "/api/inbox/complete", completeBody("https://github.com/myorg/repo1/issues/50")); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner complete = %d, want 403", rec.Code)
	}
	for name, body := range map[string]map[string]any{
		"missing url":     {"source": "plaud", "item_id": "rec-1"},
		"missing item":    {"source": "plaud", "url": "https://github.com/myorg/repo1/issues/50"},
		"not a url":       completeBody("issue fifty"),
		"not an issue":    completeBody("https://github.com/myorg/repo1/pull/50"),
		"unknown repo":    completeBody("https://github.com/other/repo/issues/50"),
		"unknown item id": {"source": "plaud", "item_id": "nope", "url": "https://github.com/myorg/repo1/issues/50"},
	} {
		if rec := doPost(s, "/api/inbox/complete", body); rec.Code != http.StatusBadRequest && !(name == "unknown item id" && rec.Code == http.StatusNotFound) {
			t.Fatalf("%s = %d: %s", name, rec.Code, rec.Body.String())
		}
	}
	if rec := doPost(s, "/api/inbox/complete", completeBody("https://github.com/myorg/repo1/issues/50", "https://github.com/myorg/repo1/not-an-issue")); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad child = %d, want 400", rec.Code)
	}

	// First call links: filed route with the issue and children, processed.
	rec := doPost(s, "/api/inbox/complete", completeBody("https://github.com/myorg/repo1/issues/50", "https://github.com/myorg/repo1/issues/51"))
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d: %s", rec.Code, rec.Body.String())
	}
	var resp InboxCompleteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if !resp.Linked || resp.State.Status != inbox.StatusFiled || resp.State.URL != "https://github.com/myorg/repo1/issues/50" {
		t.Fatalf("response = %+v", resp)
	}
	list := decodeInboxList(t, doGetInbox(s, "/api/inbox").Body.Bytes())
	it := list.Items[0]
	if !it.Processed || list.Unprocessed != 0 {
		t.Fatalf("item not processed: %+v (unprocessed %d)", it, list.Unprocessed)
	}
	rt := it.Routes[inbox.DestSpekRFC]
	if rt == nil || rt.Status != inbox.StatusFiled || rt.URL != "https://github.com/myorg/repo1/issues/50" || len(rt.Children) != 1 {
		t.Fatalf("route = %+v", rt)
	}
	if len(it.ShareHistory) != 1 || it.ShareHistory[0].Ref == nil || it.ShareHistory[0].Ref.URL != "https://github.com/myorg/repo1/issues/50" {
		t.Fatalf("share history = %+v", it.ShareHistory)
	}

	// Repeating the same call is idempotent: no new history entry.
	rec = doPost(s, "/api/inbox/complete", completeBody("https://github.com/myorg/repo1/issues/50"))
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if resp.Linked {
		t.Fatalf("repeat linked again: %+v", resp)
	}
	list = decodeInboxList(t, doGetInbox(s, "/api/inbox").Body.Bytes())
	if len(list.Items[0].ShareHistory) != 1 {
		t.Fatalf("history after repeat = %+v", list.Items[0].ShareHistory)
	}

}

// A URL that names no real issue is rejected, and so is a hive without a
// GitHub client to verify it.
func TestInboxCompleteLinkValidatesIssue(t *testing.T) {
	s, _, gh := newCompleteServer(t, false, true)
	defer gh.Close()
	if rec := doPost(s, "/api/inbox/complete", completeBody("https://github.com/myorg/repo1/issues/50")); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "does not exist") {
		t.Fatalf("missing issue = %d: %s", rec.Code, rec.Body.String())
	}

	s2, _, gh2 := newCompleteServer(t, true, false)
	defer gh2.Close()
	if rec := doPost(s2, "/api/inbox/complete", completeBody("https://github.com/myorg/repo1/issues/50")); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no gh client = %d, want 503", rec.Code)
	}
}

// An item completed another way (dismissed) can still be linked; the link
// clears the "knowledge only" mark and records where the item went.
func TestInboxCompleteLinkAfterDismiss(t *testing.T) {
	s, _, gh := newCompleteServer(t, true, true)
	defer gh.Close()
	if rec := doPost(s, "/api/inbox/dismiss", map[string]any{"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}}); rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doPost(s, "/api/inbox/complete", completeBody("https://github.com/myorg/repo1/issues/50")); rec.Code != http.StatusOK {
		t.Fatalf("complete = %d: %s", rec.Code, rec.Body.String())
	}
	list := decodeInboxList(t, doGetInbox(s, "/api/inbox").Body.Bytes())
	it := list.Items[0]
	if !it.Processed || it.Dismissed {
		t.Fatalf("item = %+v, want processed and not dismissed", it)
	}
	if rt := it.Routes[inbox.DestSpekRFC]; rt == nil || rt.URL != "https://github.com/myorg/repo1/issues/50" {
		t.Fatalf("route = %+v", rt)
	}
}

// awaitingSource lists one emailed item still awaiting the owner's approval.
type awaitingSource struct{}

func (awaitingSource) Type() string { return "email" }
func (awaitingSource) List(context.Context) ([]inbox.Item, error) {
	return []inbox.Item{{Source: "email", ID: "m1", Title: "Outside the allowlist", AwaitingApproval: true}}, nil
}
func (awaitingSource) Fetch(context.Context, inbox.Item) (inbox.Content, error) {
	return inbox.Content{}, nil
}

// A mailed-in item from outside the allowlist cannot be completed and linked
// until the owner approves it, like every other share.
func TestInboxCompleteLinkRefusesAwaitingApproval(t *testing.T) {
	s, _, gh := newCompleteServer(t, true, true)
	defer gh.Close()
	s.deps.Inbox = inbox.NewService(config.InboxConfig{Sources: []string{"email"}}, inbox.NewStore(filepath.Join(t.TempDir(), "inbox.json")), []inbox.Source{awaitingSource{}}, nil, nil)
	if rec := doPost(s, "/api/inbox/complete", map[string]any{"source": "email", "item_id": "m1", "url": "https://github.com/myorg/repo1/issues/50"}); rec.Code != http.StatusConflict {
		t.Fatalf("awaiting approval = %d: %s", rec.Code, rec.Body.String())
	}
}
