package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
)

func TestKickClaimsRespectNeedsHumanAndReleaseOnTick(t *testing.T) {
	var label atomic.Value
	label.Store("needs-human")
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"number":1,"labels":[{"name":%q}]}`, label.Load())
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)
	srv := dashboard.NewServer(0, logger)
	srv.RegisterAPI(&dashboard.Dependencies{Config: &config.Config{}, IssueClaims: ledger})
	t.Cleanup(srv.CloseContributeHub)

	recordAgentKickListings(srv, "o", "scanner", []string{"r#1"}, time.Time{}, logger)
	if _, listed := ledger.Listed("o/r", 1); !listed {
		t.Fatal("kick did not record listing")
	}
	recordAgentStart(ledger, "o", "scanner", "r", 1, "comment", logger)
	if _, ok := ledger.Lookup("o/r", 1); ok {
		t.Fatal("needs-human issue claimed on start")
	}
	label.Store("bug")
	recordAgentStart(ledger, "o", "scanner", "r", 1, "comment", logger)
	if c, ok := ledger.Lookup("o/r", 1); !ok || c.Kind != claims.KindAgent {
		t.Fatal("ordinary issue not claimed")
	}
	label.Store("needs-human")
	if n := ledger.ReleaseBlocked(); n != 1 {
		t.Fatalf("cleanup tick released %d claims, want 1", n)
	}
	if _, held := claimsInflightLookup(ledger, "o")(github.Issue{Repo: "r", Number: 1}); held {
		t.Fatal("released claim still reported In Flight")
	}
}

// hivecommons/hive#12994: a review-swarm fix kick listed the PR in the issue
// ledger, the author's next comment on its own PR was taken as an issue start
// signal, and the resulting agent claim staged the PR
// stage/030-pr-in-progress — an issue-only stage. Even when a PR number is
// listed, admission refuses the claim: no hook fires, no label is written.
func TestKickClaimsRefusePullRequests(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"number":12994,"labels":[{"name":"size/L"}],"pull_request":{"url":"https://api.github.example/repos/o/r/pulls/12994"}}`)
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	var claimed atomic.Int32
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{
		OnClaimed: func(claims.Claim, claims.Outcome) { claimed.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	ledger.MarkListed("o/r", 12994, "scanner")
	recordAgentStart(ledger, "o", "scanner", "r", 12994, github.AgentStartSignalComment, logger)
	if c, ok := ledger.Lookup("o/r", 12994); ok {
		t.Fatalf("pull request claimed as an issue on start: %+v", c)
	}
	if n := claimed.Load(); n != 0 {
		t.Fatalf("OnClaimed fired %d times for a pull request", n)
	}
	res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 12994, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent})
	if err != nil || res.Outcome != claims.OutcomeRefused || res.Reason != github.ClaimBlockReasonPullRequest {
		t.Fatalf("direct claim on a pull request = %+v, %v; want refused with %q", res, err, github.ClaimBlockReasonPullRequest)
	}
}

