package automerge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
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
	mu          sync.Mutex
	reviews     []map[string]any
	dismissals  []string
	dismissAuth []string // Authorization header of each dismissal
	reviewReads int
	updatedAt   string // the PR's updated_at in the open-PR list ("" omits it)
	// refuseDismiss answers every dismissal with GitHub's 403 for a
	// protected branch that restricts who may dismiss reviews.
	refuseDismiss   bool
	dismissAttempts int
}

func (a *clearReviewsAPI) counts() (dismissals, reads int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.dismissals), a.reviewReads
}

func (a *clearReviewsAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls":
			updated := ""
			if a.updatedAt != "" {
				updated = `"updated_at":"` + a.updatedAt + `",`
			}
			_, _ = io.WriteString(w, `[{"number":7,"state":"open",`+updated+`"head":{"sha":"`+clearHeadNow+`"},"user":{"login":"outside-contributor","type":"User"}}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
			a.reviewReads++
			_ = json.NewEncoder(w).Encode(a.reviews)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/7/reviews/") && strings.HasSuffix(r.URL.Path, "/dismissals"):
			a.dismissAttempts++
			if a.refuseDismiss {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"message":"You do not have permission to dismiss this review."}`)
				return
			}
			var body struct {
				Message string `json:"message"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/pulls/7/reviews/"), "/dismissals")
			a.dismissals = append(a.dismissals, id+"|"+body.Message)
			a.dismissAuth = append(a.dismissAuth, r.Header.Get("Authorization"))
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
	return clearEngineWithIdentity(t, api, optIn, false, opts)
}

const (
	clearReviewerLogin = "example-reviewer[bot]"
	clearReviewerToken = "reviewer-token"
)

// clearEngineWithIdentity is clearEngineWith with the opt-in reviewer App
// identity (#20562) installed on the transport when withReviewer is set: the
// relay then posts its change requests as clearReviewerLogin.
func clearEngineWithIdentity(t *testing.T, api *clearReviewsAPI, optIn, withReviewer bool, opts Options) (*Engine, *clearAuditTransport) {
	t.Helper()
	srv := api.server(t)
	t.Cleanup(srv.Close)
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, srv.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	if withReviewer {
		reviewer := gh.NewClient(nil).WithAuthToken(clearReviewerToken)
		base, err := url.Parse(srv.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		reviewer.BaseURL = base
		client.SetReviewerIdentity(reviewer, clearReviewerLogin)
	}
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
	if _, err := engine.clearPRChangeRequestsApprovedByTrustedHuman(ctx, "acme", "widget", 7, head); err != nil {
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
	if len(api.dismissals) != 1 || !strings.HasPrefix(api.dismissals[0], "21|") || !strings.Contains(api.dismissals[0], "`maintainer`") {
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

func reviewerChangeRequest() map[string]any {
	return map[string]any{"id": 31, "state": "CHANGES_REQUESTED", "commit_id": clearHeadOld,
		"submitted_at": "2026-11-01T10:00:00Z", "user": map[string]string{"login": clearReviewerLogin, "type": "Bot"}}
}

// With the reviewer App identity installed the relay's change request is the
// reviewer's (hivecommons/hive#20137 with #20562): a trusted approval of the
// head dismisses it, through the reviewer's own client, and the review-state
// gate no longer holds.
func TestTrustedApprovalDismissesReviewerChangeRequest(t *testing.T) {
	api := &clearReviewsAPI{reviews: []map[string]any{reviewerChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine, transport := clearEngineWithIdentity(t, api, true, true, Options{})

	if clearThenCheck(t, engine, clearHeadNow) {
		t.Fatal("blocked, want the trusted approval to clear the reviewer's change request")
	}
	if len(api.dismissals) != 1 || !strings.HasPrefix(api.dismissals[0], "31|") {
		t.Fatalf("dismissals = %v, want review 31 dismissed", api.dismissals)
	}
	if got := api.dismissAuth[0]; !strings.Contains(got, clearReviewerToken) {
		t.Fatalf("dismissal Authorization = %q, want the reviewer App's token", got)
	}
	want := "acme/widget#7|31|" + clearHeadNow + "|maintainer"
	if len(transport.audited) != 1 || transport.audited[0] != want {
		t.Fatalf("audited = %v, want [%s]", transport.audited, want)
	}
}

// An author-App change request raised before the reviewer identity was
// installed is still the hive's own and is dismissed through the author App.
func TestTrustedApprovalDismissesAuthorChangeRequestWithReviewerInstalled(t *testing.T) {
	api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine, _ := clearEngineWithIdentity(t, api, true, true, Options{})
	if clearThenCheck(t, engine, clearHeadNow) {
		t.Fatal("blocked, want the author App's change request cleared")
	}
	if len(api.dismissals) != 1 || !strings.HasPrefix(api.dismissals[0], "21|") {
		t.Fatalf("dismissals = %v, want review 21 dismissed", api.dismissals)
	}
	if got := api.dismissAuth[0]; strings.Contains(got, clearReviewerToken) {
		t.Fatalf("dismissal Authorization = %q, want the author App's token", got)
	}
}

// Without a reviewer identity installed, a bot that merely shares the
// reviewer's name is a stranger: its change request is never dismissed.
func TestTrustedApprovalLeavesUnknownBotChangeRequest(t *testing.T) {
	api := &clearReviewsAPI{reviews: []map[string]any{reviewerChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine, _ := clearEngineWithIdentity(t, api, true, false, Options{})
	if !clearThenCheck(t, engine, clearHeadNow) {
		t.Fatal("not blocked, want the unknown bot's change request to hold")
	}
	if len(api.dismissals) != 0 {
		t.Fatalf("dismissals = %v, want none", api.dismissals)
	}
}

// A PR whose updated_at has not moved since a read that left nothing to do
// is not read again within changeRequestClearRecheck; a moved updated_at, or
// the recheck bound passing, reads it again.
func TestRequestChangesClearSkipsUnchangedPR(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest()}, updatedAt: "2026-11-30T11:00:00Z"}
	engine, _ := clearEngineWith(t, api, true, Options{Now: func() time.Time { return now }})
	ctx := context.Background()

	engine.clearTrustedApprovedChangeRequests(ctx, nil)
	engine.clearTrustedApprovedChangeRequests(ctx, nil)
	if _, reads := api.counts(); reads != 1 {
		t.Fatalf("review reads = %d after two passes on an unchanged PR, want 1", reads)
	}

	// A trusted approval lands: GitHub moves updated_at, and the next pass
	// reads the PR and dismisses.
	api.mu.Lock()
	api.reviews = append(api.reviews, humanApproval("maintainer", clearHeadNow, "2026-11-30T11:30:00Z"))
	api.updatedAt = "2026-11-30T11:30:00Z"
	api.mu.Unlock()
	engine.clearTrustedApprovedChangeRequests(ctx, nil)
	if dismissals, reads := api.counts(); reads != 2 || dismissals != 1 {
		t.Fatalf("reads = %d dismissals = %d after updated_at moved, want 2 and 1", reads, dismissals)
	}

	// Unchanged again, but the recheck bound has passed.
	engine.clearTrustedApprovedChangeRequests(ctx, nil)
	if _, reads := api.counts(); reads != 2 {
		t.Fatalf("review reads = %d, want the unchanged PR skipped", reads)
	}
	now = now.Add(changeRequestClearRecheck)
	engine.clearTrustedApprovedChangeRequests(ctx, nil)
	if _, reads := api.counts(); reads != 3 {
		t.Fatalf("review reads = %d after the recheck bound, want 3", reads)
	}
}

// With every lane off (no ACMM self-merge, no trusted-author or contributor
// lane), StartSelfAuthoredAutoMergeSweep still runs the request-changes
// clear when review_event is wired, and the loop stops on cancel.
func TestStartSweepRunsRequestChangesClearWithLanesOff(t *testing.T) {
	api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine, _ := clearEngineWith(t, api, true, Options{})
	if engine.currentTrustedAuthorPolicy().Enabled || engine.currentContributorLanePolicy().Enabled {
		t.Fatal("a lane is on, want every lane off for this test")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := engine.StartSelfAuthoredAutoMergeSweep(ctx, 1, false, nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if dismissals, _ := api.counts(); dismissals == 1 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("no dismissal: the clear did not run with the lanes off")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("clear loop did not stop after cancel")
	}
}

// Without review_event wired the sweep does not start at all with the lanes
// off: done is closed at once and nothing is read.
func TestStartSweepStaysOffWithoutRequestChanges(t *testing.T) {
	api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine, _ := clearEngineWith(t, api, false, Options{})
	done := engine.StartSelfAuthoredAutoMergeSweep(context.Background(), 1, false, nil)
	select {
	case <-done:
	default:
		t.Fatal("done not closed, want the sweep not started")
	}
	if dismissals, reads := api.counts(); dismissals != 0 || reads != 0 {
		t.Fatalf("dismissals = %d reads = %d, want none", dismissals, reads)
	}
}

// A dismissal GitHub refuses is not retried on every pass: the PR is read
// and the dismissal tried again only once it changes or the recheck bound
// passes.
func TestRequestChangesClearBacksOffRefusedDismissal(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-30T11:00:00Z")},
		updatedAt: "2026-11-30T11:00:00Z", refuseDismiss: true}
	engine, _ := clearEngineWith(t, api, true, Options{Now: func() time.Time { return now }})
	ctx := context.Background()
	attempts := func() (int, int) {
		api.mu.Lock()
		defer api.mu.Unlock()
		return api.dismissAttempts, api.reviewReads
	}
	engine.clearTrustedApprovedChangeRequests(ctx, nil)
	engine.clearTrustedApprovedChangeRequests(ctx, nil)
	if tries, reads := attempts(); tries != 1 || reads != 1 {
		t.Fatalf("attempts = %d reads = %d after two passes, want 1 and 1", tries, reads)
	}
	now = now.Add(changeRequestClearRecheck)
	engine.clearTrustedApprovedChangeRequests(ctx, nil)
	if tries, reads := attempts(); tries != 2 || reads != 2 {
		t.Fatalf("attempts = %d reads = %d after the recheck bound, want 2 and 2", tries, reads)
	}
}

// rawMentionPattern matches a live GitHub @mention: an @ at the start or
// after whitespace, followed by a login character.
var rawMentionPattern = regexp.MustCompile(`(^|\s)@[A-Za-z0-9-]`)

// The sweep's dismissal message names the approver in backticks, never as a
// raw @mention: a raw one pings a real account every time the clear runs
// (hivecommons/hive#20776).
func TestTrustedApprovalDismissalMessageHasNoRawMention(t *testing.T) {
	api := &clearReviewsAPI{reviews: []map[string]any{appChangeRequest(), humanApproval("maintainer", clearHeadNow, "2026-11-02T10:00:00Z")}}
	engine, _ := clearEngineWith(t, api, true, Options{})
	if clearThenCheck(t, engine, clearHeadNow) {
		t.Fatal("blocked, want the trusted approval to clear the App's change request")
	}
	if len(api.dismissals) != 1 {
		t.Fatalf("dismissals = %v, want exactly one", api.dismissals)
	}
	_, msg, _ := strings.Cut(api.dismissals[0], "|")
	if rawMentionPattern.MatchString(msg) {
		t.Errorf("dismissal message %q contains a raw @mention", msg)
	}
	if !strings.Contains(msg, "`maintainer`") {
		t.Errorf("dismissal message %q does not name the approver in backticks", msg)
	}
}
