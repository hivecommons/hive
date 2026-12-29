package automerge

// The merge relay's linked-issue and decision gates for the hive's own and
// trusted authors' pull requests (hivecommons/hive#27803). No case puts a
// stage label on the pull request: the refusal must come from the gates, not
// from the label the stage engine writes later.

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

const relayPersonGateTrustedLogin = "operator"

// askRelayPersonGate asks the relay gate about fx with issue #42 as given
// and the decision gate on its shipped default paths.
func askRelayPersonGate(t *testing.T, fx *contributorLaneFixture, issue linkedIssue) (string, error) {
	t.Helper()
	api := newContributorLaneAPI(t, fx)
	t.Cleanup(api.Close)
	_, srv := newLinkedIssueFrontFor(t, api.URL, issue)
	t.Cleanup(srv.Close)
	engine := newContributorLaneEngine(srv.URL, defaultContributorLanePolicy(), clock0(), Options{
		DecisionGate:     decisionGateOn(),
		MergerAuthorizer: func(login string) bool { return login == "carol" },
		TrustedAuthorPolicy: func() TrustedAuthorPolicy {
			return TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}
		},
		TrustedAuthorizer: func(login, requireRole string) TrustedAuthorDecision {
			return TrustedAuthorDecision{Allowed: login == relayPersonGateTrustedLogin && requireRole == "merger", Role: "owner"}
		},
	})
	return engine.RelayMergeRefusal(context.Background(), "widget", 7, "sha7")
}

func TestRelayMergeRefusalRunsThePersonGatesWithoutAStageLabel(t *testing.T) {
	open := linkedIssue{state: "open"}
	parked := linkedIssue{state: "open", labels: []string{"stage/045-needs-decision"}}
	credential := []map[string]any{{"filename": testCredentialFile, "status": "modified", "additions": 1}}
	adopters := []map[string]any{{"filename": "ADOPTERS.md", "status": "modified", "additions": 1}}
	approved := []map[string]any{decisionApprovedReview("carol", "sha7")}
	cases := []struct {
		name        string
		issue       linkedIssue
		files       []map[string]any
		filesStatus int
		labels      []string
		reviews     []map[string]any
		wantReason  string // "" means the merge may proceed
		wantErr     string
	}{
		{name: "nothing outstanding", issue: open},
		{name: "parked linked issue", issue: parked, wantReason: "linked-issue:needs-decision:#42:stage/045-needs-decision"},
		{name: "on-hold linked issue", issue: linkedIssue{state: "open", labels: []string{"on-hold"}}, wantReason: "linked-issue:hold:#42:on-hold"},
		{name: "credential path owes a decision", issue: open, files: credential, wantReason: autoMergeReasonSensitivePathDecision},
		{name: "ADOPTERS change owes a decision", issue: open, files: adopters, wantReason: autoMergeReasonAdoptersDecision},
		{name: "decision on the head releases an ADOPTERS change", issue: open, files: adopters, reviews: approved},
		{name: "sentinel alert owes a decision", issue: open, labels: []string{"hive-sentinel"}, wantReason: autoMergeReasonSentinelDecision},
		{name: "decision on the head releases both", issue: parked, files: credential, reviews: approved},
		{name: "unreadable linked issue fails closed", issue: linkedIssue{status: http.StatusInternalServerError}, wantErr: linkedIssueReasonCheck},
		{name: "unreadable file list fails closed", issue: open, filesStatus: http.StatusInternalServerError, wantErr: autoMergeReasonSensitivePathEvidence},
	}
	for _, author := range []string{testHiveAppBotLogin, relayPersonGateTrustedLogin} {
		for _, tc := range cases {
			t.Run(author+"/"+tc.name, func(t *testing.T) {
				fx := validContributorFixture()
				fx.author = author
				fx.files, fx.filesStatus = tc.files, tc.filesStatus
				fx.labels, fx.reviews = tc.labels, tc.reviews
				refusal, err := askRelayPersonGate(t, &fx, tc.issue)
				if tc.wantErr != "" {
					if err == nil || refusal != "" || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "fail closed") {
						t.Fatalf("refusal = %q, err = %v; want a fail-closed error naming %q", refusal, err, tc.wantErr)
					}
					return
				}
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if tc.wantReason == "" {
					if refusal != "" {
						t.Fatalf("refusal = %q, want none", refusal)
					}
					return
				}
				if want := RelayMergeRefusalPrefix + " for @" + author + "'s PR: " + tc.wantReason + " ("; !strings.HasPrefix(refusal, want) {
					t.Fatalf("refusal = %q, want prefix %q", refusal, want)
				}
				if fx.merges != 0 {
					t.Fatalf("merges = %d, want 0", fx.merges)
				}
			})
		}
	}
}