// hivecommons/hive#12999 (label Epic) and #13011 (parked, then gated by the
// maintainer) were claimed by the scanner on a kick listing. Admission now
// refuses an umbrella issue and a parked issue for every producer: the start
// signal records nothing, no hook fires, a direct claim is refused with the
// reason, and a live claim on one is released on the cleanup tick.
func TestKickClaimsRefuseEpicsAndParkedIssues(t *testing.T) {
	for _, tc := range []struct {
		label      string
		wantReason string
	}{
		{"Epic", github.ClaimBlockReasonNeverClaimPrefix + "Epic"},
		{"stage/045-needs-decision", github.ClaimBlockReasonParkedPrefix + "stage/045-needs-decision"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			var label atomic.Value
			label.Store(tc.label)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"number":12999,"labels":[{"name":%q},{"name":"help wanted"}]}`, label.Load())
			}))
			defer api.Close()
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
			var claimed atomic.Int32
			ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{
				OnClaimed: func(claims.Claim, claims.Outcome) { claimed.Add(1) },
			})
			if err != nil {
				t.Fatal(err)
			}
			installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

			ledger.MarkListed("o/r", 12999, "scanner")
			recordAgentStart(ledger, "o", "scanner", "r", 12999, github.AgentStartSignalClaim, logger)
			if c, ok := ledger.Lookup("o/r", 12999); ok {
				t.Fatalf("%s claimed on start: %+v", tc.label, c)
			}
			if n := claimed.Load(); n != 0 {
				t.Fatalf("OnClaimed fired %d times", n)
			}
			res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 12999, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent})
			if err != nil || res.Outcome != claims.OutcomeRefused || res.Reason != tc.wantReason {
				t.Fatalf("direct claim = %+v, %v; want refused with %q", res, err, tc.wantReason)
			}

			// A claim recorded before the label arrived is released on the tick.
			label.Store("bug")
			recordAgentStart(ledger, "o", "scanner", "r", 12999, github.AgentStartSignalClaim, logger)
			if _, ok := ledger.Lookup("o/r", 12999); !ok {
				t.Fatal("ordinary issue not claimed")
			}
			label.Store(tc.label)
			if n := ledger.ReleaseBlocked(); n != 1 {
				t.Fatalf("cleanup tick released %d claims, want 1", n)
			}
		})
	}
}

// hivecommons/hive#14799: #14766 was dispatched to a relay contributor six
// minutes after a person's PR fixing it opened, because admission read only
// the eval cycle's claim ledger. A fresh automated claim now asks the forge
// for an open PR linking the issue and is refused; a PR-backed start signal,
// a renewal and the release tick's recheck do not consult the listing, so
// the agent whose own PR links the issue keeps its claim.
func TestKickClaimsRefuseIssueWithOpenLinkedPR(t *testing.T) {
	var pullsCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/pulls":
			pullsCalls.Add(1)
			fmt.Fprint(w, `[{"number":14775,"state":"open","title":"fix","body":"Fixes #14766","html_url":"https://github.com/o/r/pull/14775","created_at":"2026-10-27T01:00:00Z","user":{"login":"clubanderson","type":"User"}}]`)
		case r.URL.Path == "/repos/o/r/issues/14766":
			fmt.Fprint(w, `{"number":14766,"labels":[{"name":"bug"}]}`)
		case r.URL.Path == "/repos/o/r/issues/14766/labels", r.URL.Path == "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 14766, Holder: "relay", HolderID: "c-relay", Kind: claims.KindContributor})
	if err != nil || res.Outcome != claims.OutcomeRefused || res.Reason != github.ClaimBlockReasonOpenPRPrefix+"14775" {
		t.Fatalf("fresh claim = %+v, %v; want refused by the open PR", res, err)
	}
	if pullsCalls.Load() != 1 {
		t.Fatalf("open-PR listings = %d, want 1", pullsCalls.Load())
	}

	// The PR author's own agent start signal carries PR evidence: admitted.
	res, err = ledger.Claim(claims.Request{Repo: "o/r", Issue: 14766, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent, PRStarted: true})
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("PR-backed claim = %+v, %v; want claimed", res, err)
	}
	// Renewal and the release tick recheck the held claim without listing.
	res, err = ledger.Claim(claims.Request{Repo: "o/r", Issue: 14766, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent})
	if err != nil || res.Outcome != claims.OutcomeRenewed {
		t.Fatalf("renewal = %+v, %v; want renewed", res, err)
	}
	if n := ledger.ReleaseBlocked(); n != 0 {
		t.Fatalf("release tick dropped %d claims, want 0: the holder's own PR is the open PR", n)
	}
	if _, ok := ledger.Lookup("o/r", 14766); !ok {
		t.Fatal("agent claim must survive")
	}
	if pullsCalls.Load() != 1 {
		t.Fatalf("open-PR listings = %d, want still 1 (renewal/tick never list)", pullsCalls.Load())
	}
}

// hivecommons/hive#22701: a relay's claim that lapsed during a GitHub outage
// is re-recorded under its live lease with Readmit. That re-record is a
// renewal, not a fresh dispatch, so the relay's own open PR does not refuse
// it, no open-PR listing is paid for, and no PR evidence is recorded.
func TestReadmitContributorClaimSkipsOpenPRDispatchGate(t *testing.T) {
	var pullsCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/pulls":
			pullsCalls.Add(1)
			fmt.Fprint(w, `[{"number":22705,"state":"open","title":"fix","body":"Fixes #22701","html_url":"https://github.com/o/r/pull/22705","created_at":"2026-12-09T01:00:00Z","user":{"login":"relay","type":"User"}}]`)
		case r.URL.Path == "/repos/o/r/issues/22701":
			fmt.Fprint(w, `{"number":22701,"labels":[{"name":"bug"}]}`)
		case r.URL.Path == "/repos/o/r/issues/22701/labels", r.URL.Path == "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 22701, Holder: "relay", HolderID: "c-relay", Kind: claims.KindContributor})
	if err != nil || res.Outcome != claims.OutcomeRefused || res.Reason != github.ClaimBlockReasonOpenPRPrefix+"22705" {
		t.Fatalf("fresh claim = %+v, %v; want refused by the open PR", res, err)
	}
	listed := pullsCalls.Load()

	res, err = ledger.Claim(claims.Request{Repo: "o/r", Issue: 22701, Holder: "relay", HolderID: "c-relay", Kind: claims.KindContributor, Readmit: true})
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("re-record under a live lease = %+v, %v; want claimed", res, err)
	}
	if pullsCalls.Load() != listed {
		t.Fatalf("open-PR listings = %d, want still %d (a re-record never lists)", pullsCalls.Load(), listed)
	}
	if c, ok := ledger.Lookup("o/r", 22701); !ok || c.Kind != claims.KindContributor || c.PRStarted {
		t.Fatalf("re-recorded claim = %+v, %v; want a contributor claim with no PR evidence", c, ok)
	}
}

// hivecommons/hive#17299: an issue an agent filed without --claim is filed
// for outside help, and the hub's own scanner dispatch of it back to that
// agent (#17243→#17250) is refused — not only the agent's relay `claim`
// request. Another agent still takes it.
func TestKickClaimsRefuseFilerOfFiledForHelpIssue(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/pulls" && r.Method == http.MethodPost:
			t.Error("refused request attempted to open a PR")
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/repos/o/r/issues/17243":
			body, _ := json.Marshal(map[string]any{
				"number": 17243, "state": "open", "labels": []map[string]string{{"name": "help wanted"}},
				"body": "someone take this\n\n" + github.FiledForHelpMarker("scanner"),
			})
			_, _ = w.Write(body)
		case r.URL.Path == "/repos/o/r/pulls", r.URL.Path == "/repos/o/r/issues/17243/labels", r.URL.Path == "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 17243, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent})
	if err != nil || res.Outcome != claims.OutcomeRefused || !strings.HasPrefix(res.Reason, github.ClaimBlockReasonFiledForHelpPrefix+"scanner") {
		t.Fatalf("filer's dispatch = %+v, %v; want refused with %q", res, err, github.ClaimBlockReasonFiledForHelpPrefix+"scanner")
	}
	ledger.MarkListed("o/r", 17243, "scanner")
	recordAgentStart(ledger, "o", "scanner", "r", 17243, github.AgentStartSignalClaim, logger)
	if c, ok := ledger.Lookup("o/r", 17243); ok {
		t.Fatalf("filer's start signal claimed its own filed-for-help issue: %+v", c)
	}

	client.SetAgentStartHook(func(agent, repo string, n int, signal string) {
		t.Errorf("refused PR request emitted %q for #%d", signal, n)
		recordAgentStart(ledger, "o", agent, repo, n, signal, logger)
	})
	dir := t.TempDir()
	path, err := github.WritePRRequest(dir, github.PRRequest{
		Agent: "scanner", Repo: "o/r", Head: "scanner/change", Base: "main",
		Title: "Fix the problem", Body: "Closes #17243", IssueN: []int{17243},
	})
	if err != nil {
		t.Fatal(err)
	}
	client.ProcessPRRequestDirOnce(context.Background(), dir, func(string, int) error { return nil }, time.Now)
	result, err := os.ReadFile(strings.TrimSuffix(path, ".json") + ".result.json")
	if err != nil {
		t.Fatal(err)
	}
	var response github.PRResponse
	if err := json.Unmarshal(result, &response); err != nil || response.OK || !strings.Contains(response.Error, res.Reason) {
		t.Fatalf("PR request = %s, %v; want the same refusal as the claim: %s", result, err, res.Reason)
	}
	if c, ok := ledger.Lookup("o/r", 17243); ok {
		t.Fatalf("refused PR request recorded a claim: %+v", c)
	}
	recordAgentStart(ledger, "o", "scanner", "r", 17243, github.AgentStartSignalPRRequest, logger)
	if c, ok := ledger.Lookup("o/r", 17243); ok {
		t.Fatalf("PR-backed admission recorded a claim for the filer: %+v", c)
	}

	res, err = ledger.Claim(claims.Request{Repo: "o/r", Issue: 17243, Holder: "reviewer", HolderID: "reviewer", Kind: claims.KindAgent})
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("another agent's claim = %+v, %v; want claimed", res, err)
	}
}

// hivecommons/hive#17299: an issue an agent files with --claim was never in
// a kick, so a plain `claim` start signal on it ledgers nothing and every
// ledger-only reader (dispatch admission Lookup, the PR-request gate, the
// claim listing) still sees it unclaimed. The filed-claim signal the create
// path raises is the issue's own listing: the ledger claim is recorded, the
// admission check still runs, and another agent's dispatch is refused.
func TestRecordAgentStartFiledClaimLedgersSelfFiledIssue(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/issues/17243":
			body, _ := json.Marshal(map[string]any{
				"number": 17243, "state": "open", "body": "stage 2 of my epic",
				"labels": []map[string]string{{"name": "hive/claimed-by-scanner"}},
			})
			_, _ = w.Write(body)
		case r.URL.Path == "/repos/o/r/pulls", r.URL.Path == "/repos/o/r/issues/17243/labels", r.URL.Path == "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	// The plain claim signal a `claim` request raises: no kick listed the
	// issue, so the ledger stays empty — the gap the filed-claim signal closes.
	recordAgentStart(ledger, "o", "scanner", "r", 17243, github.AgentStartSignalClaim, logger)
	if c, ok := ledger.Lookup("o/r", 17243); ok {
		t.Fatalf("plain claim signal on an unlisted issue recorded a claim: %+v", c)
	}

	recordAgentStart(ledger, "o", "scanner", "r", 17243, github.AgentStartSignalFiledClaim, logger)
	c, ok := ledger.Lookup("o/r", 17243)
	if !ok || c.Holder != "scanner" || c.Kind != claims.KindAgent || c.PRStarted {
		t.Fatalf("filed-claim signal did not ledger the self-filed issue to its filer: %+v, %v", c, ok)
	}
	if li, listed := ledger.Listed("o/r", 17243); listed {
		t.Fatalf("listing outlived the claim it became: %+v", li)
	}

	res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 17243, Holder: "reviewer", HolderID: "reviewer", Kind: claims.KindAgent})
	if err != nil || res.Outcome != claims.OutcomeHeld || res.Claim.Holder != "scanner" {
		t.Fatalf("another agent's dispatch of the self-filed issue = %+v, %v; want held by scanner", res, err)
	}
}

// hivecommons/hive#18898: a contributor's fresh claim on an issue an owner
// filed moments ago is refused with the owner-grace reason; the same issue
// after the window, or a hive agent's own claim on it, is admitted.
func TestContributorClaimRefusedInsideOwnerGrace(t *testing.T) {
	var ageMin atomic.Int64
	ageMin.Store(2)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/issues/7" {
			http.NotFound(w, r)
			return
		}
		created := time.Now().Add(-time.Duration(ageMin.Load()) * time.Minute).UTC().Format(time.RFC3339)
		fmt.Fprintf(w, `{"number":7,"state":"open","created_at":%q,"author_association":"OWNER","user":{"login":"andy"},"labels":[]}`, created)
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	client.SetContributorGrace(15 * time.Minute)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	req := claims.Request{Repo: "o/r", Issue: 7, Holder: "karibhou", HolderID: "c-1", Kind: claims.KindContributor}
	res, err := ledger.Claim(req)
	if err != nil || res.Outcome != claims.OutcomeRefused || !strings.HasPrefix(res.Reason, github.ClaimBlockReasonOwnerGracePrefix) {
		t.Fatalf("claim inside the grace = %+v, %v; want refused with the owner grace reason", res, err)
	}
	if _, held := ledger.Lookup("o/r", 7); held {
		t.Fatal("a refused contributor claim must not be recorded")
	}
	ageMin.Store(30)
	res, err = ledger.Claim(req)
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("claim after the grace = %+v, %v; want claimed", res, err)
	}
}

// hivecommons/hive#18899: the operator's dispatcher claims with an assignee
// plus a plain comment and no ledger entry. A contributor's live lease is
// released on the release tick with the human-claim reason, a renewal and a
// fresh claim are refused, and the contributor's own assignment is not a claim
// against it.
func TestContributorLeaseReleasedByOutOfLedgerHumanClaim(t *testing.T) {
	var assigned atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/9":
			if assigned.Load() {
				fmt.Fprint(w, `{"number":9,"state":"open","assignees":[{"login":"andy"}],"labels":[]}`)
				return
			}
			fmt.Fprint(w, `{"number":9,"state":"open","assignees":[],"labels":[]}`)
		case "/repos/o/r/issues/9/timeline":
			fmt.Fprint(w, `[{"event":"assigned","assignee":{"login":"andy"},"actor":{"login":"andy"}}]`)
		case "/repos/o/r/issues/9/comments":
			if assigned.Load() {
				fmt.Fprint(w, `[{"user":{"login":"andy"},"author_association":"MEMBER","body":"Claimed; fix in progress."}]`)
				return
			}
			fmt.Fprint(w, `[]`)
		case "/repos/o/r/collaborators/andy/permission":
			fmt.Fprint(w, `{"permission":"admin","role_name":"admin","user":{"login":"andy"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	var released atomic.Value
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{
		OnReleased: func(c claims.Claim, reason string) { released.Store(reason) },
	})
	if err != nil {
		t.Fatal(err)
	}
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	req := claims.Request{Repo: "o/r", Issue: 9, Holder: "karibhou", HolderID: "c-1", Kind: claims.KindContributor}
	if res, err := ledger.Claim(req); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("claim before the owner acts = %+v, %v; want claimed", res, err)
	}
	if n := ledger.ReleaseBlocked(); n != 0 {
		t.Fatalf("released %d claims with no human claim on the forge", n)
	}

	// The owner assigns the issue and posts "Claimed; fix in progress.".
	assigned.Store(true)
	// The verdict cache would still answer "no claim" for a minute in
	// production; this client has not asked since, but use a fresh one so the
	// test does not depend on that window.
	client = github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	res, err := ledger.Claim(req)
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("renewal after the owner claimed = %+v, %v; want refused", res, err)
	}
	if login, ok := claims.ParseHumanClaimReason(res.Reason); !ok || login != "andy" {
		t.Fatalf("renewal refusal reason = %q, want a human-claim reason naming andy", res.Reason)
	}
	if n := ledger.ReleaseBlocked(); n != 1 {
		t.Fatalf("release tick released %d claims, want 1", n)
	}
	if reason, _ := released.Load().(string); !strings.HasPrefix(reason, claims.ReasonHumanClaim) {
		t.Fatalf("release reason = %q, want the human-claim reason", reason)
	}
	if _, held := ledger.Lookup("o/r", 9); held {
		t.Fatal("contributor claim survived the release tick")
	}
	// A fresh contributor claim is refused while the person's claim stands,
	// and the gate records the assignee as the ledger holder
	// (hivecommons/hive#22377).
	if res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 9, Holder: "other", HolderID: "c-2", Kind: claims.KindContributor}); err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("fresh contributor claim = %+v, %v; want refused", res, err)
	}
	if c, ok := ledger.Lookup("o/r", 9); !ok || c.Kind != claims.KindHuman || c.Holder != "andy" {
		t.Fatalf("ledger after the refused fresh claim = %+v (held=%v), want andy's KindHuman claim", c, ok)
	}
	// The person's own ledger claim renews the one the gate recorded.
	if res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 9, Holder: "andy", Kind: claims.KindHuman}); err != nil || res.Outcome != claims.OutcomeRenewed {
		t.Fatalf("human claim = %+v, %v; want renewed", res, err)
	}
}

