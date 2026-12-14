package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// upstreamPortScan builds the scan FetchClaimScanFor would return for these
// open PRs in repo: their text claims plus their upstream mentions.
func upstreamPortScan(repo string, now time.Time, prs ...*gh.PullRequest) ClaimScan {
	scan := ClaimScan{StartedAt: now}
	identity := HiveIdentity{AIAuthor: "hive[bot]"}
	for _, pr := range prs {
		scan.Claims = append(scan.Claims, claimsFromPR(pr, repo, identity, now)...)
		if m, ok := upstreamPortMentionFromPR(pr, repo, identity, now); ok {
			scan.UpstreamMentions = append(scan.UpstreamMentions, m)
		}
	}
	return scan
}

func upstreamPortPR(number int, body string) *gh.PullRequest {
	return &gh.PullRequest{
		Number:  gh.Ptr(number),
		Title:   gh.Ptr("port"),
		Body:    gh.Ptr(body),
		State:   gh.Ptr("open"),
		HTMLURL: gh.Ptr("https://github.com/o/fork/pull/" + strconv.Itoa(number)),
		User:    &gh.User{Login: gh.Ptr("kylerankin")},
	}
}

const upstreamMarker186 = "Ported from upstream.\n\n<!-- upstream-ref: o/r#186 -->"

// hivecommons/hive#23070: projectbluefin/media-writer#456 ported upstream
// #187 and its prerequisite #186 but closed only #445; #443, whose marker
// tracks #186, stayed open and was ported twice more.
func TestUpstreamPortClaims(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name      string
		issueBody string
		prRepo    string
		prBody    string
		wantPR    int
	}{
		{
			name:      "PR naming the upstream ref covers the issue",
			issueBody: upstreamMarker186,
			prRepo:    "o/fork",
			prBody:    "Port of o/r#187 (and its prerequisite o/r#186).\n\nCloses #445",
			wantPR:    456,
		},
		{
			name:      "upstream PR URL counts too",
			issueBody: upstreamMarker186,
			prRepo:    "o/fork",
			prBody:    "Ports https://github.com/o/r/pull/186 to the fork.",
			wantPR:    456,
		},
		{
			name:      "ref case differs from the marker",
			issueBody: upstreamMarker186,
			prRepo:    "o/fork",
			prBody:    "Port of O/R#186",
			wantPR:    456,
		},
		{
			name:      "mentioning only the fork issue number does not count",
			issueBody: upstreamMarker186,
			prRepo:    "o/fork",
			prBody:    "Related to #443, see the discussion there.",
		},
		{
			name:      "a different upstream PR does not count",
			issueBody: upstreamMarker186,
			prRepo:    "o/fork",
			prBody:    "Port of o/r#1860 and o/r#18",
		},
		{
			name:      "issue without an upstream-ref marker is unaffected",
			issueBody: "Something is broken. Upstream fixed it in o/r#186.",
			prRepo:    "o/fork",
			prBody:    "Port of o/r#186",
		},
		{
			name:      "release marker names no PR",
			issueBody: "<!-- upstream-ref: o/r@v1.2.3 -->",
			prRepo:    "o/fork",
			prBody:    "Port of o/r#186 and o/r@v1.2.3",
		},
		{
			name:      "PR in another repository does not cover the issue",
			issueBody: upstreamMarker186,
			prRepo:    "o/other",
			prBody:    "Port of o/r#186",
		},
		{
			name:      "PR that already closes the issue keeps its own claim",
			issueBody: upstreamMarker186,
			prRepo:    "o/fork",
			prBody:    "Port of o/r#186. Fixes #443",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scan := upstreamPortScan(tt.prRepo, now, upstreamPortPR(456, tt.prBody))
			issues := []Issue{{Repo: "o/fork", Number: 443, Body: tt.issueBody}}
			got := upstreamPortClaims(scan.UpstreamMentions, issues, scan.Claims)
			if tt.wantPR == 0 {
				if len(got) != 0 {
					t.Fatalf("claims = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("claims = %+v, want one", got)
			}
			c := got[0]
			if c.Repo != "o/fork" || c.Issue != 443 || c.PRNumber != tt.wantPR || c.PRRepo != "o/fork" {
				t.Fatalf("claim = %+v, want o/fork#443 covered by #%d", c, tt.wantPR)
			}
			if c.Reference || c.Closing || c.MergedPR || c.UpstreamRef != "o/r#186" || !c.ExternalAuthor || c.PRState != PRStateOpen {
				t.Fatalf("claim grade = %+v, want strong, non-closing, open, external, upstream_ref o/r#186", c)
			}
		})
	}
}

