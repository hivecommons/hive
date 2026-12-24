package github

import (
	"context"
	"slices"
	"testing"
)

// hivecommons/hive#25807: needs-human kept native-queue-policy red, and the red
// kept the review from starting.
func TestNeedsHumanPolicyRedIsNotAFailingHead(t *testing.T) {
	pr := func(labels []string, failing ...string) PullRequest {
		return PullRequest{CIStatus: "failure", Labels: labels, FailingChecks: failing}
	}
	held := []string{"size/L", "needs-human"}
	for _, tc := range []struct {
		name string
		pr   PullRequest
		want []string
	}{
		{"held by the label", pr(held, NativeQueuePolicyCheck), nil},
		{"a real failure beside it", pr(held, NativeQueuePolicyCheck, "unit"), []string{"unit"}},
		{"no label", pr(nil, NativeQueuePolicyCheck), []string{NativeQueuePolicyCheck}},
	} {
		if got := tc.pr.FailingGatingChecks(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: gating = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSubmitExternalVerdictAdmitsNeedsHumanPolicyRed(t *testing.T) {
	head := externalTestHead
	for _, held := range []bool{true, false} {
		reviewed := ReviewedPR{HeadSHA: head, Author: "someone", Base: "v6"}
		if held {
			reviewed.Labels = []string{"needs-human"}
		}
		tc := newExternalVerdictTestClient(t, reviewed)
		stubExternalVerdictRed(t, []string{NativeQueuePolicyCheck})
		out, err := tc.client.SubmitExternalVerdict(context.Background(),
			externalRequest("o/r", 1, "granted", externalReport(t, "o/r", 1, "security", "approve", head)))
		if err != nil {
			t.Fatal(err)
		}
		if out.OK != held {
			t.Fatalf("needs-human=%v: outcome = %+v", held, out)
		}
	}
}
