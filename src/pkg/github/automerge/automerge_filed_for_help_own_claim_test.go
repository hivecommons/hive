package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// ownClaimForge fronts srv with the two reads that tell a person's claim on
// acme/widget#42 from the hive's own label: the issue's comments
// (commentsStatus non-zero fails that read) and, when labeledBy is set, a
// timeline in which labeledBy applied hive/claimed-by-human.
func ownClaimForge(t *testing.T, srv, labeledBy string, comments []map[string]any, commentsStatus int) *httptest.Server {
	t.Helper()
	target, err := url.Parse(srv)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/42/comments":
			if commentsStatus != 0 {
				w.WriteHeader(commentsStatus)
				json.NewEncoder(w).Encode(map[string]string{"message": "comment read error"})
				return
			}
			if comments == nil {
				comments = []map[string]any{}
			}
			json.NewEncoder(w).Encode(comments)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/42/timeline" && labeledBy != "":
			json.NewEncoder(w).Encode([]map[string]any{{"event": "labeled", "label": map[string]string{"name": "hive/claimed-by-human"},
				"actor": map[string]string{"login": labeledBy}, "created_at": "2026-12-26T12:58:33Z"}})
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(front.Close)
	return front
}

// ownClaim is the ledger's claim on acme/widget#42 after a relay finished its
// task with acme/widget#7, the pull request the sweep is deciding.
func ownClaim() issueclaim.Claim {
	return issueclaim.Claim{Identity: "carol", ExpiresAt: time.Now().Add(time.Hour), Source: issueclaim.SourceLease,
		Kind: "contributor", PRRepo: "acme/widget", PRNumber: 7}
}

// sweepOwnClaim runs one self-authored sweep of acme/widget#7, whose agent
// filed #42 for help, with claim in the hive's claim ledger.
func sweepOwnClaim(t *testing.T, body string, issue linkedIssue, claim issueclaim.Claim, labeledBy string, comments []map[string]any, commentsStatus int) (reason string, merges int, err error) {
	t.Helper()
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges, permissions: map[string]string{"alice": "write"}})
	defer api.Close()
	issue.state, issue.body = "open", hgithub.FiledForHelpMarker("scanner")
	front, srv := newLinkedIssueFrontFor(t, api.URL, issue)
	defer srv.Close()
	front.setBody(body + "\n\n-- hive: agent=scanner")
	c := newAutoMergeSweepClient(ownClaimForge(t, srv.URL, labeledBy, comments, commentsStatus).URL)
	client := c.transport.(*hgithub.Client)
	client.SetIssueClaims(func() (bool, time.Duration) { return true, time.Hour })
	client.SetIssueClaimLedger(func(repo string, number int) (issueclaim.Claim, bool) {
		return claim, repo == "acme/widget" && number == 42 && claim.Identity != ""
	})
	_, reason, err = c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
	return reason, merges, err
}

// A relay that finishes an issue with a pull request keeps its claim, and the
// hive/claimed-by-human label, while that pull request is open. That claim is
// this pull request's own, not another taker, so it must not hold it.
func TestFiledForHelpClaimHeldForThisPRReleasesIt(t *testing.T) {
	for _, body := range []string{"Refs #42", "Closes #42"} {
		reason, merges, err := sweepOwnClaim(t, body, linkedIssue{labels: []string{"hive/claimed-by-human"}}, ownClaim(), testHiveAppBotLogin, nil, 0)
		if err != nil || reason != "" || merges != 1 {
			t.Fatalf("%s: reason=%q err=%v merges=%d; want the PR's own claim to release it", body, reason, err, merges)
		}
	}
}

// Every other claim still holds the pull request: a claim that is not proven
// to be this pull request's own counts as someone else's.
func TestFiledForHelpClaimNotThisPRsStillParks(t *testing.T) {
	with := func(change func(*issueclaim.Claim)) issueclaim.Claim {
		claim := ownClaim()
		change(&claim)
		return claim
	}
	human := []string{"hive/claimed-by-human"}
	for _, tc := range []struct {
		name      string
		claim     issueclaim.Claim
		issue     linkedIssue
		labeledBy string
		comments  []map[string]any
	}{
		{name: "no claim in the ledger", issue: linkedIssue{labels: human}},
		{name: "a relay still working", claim: with(func(c *issueclaim.Claim) { c.PRRepo, c.PRNumber = "", 0 }), issue: linkedIssue{labels: human}},
		{name: "held for another pull request", claim: with(func(c *issueclaim.Claim) { c.PRNumber = 8 }), issue: linkedIssue{labels: human}},
		{name: "held for the same number in another repository", claim: with(func(c *issueclaim.Claim) { c.PRRepo = "acme/other" }), issue: linkedIssue{labels: human}},
		{name: "no repository recorded", claim: with(func(c *issueclaim.Claim) { c.PRRepo = "" }), issue: linkedIssue{labels: human}},
		{name: "a person's ledger claim", claim: with(func(c *issueclaim.Claim) { c.Kind = "human" }), issue: linkedIssue{labels: human}},
		{name: "an expired claim", claim: with(func(c *issueclaim.Claim) { c.ExpiresAt = time.Now().Add(-time.Minute) }), issue: linkedIssue{labels: human}},
		{name: "a person applied the label by hand", claim: ownClaim(), issue: linkedIssue{labels: human}, labeledBy: "alice"},
		{name: "a person commented /claim", claim: ownClaim(), issue: linkedIssue{labels: human},
			comments: []map[string]any{{"user": map[string]string{"login": "alice"}, "author_association": "MEMBER", "body": "/claim", "created_at": "2026-12-26T14:00:00Z"}}},
		{name: "another lane's claim label too", claim: ownClaim(), issue: linkedIssue{labels: []string{"hive/claimed-by-human", "hive/claimed-by-guide"}}},
		{name: "another open pull request too", claim: ownClaim(), issue: linkedIssue{labels: human, crossPRs: []linkedIssueCrossPR{{number: 9, author: "bob"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, merges, err := sweepOwnClaim(t, "Refs #42", tc.issue, tc.claim, tc.labeledBy, tc.comments, 0)
			if err != nil || reason != "filed-for-help:acme/widget#42:scanner" || merges != 0 {
				t.Fatalf("reason=%q err=%v merges=%d; want the park", reason, err, merges)
			}
		})
	}
}

// When GitHub cannot say whether a person claimed the issue too, nothing
// merges on this pass.
func TestFiledForHelpOwnClaimUnreadableNeverMerges(t *testing.T) {
	reason, merges, err := sweepOwnClaim(t, "Refs #42", linkedIssue{labels: []string{"hive/claimed-by-human"}}, ownClaim(), testHiveAppBotLogin, nil, http.StatusInternalServerError)
	if err == nil || !strings.Contains(err.Error(), "acme/widget#42") || reason != linkedIssueReasonCheck || merges != 0 {
		t.Fatalf("reason=%q err=%v merges=%d; want %q, an error naming the issue and no merge", reason, err, merges, linkedIssueReasonCheck)
	}
}