// hivecommons/hive#22153: the owner posted `/claim` on #22074 and the
// scanner claimed it ten minutes later, because the out-of-ledger human
// claim check ran for contributors only. An agent's fresh claim is now
// refused with the human-claim reason; the person's own ledger claim still
// lands.
func TestAgentClaimRefusedByOutOfLedgerOwnerClaim(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/5":
			fmt.Fprint(w, `{"number":5,"state":"open","labels":[{"name":"bug"}]}`)
		case "/repos/o/r/issues/5/comments":
			fmt.Fprint(w, `[{"user":{"login":"andy"},"author_association":"OWNER","body":"/claim"}]`)
		case "/repos/o/r/pulls", "/repos/o/r/issues/5/labels", "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent})
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("agent claim after the owner's /claim = %+v, %v; want refused", res, err)
	}
	if login, ok := claims.ParseHumanClaimReason(res.Reason); !ok || login != "andy" {
		t.Fatalf("refusal reason = %q, want a human-claim reason naming andy", res.Reason)
	}
	ledger.MarkListed("o/r", 5, "scanner")
	recordAgentStart(ledger, "o", "scanner", "r", 5, github.AgentStartSignalClaim, logger)
	if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != claims.KindHuman || c.Holder != "andy" {
		t.Fatalf("ledger after the scanner start signal = %+v (held=%v), want andy's KindHuman claim", c, ok)
	}
	// The refusal recorded the owner's claim; their own ledger claim renews it.
	if res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: "andy", Kind: claims.KindHuman}); err != nil || res.Outcome != claims.OutcomeRenewed {
		t.Fatalf("owner's ledger claim = %+v, %v; want renewed", res, err)
	}
}

