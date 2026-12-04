package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
)

// review_event: request_changes (hivecommons/hive#20137): a blocking verdict
// on an opted-in repo reaches GitHub as REQUEST_CHANGES pinned to the
// reviewed head, and the relay clears its own change request later.

const (
	requestChangesH1  = "1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa"
	requestChangesH2  = "2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb"
	requestChangesBot = "hive-app[bot]"
)

type requestChangesGitHub struct {
	mu         sync.Mutex
	author     string
	head       string
	ownPR      bool   // refuse every non-COMMENT review with GitHub's own-PR 422
	reviewList string // JSON array served for GET .../reviews
	events     []string
	commitIDs  []string
	bodies     []string
	dismissals []string // "<review id>|<message>"
	// dismissAuth is the Authorization header of each dismissal.
	dismissAuth []string
	// refuseInline refuses a review carrying inline comments with GitHub's
	// 422 for an anchor outside the diff.
	refuseInline bool
	url          string // the fake's base URL, set by server
}

func (g *requestChangesGitHub) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls/5/reviews":
			var body struct {
				Event    string            `json:"event"`
				CommitID string            `json:"commit_id"`
				Body     string            `json:"body"`
				Comments []json.RawMessage `json:"comments"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			g.events = append(g.events, body.Event)
			g.commitIDs = append(g.commitIDs, body.CommitID)
			g.bodies = append(g.bodies, body.Body)
			if g.refuseInline && len(body.Comments) > 0 {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Unprocessable Entity","errors":["Line could not be resolved"]}`)
				return
			}
			if g.ownPR && body.Event != "COMMENT" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Unprocessable Entity","errors":["Review Can not request changes on your own pull request"]}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":1,"html_url":"https://example.test/pr/5#review-1","commit_id":"`+g.head+`"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/5/reviews":
			list := g.reviewList
			if list == "" {
				list = "[]"
			}
			_, _ = io.WriteString(w, list)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/o/r/pulls/5/reviews/") && strings.HasSuffix(r.URL.Path, "/dismissals"):
			var body struct {
				Message string `json:"message"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/pulls/5/reviews/"), "/dismissals")
			g.dismissals = append(g.dismissals, id+"|"+body.Message)
			g.dismissAuth = append(g.dismissAuth, r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"id":`+id+`,"state":"DISMISSED"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/5":
			_, _ = io.WriteString(w, `{"number":5,"user":{"login":"`+g.author+`","type":"User"},"head":{"sha":"`+g.head+`"},"base":{"ref":"v5"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"not found"}`)
		}
	}))
}

// requestChangesRelay builds a relay client against g with isolated state
// files, opted in to request_changes when optIn is set.
func requestChangesRelay(t *testing.T, g *requestChangesGitHub, optIn bool) (*Client, string) {
	t.Helper()
	srv := g.server(t)
	t.Cleanup(srv.Close)
	g.url = srv.URL
	stateDir := t.TempDir()
	oldBacklog, oldLinks, oldReportDir, oldAudit := ReviewBacklogPath, ReviewLinksPath, review.DefaultReportDir, reviewVerdictAuditPath
	// The default audit path is shared across tests; an earlier entry naming
	// the reviewer as o/r#5's author would turn the verdict into a COMMENT.
	reviewVerdictAuditPath = filepath.Join(stateDir, "audit.jsonl")
	ReviewBacklogPath = filepath.Join(stateDir, reviewBacklogFile)
	ReviewLinksPath = filepath.Join(stateDir, ReviewLinksFile)
	review.DefaultReportDir = filepath.Join(stateDir, "reports")
	t.Cleanup(func() {
		ReviewBacklogPath, ReviewLinksPath, review.DefaultReportDir, reviewVerdictAuditPath = oldBacklog, oldLinks, oldReportDir, oldAudit
	})
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		{Repo: "o/r", Number: 5, HeadSHA: g.head, Perspective: review.PerspectiveCorrectness, Agent: "reviewer"},
	}})
	c := reviewTestClient(t, srv.URL)
	c.SetHiveIdentity(HiveIdentity{AIAuthor: "hive-bot"})
	c.appBotLogin = requestChangesBot
	if optIn {
		c.SetReviewRequestChanges(func(repo string) bool { return repo == "o/r" })
	}
	return c, withReviewDir(t)
}

func submitRequestChangesReview(t *testing.T, c *Client, dir string, req ReviewRequest) ReviewResponse {
	t.Helper()
	path, err := WriteReviewRequest(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessReviewRequestsOnce(context.Background())
	return readReviewResult(t, path)
}

// The acceptance test: with the setting on, a --comment request whose
// report says changes_requested on head H, on a PR by a person, reaches
// GitHub as REQUEST_CHANGES with commit_id H.
func TestReviewRequestChanges_BlockingVerdictOnContributorPR(t *testing.T) {
	for _, verdict := range []string{"changes_requested", "reject"} {
		t.Run(verdict, func(t *testing.T) {
			g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH1}
			c, dir := requestChangesRelay(t, g, true)
			resp := submitRequestChangesReview(t, c, dir, ReviewRequest{
				Repo: "o/r", Number: 5, Event: "comment", Body: "the parser drops the last line", Agent: "reviewer",
				Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", verdict, requestChangesH1),
			})
			if strings.Join(g.events, ",") != "REQUEST_CHANGES" {
				t.Fatalf("review events = %v, want one REQUEST_CHANGES", g.events)
			}
			if g.commitIDs[0] != requestChangesH1 {
				t.Errorf("commit_id = %q, want the reviewed head %s", g.commitIDs[0], requestChangesH1)
			}
			if !resp.OK || resp.State != "changes_requested" || strings.Contains(resp.Note, "downgraded") {
				t.Errorf("result = %+v, want ok, changes_requested, no downgrade note", resp)
			}
			if got := requestChangesPerspectivesFromBody(g.bodies[0]); strings.Join(got, ",") != "correctness" {
				t.Errorf("change request names perspectives %v, want [correctness]; body:\n%s", got, g.bodies[0])
			}
		})
	}
}

// With the setting absent the same request is a COMMENT with no commit_id:
// the default is today's behaviour.
func TestReviewRequestChanges_DefaultStaysComment(t *testing.T) {
	g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH1}
	c, dir := requestChangesRelay(t, g, false)
	submitRequestChangesReview(t, c, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: "comment", Body: "the parser drops the last line", Agent: "reviewer",
		Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", "changes_requested", requestChangesH1),
	})
	if strings.Join(g.events, ",") != "COMMENT" || g.commitIDs[0] != "" {
		t.Fatalf("events = %v commit_ids = %v, want one COMMENT with no commit_id", g.events, g.commitIDs)
	}
}

// A requires_human verdict, a decision request, an approve, and a blocking
// verdict on a stale head are COMMENT at every setting. An approve request
// on a person's PR is still downgraded to COMMENT with the setting on.
func TestReviewRequestChanges_NonBlockingVerdictsStayComment(t *testing.T) {
	for _, tc := range []struct {
		name, event, verdict, head, body string
	}{
		{name: "requires_human", event: "comment", verdict: "requires_human", head: requestChangesH1, body: "needs a maintainer"},
		{name: "decision requested", event: "comment", verdict: "changes_requested", head: requestChangesH1,
			body: reviewNeedsDecisionMarker + "\n<!-- hive-decision-question: ship the new flag? -->\nneeds a ruling"},
		{name: "approve comment", event: "comment", verdict: "approve", head: requestChangesH1, body: "looks right"},
		{name: "approve event on a person's PR", event: "approve", verdict: "approve", head: requestChangesH1},
		{name: "stale head", event: "comment", verdict: "changes_requested", head: requestChangesH2, body: "old finding"},
	} {
		for _, optIn := range []bool{false, true} {
			name := tc.name + "/default"
			if optIn {
				name = tc.name + "/request_changes"
			}
			t.Run(name, func(t *testing.T) {
				g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH1}
				c, dir := requestChangesRelay(t, g, optIn)
				submitRequestChangesReview(t, c, dir, ReviewRequest{
					Repo: "o/r", Number: 5, Event: tc.event, Body: tc.body, Agent: "reviewer",
					Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", tc.verdict, tc.head),
				})
				for _, ev := range g.events {
					if ev != "COMMENT" {
						t.Fatalf("review events = %v, want COMMENT only", g.events)
					}
				}
			})
		}
	}
}

// On the App's own PR GitHub refuses REQUEST_CHANGES with a 422 just as it
// refuses APPROVE; the existing fallback posts the text as a COMMENT.
func TestReviewRelay_OwnPRRequestChangesRefusedBecomesComment(t *testing.T) {
	g := &requestChangesGitHub{author: "hive-bot", head: requestChangesH1, ownPR: true}
	c, dir := requestChangesRelay(t, g, true)
	resp := submitRequestChangesReview(t, c, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: "comment", Body: "the parser drops the last line", Agent: "reviewer",
		Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", "changes_requested", requestChangesH1),
	})
	if strings.Join(g.events, ",") != "REQUEST_CHANGES,COMMENT" {
		t.Fatalf("review events = %v, want REQUEST_CHANGES refused then COMMENT", g.events)
	}
	if !resp.OK || resp.State != "commented" || !strings.Contains(resp.Note, "own pull request") {
		t.Fatalf("result = %+v, want ok, commented, with the own-PR note", resp)
	}
}

// appChangeRequestJSON is the App's CHANGES_REQUESTED review id on H1,
// carrying the marker for perspectives ("" for no marker).
func appChangeRequestJSON(id, perspectives string) string {
	body := "the parser drops the last line"
	if perspectives != "" {
		body += "\\n\\n" + requestChangesMarker(strings.Split(perspectives, ","))
	}
	return `{"id":` + id + `,"state":"CHANGES_REQUESTED","commit_id":"` + requestChangesH1 + `","body":"` + body + `","user":{"login":"` + requestChangesBot + `","type":"Bot"},"submitted_at":"2026-11-01T10:00:00Z"}`
}

// The App's standing CHANGES_REQUESTED review on H1, then an approve verdict
// on H2 (the current head): exactly one dismissal, naming H2. A person's
// change request and the App's COMMENT are left alone.
func TestReviewRequestChanges_LaterCleanVerdictDismissesOwnChangeRequest(t *testing.T) {
	g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH2, reviewList: `[
		` + appChangeRequestJSON("11", "correctness") + `,
		{"id":12,"state":"CHANGES_REQUESTED","commit_id":"` + requestChangesH1 + `","user":{"login":"maintainer","type":"User"},"submitted_at":"2026-11-01T11:00:00Z"},
		{"id":13,"state":"COMMENTED","commit_id":"` + requestChangesH1 + `","user":{"login":"` + requestChangesBot + `","type":"Bot"},"submitted_at":"2026-11-01T12:00:00Z"}
	]`}
	c, dir := requestChangesRelay(t, g, true)
	submitRequestChangesReview(t, c, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: "comment", Body: "the fix holds", Agent: "reviewer",
		Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", "approve", requestChangesH2),
	})
	if len(g.dismissals) != 1 {
		t.Fatalf("dismissals = %v, want exactly one", g.dismissals)
	}
	id, msg, _ := strings.Cut(g.dismissals[0], "|")
	if id != "11" {
		t.Errorf("dismissed review %s, want the App's change request 11", id)
	}
	if !strings.Contains(msg, shortSHA(requestChangesH2)) {
		t.Errorf("dismissal message %q does not name head %s", msg, requestChangesH2)
	}
}

func TestReviewRequestChanges_DismissalSummarizesEveryPerspective(t *testing.T) {
	g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH2,
		reviewList: `[` + appChangeRequestJSON("11", "correctness,security") + `]`}
	c, _ := requestChangesRelay(t, g, true)
	c.dismissOwnStaleChangeRequests(context.Background(), ReviewRequest{Repo: "o/r", Number: 5}, []review.PerspectiveReport{
		{Perspective: review.PerspectiveCorrectness, Verdict: review.VerdictApprove, HeadSHA: requestChangesH2},
		{Perspective: review.PerspectiveSecurity, Verdict: review.VerdictRequiresHuman, HeadSHA: requestChangesH2},
	})
	if len(g.dismissals) != 1 {
		t.Fatalf("dismissals = %v, want one", g.dismissals)
	}
	msg := g.dismissals[0]
	if !strings.Contains(msg, "correctness: approve") || !strings.Contains(msg, "security: requires_human") {
		t.Errorf("dismissal = %q, want both perspective verdicts", msg)
	}
}

// One perspective's approve never clears another perspective's change
// request: a security block on H1 stands after a correctness approve on H2,
// as does a block raised by both until both re-judge, and a change request
// with no marker is left to a trusted person's approval.
func TestReviewRequestChanges_OtherPerspectiveCannotClear(t *testing.T) {
	for _, tc := range []struct{ name, raisedBy string }{
		{name: "raised by security", raisedBy: "security"},
		{name: "raised by correctness and security", raisedBy: "correctness,security"},
		{name: "no marker", raisedBy: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH2,
				reviewList: `[` + appChangeRequestJSON("11", tc.raisedBy) + `]`}
			c, dir := requestChangesRelay(t, g, true)
			submitRequestChangesReview(t, c, dir, ReviewRequest{
				Repo: "o/r", Number: 5, Event: "comment", Body: "the fix holds", Agent: "reviewer",
				Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", "approve", requestChangesH2),
			})
			if len(g.dismissals) != 0 {
				t.Fatalf("dismissals = %v, want none: correctness alone did not re-judge %q", g.dismissals, tc.raisedBy)
			}
		})
	}
}

func TestRequestChangesMarkerRoundTrip(t *testing.T) {
	reports := []review.PerspectiveReport{
		{Perspective: review.PerspectiveSecurity, Verdict: review.VerdictReject},
		{Perspective: review.PerspectiveCorrectness, Verdict: review.VerdictChangesRequested},
		{Perspective: review.PerspectiveStyle, Verdict: review.VerdictApprove},
	}
	raised := blockingPerspectives(reports)
	if strings.Join(raised, ",") != "correctness,security" {
		t.Fatalf("blocking perspectives = %v, want [correctness security]", raised)
	}
	body := "findings\n\n" + requestChangesMarker(raised) + "\n\n<sub>trailer</sub>"
	if got := requestChangesPerspectivesFromBody(body); strings.Join(got, ",") != "correctness,security" {
		t.Fatalf("parsed %v from %q", got, body)
	}
	if requestChangesPerspectivesFromBody("no marker here") != nil {
		t.Error("parsed perspectives from a body with no marker")
	}
	clearing := func(ps ...review.Perspective) []review.PerspectiveReport {
		var out []review.PerspectiveReport
		for _, p := range ps {
			out = append(out, review.PerspectiveReport{Perspective: p, Verdict: review.VerdictApprove})
		}
		return out
	}
	if clearsPerspectives(clearing(review.PerspectiveCorrectness), raised) {
		t.Error("correctness alone cleared a block correctness and security raised")
	}
	if !clearsPerspectives(clearing(review.PerspectiveCorrectness, review.PerspectiveSecurity), raised) {
		t.Error("both perspectives did not clear their own block")
	}
	if clearsPerspectives(clearing(review.PerspectiveCorrectness), nil) {
		t.Error("an unmarked change request was cleared")
	}
}

// Without the setting nothing is ever dismissed, and a blocking verdict
// never dismisses, even on the opted-in repo.
func TestReviewRequestChanges_NoDismissalWhenOffOrBlocking(t *testing.T) {
	list := `[` + appChangeRequestJSON("11", "correctness") + `]`
	for _, tc := range []struct {
		name    string
		optIn   bool
		verdict string
	}{
		{name: "setting off", optIn: false, verdict: "approve"},
		{name: "blocking verdict", optIn: true, verdict: "changes_requested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH2, reviewList: list}
			c, dir := requestChangesRelay(t, g, tc.optIn)
			submitRequestChangesReview(t, c, dir, ReviewRequest{
				Repo: "o/r", Number: 5, Event: "comment", Body: "another pass", Agent: "reviewer",
				Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", tc.verdict, requestChangesH2),
			})
			if len(g.dismissals) != 0 {
				t.Fatalf("dismissals = %v, want none", g.dismissals)
			}
		})
	}
}

func TestBlockingAndClearingVerdictHeads(t *testing.T) {
	report := func(v review.Verdict, head string) review.PerspectiveReport {
		return review.PerspectiveReport{Verdict: v, HeadSHA: head}
	}
	if got := blockingVerdictHead([]review.PerspectiveReport{report(review.VerdictApprove, requestChangesH1), report(review.VerdictReject, requestChangesH1[:7])}, ""); got != requestChangesH1 {
		t.Errorf("blocking head = %q, want %s (abbreviated heads agree)", got, requestChangesH1)
	}
	if got := blockingVerdictHead([]review.PerspectiveReport{report(review.VerdictChangesRequested, requestChangesH1), report(review.VerdictApprove, requestChangesH2)}, ""); got != "" {
		t.Errorf("blocking head = %q, want none when reports disagree on the head", got)
	}
	if got := blockingVerdictHead([]review.PerspectiveReport{report(review.VerdictChangesRequested, "")}, ""); got != "" {
		t.Errorf("blocking head = %q, want none without a head", got)
	}
	if got := clearingVerdictHead([]review.PerspectiveReport{report(review.VerdictIncomplete, requestChangesH1)}); got != "" {
		t.Errorf("clearing head = %q, want none for an incomplete verdict", got)
	}
	if got := clearingVerdictHead([]review.PerspectiveReport{report(review.VerdictRequiresHuman, requestChangesH1)}); got != requestChangesH1 {
		t.Errorf("clearing head = %q, want %s for requires_human", got, requestChangesH1)
	}
}

// changeRequestJSONBy is a CHANGES_REQUESTED review id on H1 by login,
// carrying the marker for perspectives.
func changeRequestJSONBy(id, login, perspectives string) string {
	body := "the parser drops the last line\\n\\n" + requestChangesMarker(strings.Split(perspectives, ","))
	return `{"id":` + id + `,"state":"CHANGES_REQUESTED","commit_id":"` + requestChangesH1 + `","body":"` + body + `","user":{"login":"` + login + `","type":"Bot"},"submitted_at":"2026-11-01T10:00:00Z"}`
}

// With the reviewer App identity installed (#20562) the relay's change
// request is the reviewer's: a later clearing verdict from the same
// perspective dismisses it through the reviewer client, and an author-App
// change request from before the identity was installed through the author
// App. A stranger bot's change request is left alone.
func TestReviewRequestChanges_ReviewerIdentityDismissesOwnChangeRequest(t *testing.T) {
	g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH2, reviewList: `[
		` + changeRequestJSONBy("11", testReviewerLogin, "correctness") + `,
		` + changeRequestJSONBy("14", requestChangesBot, "correctness") + `,
		` + changeRequestJSONBy("15", "someone-else[bot]", "correctness") + `
	]`}
	c, dir := requestChangesRelay(t, g, true)
	c.SetReviewerIdentity(reviewerGitHubClient(t, g.url), testReviewerLogin)
	submitRequestChangesReview(t, c, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: "comment", Body: "the fix holds", Agent: "reviewer",
		Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", "approve", requestChangesH2),
	})
	byID := map[string][]string{}
	for i, d := range g.dismissals {
		id, _, _ := strings.Cut(d, "|")
		byID[id] = append(byID[id], g.dismissAuth[i])
	}
	if len(byID["11"]) != 1 {
		t.Fatalf("dismissals = %v, want the reviewer's change request 11 dismissed exactly once, by the audited per-perspective path", g.dismissals)
	}
	for _, auth := range byID["11"] {
		if !strings.Contains(auth, testReviewerToken) {
			t.Errorf("review 11 dismissed with %q, want the reviewer App's token", auth)
		}
	}
	if len(byID["14"]) != 1 || strings.Contains(byID["14"][0], testReviewerToken) {
		t.Errorf("review 14 dismissals = %v, want one through the author App", byID["14"])
	}
	if len(byID["15"]) != 0 {
		t.Errorf("review 15 dismissed, want a stranger's change request left alone")
	}
}

// GitHub refusing an inline anchor resubmits the change request once with
// every comment folded into the body; that body still carries the
// perspectives marker, so a later clearing verdict can dismiss it.
func TestReviewRequestChanges_InlineAnchorRetryKeepsMarker(t *testing.T) {
	g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH1, refuseInline: true}
	c, dir := requestChangesRelay(t, g, true)
	resp := submitRequestChangesReview(t, c, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: "comment", Body: "the parser drops the last line", Agent: "reviewer",
		Report:   validVerdictJSONWithHead(t, "o/r", 5, "correctness", "changes_requested", requestChangesH1),
		Comments: []ReviewInlineComment{{Path: "parser.go", Line: 12, Body: "the last line is dropped here"}},
	})
	if !resp.OK {
		t.Fatalf("result = %+v, want ok", resp)
	}
	if strings.Join(g.events, ",") != "REQUEST_CHANGES,REQUEST_CHANGES" {
		t.Fatalf("review events = %v, want the change request refused then resubmitted", g.events)
	}
	retry := g.bodies[len(g.bodies)-1]
	if got := requestChangesPerspectivesFromBody(retry); strings.Join(got, ",") != "correctness" {
		t.Fatalf("resubmitted body marker = %v, want [correctness]; body:\n%s", got, retry)
	}
	if strings.Count(retry, requestChangesPerspectivesMarker) != 1 {
		t.Fatalf("resubmitted body carries %d markers, want 1", strings.Count(retry, requestChangesPerspectivesMarker))
	}
	if g.commitIDs[len(g.commitIDs)-1] != requestChangesH1 {
		t.Errorf("resubmitted commit_id = %q, want %s", g.commitIDs[len(g.commitIDs)-1], requestChangesH1)
	}
}

func TestWithRequestChangesMarker(t *testing.T) {
	if got := withRequestChangesMarker("body", nil); got != "body" {
		t.Errorf("no perspectives: %q, want the body unchanged", got)
	}
	once := withRequestChangesMarker("body\n", []string{"security"})
	if once != "body\n\n"+requestChangesMarker([]string{"security"}) {
		t.Errorf("marker appended = %q", once)
	}
	// A marker-shaped line in the agent's text never decides what clears
	// the change request: the relay's own marker, appended last, does.
	spoofed := withRequestChangesMarker("text\n"+requestChangesMarker([]string{"style"}), []string{"correctness", "security"})
	if got := requestChangesPerspectivesFromBody(spoofed); strings.Join(got, ",") != "correctness,security" {
		t.Errorf("perspectives read from a spoofed body = %v, want the relay's [correctness security]", got)
	}
}

// Only a verdict the relay would record lifts the COMMENT-only guard: a
// well-formed changes_requested report from an agent that is not a reviewer
// and was not dispatched, or one naming another PR, stays a COMMENT.
func TestReviewRequestChanges_UnauthorizedReportStaysComment(t *testing.T) {
	for _, tc := range []struct {
		name, agent string
		number      int
	}{
		{name: "non-reviewer agent", agent: "coder", number: 5},
		{name: "report names another PR", agent: "reviewer", number: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH1}
			c, dir := requestChangesRelay(t, g, true)
			c.reviewerAgent = func(agent string) bool { return agent == "reviewer" }
			submitRequestChangesReview(t, c, dir, ReviewRequest{
				Repo: "o/r", Number: 5, Event: "comment", Body: "the parser drops the last line", Agent: tc.agent,
				Report: validVerdictJSONWithHead(t, "o/r", tc.number, "correctness", "changes_requested", requestChangesH1),
			})
			for _, e := range g.events {
				if e == "REQUEST_CHANGES" {
					t.Fatalf("review events = %v, want no REQUEST_CHANGES from an unauthorized report", g.events)
				}
			}
		})
	}
}

// Two perspectives' change requests from the same identity: GitHub counts
// only the latest, so dismissing correctness's (the later one) would lift
// security's too. A correctness approve dismisses neither.
func TestReviewRequestChanges_SameLoginChangeRequestsClearTogether(t *testing.T) {
	security := strings.Replace(changeRequestJSONBy("11", requestChangesBot, "security"), "2026-11-01T10:00:00Z", "2026-11-01T09:00:00Z", 1)
	g := &requestChangesGitHub{author: "outside-contributor", head: requestChangesH2, reviewList: `[
		` + security + `,
		` + changeRequestJSONBy("12", requestChangesBot, "correctness") + `
	]`}
	c, dir := requestChangesRelay(t, g, true)
	submitRequestChangesReview(t, c, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: "comment", Body: "the fix holds", Agent: "reviewer",
		Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", "approve", requestChangesH2),
	})
	if len(g.dismissals) != 0 {
		t.Fatalf("dismissals = %v, want none while security's change request is not re-judged", g.dismissals)
	}
}