// The issue is covered while the PR is open (suppressed from dispatch, stage
// 040, no partial grade) and actionable again once a scan no longer lists the
// PR, i.e. it was closed without merging.
func TestUpstreamPortClaim_CoveredWhileOpenReleasedOnClose(t *testing.T) {
	now := time.Now()
	ledger := NewClaimLedger("", testLogger())
	newResult := func() *ActionableResult {
		return &ActionableResult{Issues: IssueResult{Items: []Issue{
			{Repo: "o/fork", Number: 443, Body: upstreamMarker186},
			{Repo: "o/fork", Number: 445, Body: "<!-- upstream-ref: o/r#187 -->"},
			{Repo: "o/fork", Number: 500, Body: "unrelated"},
		}, Count: 3}}
	}

	result := newResult()
	scan := upstreamPortScan("o/fork", now, upstreamPortPR(456, "Port of o/r#187 (and its prerequisite o/r#186).\n\nCloses #445"))
	ledger.ReconcileScan(withUpstreamPortClaims(scan, result), true, OpenIssuesOf(result))

	claim, ok := ledger.Lookup("o/fork", 443)
	if !ok || claim.PRNumber != 456 || claim.UpstreamRef != "o/r#186" || claim.Reference {
		t.Fatalf("claim for #443 = %+v ok=%v, want strong upstream-ref claim by #456", claim, ok)
	}
	if closing, ok := ledger.Lookup("o/fork", 445); !ok || !closing.Closing || closing.UpstreamRef != "" {
		t.Fatalf("claim for #445 = %+v ok=%v, want the closing-keyword claim unchanged", closing, ok)
	}
	if _, ok := ledger.Lookup("o/fork", 500); ok {
		t.Fatal("unrelated issue must not be claimed")
	}
	SyncIssuePRClaimLabels(context.Background(), nil, result, ledger, testLogger())
	if !HasCoveredByPRLabel(result.Issues.Items[0].Labels) || issueHasLabel(result.Issues.Items[0].Labels, PartiallyAddressedLabel) {
		t.Fatalf("#443 labels = %v, want covered-by-PR only", result.Issues.Items[0].Labels)
	}
	if suppressed := FilterClaimedIssues(result, ledger, nil, testLogger()); suppressed != 2 {
		t.Fatalf("suppressed = %d, want 2 (#443 and #445)", suppressed)
	}

	// The PR closed without merging: the next scan lists no open PR.
	result = newResult()
	ledger.ReconcileScan(withUpstreamPortClaims(ClaimScan{StartedAt: now.Add(time.Minute)}, result), true, OpenIssuesOf(result))
	if c, ok := ledger.Lookup("o/fork", 443); ok {
		t.Fatalf("claim for #443 = %+v after the PR closed, want released", c)
	}
	if suppressed := FilterClaimedIssues(result, ledger, nil, testLogger()); suppressed != 0 {
		t.Fatalf("suppressed = %d after the PR closed, want 0", suppressed)
	}
}

// An upstream-ref claim never gets a GitHub closing link: that would close
// the issue on merge, and the hive only marks it covered.
func TestSyncIssuePRClaimLabels_UpstreamRefClaimIsNotLinked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/graphql") {
			t.Fatalf("unexpected closing-link lookup %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "o", []string{"fork"}, testLogger())
	now := time.Now()
	ledger := NewClaimLedger("", testLogger())
	ledger.Reconcile([]IssueClaim{{
		Repo: "o/fork", Issue: 443, PRNumber: 456, PRRepo: "o/fork", PRState: PRStateOpen,
		ExternalAuthor: true, UpstreamRef: "o/r#186", ObservedAt: now, FirstObservedAt: now,
	}}, true)
	result := &ActionableResult{Issues: IssueResult{Items: []Issue{{Repo: "o/fork", Number: 443, Body: upstreamMarker186}}, Count: 1}}
	SyncIssuePRClaimLabels(context.Background(), c, result, ledger, testLogger())
	if !HasCoveredByPRLabel(result.Issues.Items[0].Labels) {
		t.Fatalf("labels = %v, want covered-by-PR", result.Issues.Items[0].Labels)
	}
}

// The stage comment names the PR and the upstream ref, and the PR body is
// never edited to add a closing keyword, even on a hive-authored PR.
func TestEnsureIssueStagePRLinkUpstreamRefCommentsWithoutEditing(t *testing.T) {
	f := &issueStagePRLinkFixture{body: "Port of o/r#186", base: "v5", defaultBranch: "v5", author: "hive[bot]"}
	c := newIssueStagePRLinkClient(t, f)
	got, err := c.EnsureIssueStagePRLink(context.Background(), "hivecommons/hive", 7, &IssueClaimContext{PRNumber: 1, PRURL: "https://github.com/hivecommons/hive/pull/1", UpstreamRef: "o/r#186"})
	if err != nil {
		t.Fatalf("EnsureIssueStagePRLink: %v", err)
	}
	if got.EditedBody || f.patches.Load() != 0 || got.Skipped != "upstream-ref" {
		t.Fatalf("result=%+v patches=%d, want no edit, skipped upstream-ref", got, f.patches.Load())
	}
	if !strings.Contains(got.StageComment, "PR #1 covers this issue") || !strings.Contains(got.StageComment, "`o/r#186`") {
		t.Fatalf("stage comment = %q, want it to name PR #1 and o/r#186", got.StageComment)
	}
}

func TestParseUpstreamPRRefs(t *testing.T) {
	got := parseUpstreamPRRefs("Port of tuna-os/media-writer#187 (and its prerequisite tuna-os/media-writer#186); see https://github.com/Tuna-OS/media-writer/pull/186 and #443. Not a/b/c#9 or x.y/z#1 or o/r#012x.")
	want := []string{"tuna-os/media-writer#187", "tuna-os/media-writer#186"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("refs = %v, want %v", got, want)
	}
}