// hivecommons/hive#22182: the owner's `/claim` comment is recorded in the
// ledger as a KindHuman claim dated by the comment, in the same pass that
// refuses the agent, and a later pass by any agent is refused with a reason
// naming the owner rather than the ledger's bare rank refusal.
func TestOwnerClaimCommentRecordedInLedgerAndRefusesLaterAgentPass(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/5":
			fmt.Fprint(w, `{"number":5,"state":"open","labels":[{"name":"bug"}]}`)
		case "/repos/o/r/issues/5/comments":
			fmt.Fprint(w, `[{"user":{"login":"andy"},"author_association":"OWNER","body":"/claim","created_at":"2025-01-02T10:00:00Z"}]`)
		case "/repos/o/r/pulls", "/repos/o/r/issues/5/labels", "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	// Same pass: the agent is refused and the owner's claim lands in the ledger.
	res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent})
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("agent claim after the owner's /claim = %+v, %v; want refused", res, err)
	}
	if login, ok := claims.ParseHumanClaimReason(res.Reason); !ok || login != "andy" {
		t.Fatalf("refusal reason = %q, want a human-claim reason naming andy", res.Reason)
	}
	c, ok := ledger.Lookup("o/r", 5)
	if !ok || c.Kind != claims.KindHuman || c.Holder != "andy" {
		t.Fatalf("ledger after the owner's /claim = %+v (held=%v), want a KindHuman claim by andy", c, ok)
	}
	if want := time.Date(2025, 1, 2, 10, 0, 0, 0, time.UTC); !c.ClaimedAt.Equal(want) {
		t.Fatalf("ledger ClaimedAt = %v, want the /claim comment's time %v", c.ClaimedAt, want)
	}

	// Later pass, by the same agent and by another: refused with a reason.
	for _, agent := range []string{"scanner", "fixer"} {
		res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: agent, HolderID: agent, Kind: claims.KindAgent})
		if err != nil || res.Outcome != claims.OutcomeRefused {
			t.Fatalf("%s's later claim = %+v, %v; want refused", agent, res, err)
		}
		if login, ok := claims.ParseHumanClaimReason(res.Reason); !ok || login != "andy" {
			t.Fatalf("%s's later refusal reason = %q, want a human-claim reason naming andy", agent, res.Reason)
		}
	}
	if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != claims.KindHuman || c.Holder != "andy" {
		t.Fatalf("ledger after the later pass = %+v (held=%v), want andy's claim untouched", c, ok)
	}
}

