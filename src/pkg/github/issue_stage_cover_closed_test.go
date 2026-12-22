package github

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25910: stage/040-covered-by-pr is derived from the bucket
// and never re-read the covering PR, so an issue whose cover merged sat at
// 040 with the board reading "PR in progress". withClosedCover re-reads the
// store's remembered cover once per pass and records a settled one as a
// merged claim, which the derivation recomputes from.
func TestWithClosedCoverSettlesAMergedCover(t *testing.T) {
	org, repo := "hivecommons", "quorum-companion"
	cases := []struct {
		name   string
		state  string
		merged bool
		want   coverState
	}{
		{name: "merged", state: "closed", merged: true, want: coverSettled},
		{name: "closed unmerged", state: "closed", want: coverSettled},
		{name: "open", state: "open", want: coverOpen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/"+org+"/"+repo+"/pulls/155" {
					http.NotFound(w, r)
					return
				}
				calls++
				body := map[string]any{
					"number": 155, "state": tc.state,
					"user": map[string]any{"login": "hive-app[bot]"},
				}
				if tc.merged {
					body["merged_at"] = "2026-12-21T00:13:39Z"
				}
				_ = json.NewEncoder(w).Encode(body)
			}))
			defer srv.Close()
			c := newTestClient(t, srv, org, []string{repo})
			store := stagelabels.NewStore("", nil)
			key := stagelabels.Key(org+"/"+repo, 153)
			store.ObserveProgress(key, stagelabels.CoveredByPR, "open PR #155 covers it", false)
			store.SetCoveringPR(key, stagelabels.Key(org+"/"+repo, 155))

			cache := map[string]coverState{}
			in := IssueStageInput{Repo: org + "/" + repo, Number: 153, Bucket: workBucketClaimedByPR, Labels: []string{stagelabels.PartiallyAddressedLabel}}
			out := c.withClosedCover(context.Background(), in, store, cache, slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
			if got := cache[stagelabels.Key(org+"/"+repo, 155)]; got != tc.want {
				t.Fatalf("cover state = %v, want %v", got, tc.want)
			}
			if tc.want != coverSettled {
				if out.Claim != nil {
					t.Fatalf("an open cover was recorded as a claim: %+v", out.Claim)
				}
				return
			}
			if out.Claim == nil || !out.Claim.MergedPR || out.Claim.PRNumber != 155 {
				t.Fatalf("settled cover claim = %+v, want merged PR #155", out.Claim)
			}
			// The recompute: the row leaves 040 for the actionable lane and
			// is never closed.
			d := issueStageDecision(out, nil)
			if d.Stage != stagelabels.Actionable || d.Terminal {
				t.Fatalf("derived %v (terminal=%v), want 010 and not terminal", d.Stage, d.Terminal)
			}
			// One read per PR per pass, however many rows name it.
			before := calls
			_ = c.withClosedCover(context.Background(), in, store, cache, nil)
			if calls != before {
				t.Fatalf("the pass re-read the covering PR: calls %d -> %d", before, calls)
			}
		})
	}
}

// A row that names its own claim is the duplicate-PR guard's answer for this
// cycle and is left to the derivation, and a row with no remembered cover is
// not read at all.
func TestWithClosedCoverLeavesRowsItCannotSettle(t *testing.T) {
	c := &Client{}
	store := stagelabels.NewStore("", nil)
	in := IssueStageInput{Repo: "o/r", Number: 7, Bucket: workBucketClaimedByPR}
	if out := c.withClosedCover(context.Background(), in, store, map[string]coverState{}, nil); out.Claim != nil {
		t.Fatalf("a row with no client or record gained a claim: %+v", out.Claim)
	}
	withClaim := in
	withClaim.Claim = &IssueClaimContext{PRNumber: 9}
	if out := (&Client{}).withClosedCover(context.Background(), withClaim, store, map[string]coverState{}, nil); out.Claim.PRNumber != 9 {
		t.Fatalf("a row with its own claim was rewritten: %+v", out.Claim)
	}
}

// The keep-open restage exemption is the hive's opt-in
// (governor.labels.stage.keep_open_issues, off by default) and reuses the
// supersession guard's label: with it on, a labelled issue the recompute
// would restage stays at 040. (The label stops the sweep's close helpers on
// every hive; only the restage exemption is gated.)
func TestKeepOpenIssuesGatesTheIssueKeepOpenFact(t *testing.T) {
	policyOff := IssueStagePolicy{}
	policyOn := IssueStagePolicy{KeepOpenIssues: true}
	labels := []string{SupersessionKeepOpenLabel, stagelabels.PartiallyAddressedLabel}
	in := IssueStageInput{
		Repo:   "o/r",
		Number: 153,
		Bucket: workBucketClaimedByPR,
		Labels: labels,
		Claim:  &IssueClaimContext{PRNumber: 155, MergedPR: true},
	}
	// The sweep resolves the fact (as SyncIssueStageLabelsWith does).
	resolve := func(p IssueStagePolicy, in IssueStageInput) IssueStageInput {
		in.KeepOpen = p.KeepOpenIssues && issueHasLabel(in.Labels, SupersessionKeepOpenLabel)
		return in
	}
	if d := issueStageDecision(resolve(policyOff, in), nil); d.Stage != stagelabels.Actionable {
		t.Fatalf("with the setting off the label imposed nothing: %v, want 010", d.Stage)
	}
	if d := issueStageDecision(resolve(policyOn, in), nil); d.Stage != stagelabels.CoveredByPR {
		t.Fatalf("with the setting on the issue stays at 040: %v", d.Stage)
	}
}