// hivecommons/hive#22182: once the owner's `/claim` is in the ledger, their
// later `/unclaim` comment releases it on the next agent claim instead of
// leaving agents refused until the KindHuman TTL runs out.
func TestOwnerUnclaimCommentReleasesLedgerHumanClaim(t *testing.T) {
	var unclaimed atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/5":
			fmt.Fprint(w, `{"number":5,"state":"open","labels":[{"name":"bug"}]}`)
		case "/repos/o/r/issues/5/comments":
			if unclaimed.Load() {
				fmt.Fprint(w, `[{"user":{"login":"andy"},"author_association":"OWNER","body":"/claim","created_at":"2025-01-02T10:00:00Z"},{"user":{"login":"andy"},"author_association":"OWNER","body":"/unclaim","created_at":"2025-01-02T11:00:00Z"}]`)
				return
			}
			fmt.Fprint(w, `[{"user":{"login":"andy"},"author_association":"OWNER","body":"/claim","created_at":"2025-01-02T10:00:00Z"}]`)
		case "/repos/o/r/pulls", "/repos/o/r/issues/5/labels", "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	if res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent}); err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("agent claim after the owner's /claim = %+v, %v; want refused", res, err)
	}
	if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != claims.KindHuman {
		t.Fatalf("ledger after the owner's /claim = %+v (held=%v), want a KindHuman claim", c, ok)
	}

	unclaimed.Store(true)
	res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: "fixer", HolderID: "fixer", Kind: claims.KindAgent})
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("agent claim after the owner's /unclaim = %+v, %v; want claimed", res, err)
	}
	if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != claims.KindAgent || c.Holder != "fixer" {
		t.Fatalf("ledger after the owner's /unclaim = %+v (held=%v), want fixer's agent claim", c, ok)
	}
}

// forgeClaimIssue is the forge state behind one issue for the claim gate.
type forgeClaimIssue struct {
	assignees []string
	labels    []string
	// timeline entries as raw JSON objects.
	timeline []string
	// comments as raw JSON objects.
	comments []string
	// write maps a login to its repository permission ("read" when absent).
	write map[string]string
}

func forgeClaimServer(t *testing.T, in forgeClaimIssue) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/issues/5":
			var as, ls []string
			for _, a := range in.assignees {
				as = append(as, fmt.Sprintf(`{"login":%q}`, a))
			}
			for _, l := range in.labels {
				ls = append(ls, fmt.Sprintf(`{"name":%q}`, l))
			}
			fmt.Fprintf(w, `{"number":5,"state":"open","assignees":[%s],"labels":[%s]}`, strings.Join(as, ","), strings.Join(ls, ","))
		case r.URL.Path == "/repos/o/r/issues/5/timeline":
			fmt.Fprintf(w, `[%s]`, strings.Join(in.timeline, ","))
		case r.URL.Path == "/repos/o/r/issues/5/comments":
			fmt.Fprintf(w, `[%s]`, strings.Join(in.comments, ","))
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/collaborators/") && strings.HasSuffix(r.URL.Path, "/permission"):
			login := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/collaborators/"), "/permission")
			perm := in.write[login]
			if perm == "" {
				perm = "read"
			}
			fmt.Fprintf(w, `{"permission":%q,"role_name":%q,"user":{"login":%q}}`, perm, perm, login)
		case r.URL.Path == "/repos/o/r/pulls", r.URL.Path == "/repos/o/r/issues/5/labels", r.URL.Path == "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// hivecommons/hive#22377: every forge claim signal the gate detects lands in
// the ledger as a KindHuman claim naming the person (the assignee, the
// labeler, the commenter) and dated by the signal, whether a hive agent or a
// relay contributor's fresh claim ran into it.
func TestForgeClaimSignalRecordedInLedgerWithHolder(t *testing.T) {
	signalAt := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	cases := map[string]struct {
		issue      forgeClaimIssue
		kind       claims.Kind
		wantHolder string
	}{
		"self-assignment by a maintainer": {
			issue: forgeClaimIssue{
				assignees: []string{"andy"},
				timeline:  []string{`{"event":"assigned","assignee":{"login":"andy"},"actor":{"login":"andy"},"created_at":"2026-12-08T09:00:00Z"}`},
				comments:  []string{`{"user":{"login":"andy"},"author_association":"MEMBER","body":"Claimed; fix in progress.","created_at":"2026-12-08T09:01:00Z"}`},
				write:     map[string]string{"andy": "admin"},
			},
			kind: claims.KindAgent, wantHolder: "andy",
		},
		"maintainer assigns someone else": {
			issue: forgeClaimIssue{
				assignees: []string{"bob"},
				timeline:  []string{`{"event":"assigned","assignee":{"login":"bob"},"actor":{"login":"andy"},"created_at":"2026-12-08T09:00:00Z"}`},
				write:     map[string]string{"andy": "maintain"},
			},
			kind: claims.KindAgent, wantHolder: "bob",
		},
		"hand-applied label": {
			issue: forgeClaimIssue{
				labels:   []string{"hive/claimed-by-human"},
				timeline: []string{`{"event":"labeled","label":{"name":"hive/claimed-by-human"},"actor":{"login":"carol"},"created_at":"2026-12-08T09:00:00Z"}`},
				write:    map[string]string{"carol": "write"},
			},
			kind: claims.KindAgent, wantHolder: "carol",
		},
		"/claim comment against a contributor's fresh claim": {
			issue: forgeClaimIssue{
				comments: []string{`{"user":{"login":"dana"},"author_association":"COLLABORATOR","body":"/claim","created_at":"2026-12-08T09:00:00Z"}`},
			},
			kind: claims.KindContributor, wantHolder: "dana",
		},
		"assignment against a contributor's fresh claim": {
			issue: forgeClaimIssue{
				assignees: []string{"andy"},
				timeline:  []string{`{"event":"assigned","assignee":{"login":"andy"},"actor":{"login":"andy"},"created_at":"2026-12-08T09:00:00Z"}`},
				write:     map[string]string{"andy": "admin"},
			},
			kind: claims.KindContributor, wantHolder: "andy",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := forgeClaimServer(t, tc.issue)
			client := github.NewClientForTest(srv.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			ledger := testClaimsLedger(t)
			installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

			req := claims.Request{Repo: "o/r", Issue: 5, Holder: "scanner", HolderID: "scanner", Kind: tc.kind}
			if tc.kind == claims.KindContributor {
				req.Holder, req.HolderID = "karibhou", "c-1"
			}
			res, err := ledger.Claim(req)
			if err != nil || res.Outcome != claims.OutcomeRefused {
				t.Fatalf("claim against the forge signal = %+v, %v; want refused", res, err)
			}
			if login, ok := claims.ParseHumanClaimReason(res.Reason); !ok || login != tc.wantHolder {
				t.Fatalf("refusal reason = %q, want a human-claim reason naming %s", res.Reason, tc.wantHolder)
			}
			c, ok := ledger.Lookup("o/r", 5)
			if !ok || c.Kind != claims.KindHuman || c.Holder != tc.wantHolder {
				t.Fatalf("ledger = %+v (held=%v), want a KindHuman claim by %s", c, ok, tc.wantHolder)
			}
			if !c.ClaimedAt.Equal(signalAt) {
				t.Fatalf("ledger ClaimedAt = %v, want the signal's time %v", c.ClaimedAt, signalAt)
			}
		})
	}
}

// hivecommons/hive#22377: the eligibility rules are unchanged, so what was
// never a claim is not recorded either: the hive's own App applying the
// label, an assignment by someone without write access, and the
// contributor's own assignment.
func TestForgeClaimSignalNotAClaimRecordsNothing(t *testing.T) {
	cases := map[string]struct {
		issue forgeClaimIssue
		kind  claims.Kind
	}{
		"label applied by the hive's App": {
			issue: forgeClaimIssue{
				labels:   []string{"hive/claimed-by-human"},
				timeline: []string{`{"event":"labeled","label":{"name":"hive/claimed-by-human"},"actor":{"login":"hive-app[bot]"}}`},
			},
			kind: claims.KindAgent,
		},
		"assigned by a user without write access": {
			issue: forgeClaimIssue{
				assignees: []string{"stranger"},
				timeline:  []string{`{"event":"assigned","assignee":{"login":"stranger"},"actor":{"login":"stranger"}}`},
			},
			kind: claims.KindAgent,
		},
		"the contributor's own assignment": {
			issue: forgeClaimIssue{
				assignees: []string{"karibhou"},
				timeline:  []string{`{"event":"assigned","assignee":{"login":"karibhou"},"actor":{"login":"andy"}}`},
				write:     map[string]string{"andy": "admin"},
			},
			kind: claims.KindContributor,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := forgeClaimServer(t, tc.issue)
			client := github.NewClientForTest(srv.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			ledger := testClaimsLedger(t)
			installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

			req := claims.Request{Repo: "o/r", Issue: 5, Holder: "scanner", HolderID: "scanner", Kind: tc.kind}
			if tc.kind == claims.KindContributor {
				req.Holder, req.HolderID = "karibhou", "c-1"
			}
			res, err := ledger.Claim(req)
			if err != nil || res.Outcome != claims.OutcomeClaimed {
				t.Fatalf("claim = %+v, %v; want claimed", res, err)
			}
			if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != tc.kind || c.Holder != req.Holder {
				t.Fatalf("ledger = %+v (held=%v), want %s's own claim", c, ok, req.Holder)
			}
		})
	}
}

func TestForgejoClaimsUseLiveGateAndLocalLedger(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Hub.ContributeSkipLabels = []string{"not-for-contributors"}
	cfg.Project.Org = "o"
	ledger := testClaimsLedger(t)
	var githubCalls, gateCalls int
	var reason string
	var labels []string
	var gateErr error
	var safetyReason string
	var safetyFresh []bool
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client {
		githubCalls++
		return nil
	}, cfg, func(_ context.Context, repo string, issue int) (github.IssueAssignGate, error) {
		gateCalls++
		if repo != "o/r" || issue != 1 {
			t.Fatalf("gate called for %s#%d", repo, issue)
		}
		return github.IssueAssignGate{Reason: reason, Labels: labels}, gateErr
	}, func(_ context.Context, repo string, issue int, holder string, fresh, contributor bool) (string, error) {
		if repo != "o/r" || issue != 1 || holder != "alice" || !contributor {
			t.Fatalf("unexpected safety gate arguments: %s#%d %s %v", repo, issue, holder, contributor)
		}
		safetyFresh = append(safetyFresh, fresh)
		return safetyReason, nil
	})
	req := claims.Request{Repo: "o/r", Issue: 1, Holder: "alice", HolderID: "alice", Kind: claims.KindContributor}
	reason = "hold"
	res, err := ledger.Claim(req)
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("held claim = %+v, %v", res, err)
	}
	reason = ""
	labels = []string{"not-for-contributors"}
	res, err = ledger.Claim(req)
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("skip-labelled claim = %+v, %v", res, err)
	}
	labels = nil
	gateErr = fmt.Errorf("forge unavailable")
	res, err = ledger.Claim(req)
	if err == nil && res.Outcome != claims.OutcomeRefused {
		t.Fatalf("unavailable gate admitted claim: %+v", res)
	}
	gateErr = nil
	safetyReason = "linked open PR"
	res, err = ledger.Claim(req)
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("linked PR claim = %+v, %v", res, err)
	}
	safetyReason = ""
	res, err = ledger.Claim(req)
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("eligible claim = %+v, %v", res, err)
	}
	if _, held := ledger.Lookup("o/r", 1); !held {
		t.Fatal("claim did not establish local fence")
	}
	safetyReason = "human claim"
	res, err = ledger.Claim(req)
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("human-claimed renewal = %+v, %v", res, err)
	}
	if len(safetyFresh) != 3 || !safetyFresh[0] || !safetyFresh[1] || safetyFresh[2] {
		t.Fatalf("safety gate fresh flags = %v", safetyFresh)
	}
	safetyReason = ""
	reason = "hold"
	if n := ledger.ReleaseBlocked(); n != 1 {
		t.Fatalf("blocked claim release count = %d", n)
	}
	if _, held := ledger.Lookup("o/r", 1); held {
		t.Fatal("blocked claim still held")
	}
	if githubCalls != 0 || gateCalls < 4 {
		t.Fatalf("GitHub client calls = %d, live gate calls = %d", githubCalls, gateCalls)
	}
}

func TestForgejoClaimHooksNeverUseGitHub(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Project.Org = "o"
	var calls atomic.Int32
	hooks := githubClaimHooks(context.Background(), cfg, func() *github.Client {
		calls.Add(1)
		return nil
	}, nil)
	c := claims.Claim{Repo: "o/r", Issue: 1, Holder: "alice"}
	hooks.OnClaimed(c, claims.OutcomeClaimed)
	hooks.OnTakenOver(c, c)
	hooks.OnReleased(c, "released")
	if calls.Load() != 0 {
		t.Fatalf("Forgejo hooks resolved GitHub client %d times", calls.Load())
	}
}
