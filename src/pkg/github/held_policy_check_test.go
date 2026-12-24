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
	// A known required set is authoritative, so the held check must be dropped
	// on that branch too (the common case on a protected base).
	required := func(labels []string, failing ...string) PullRequest {
		p := pr(labels, "unrelated")
		p.Protection = &ProtectionFacts{RequiredChecksKnown: true, FailingRequiredChecks: failing}
		return p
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
		{"held by the label on a known required set", required(held, NativeQueuePolicyCheck), nil},
		{"a real required failure beside it", required(held, NativeQueuePolicyCheck, "lint"), []string{"lint"}},
		{"no label on a known required set", required(nil, NativeQueuePolicyCheck), []string{NativeQueuePolicyCheck}},
	} {
		if got := tc.pr.FailingGatingChecks(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: gating = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestHeldPolicyChecks pins the rule: native-queue-policy is a held check only
// while the PR wears needs-human.
func TestHeldPolicyChecks(t *testing.T) {
	cases := []struct {
		name   string
		labels []string
		red    []string
		want   []string
	}{
		{"held, policy red (hivecommons/hive#26180)", []string{"size/L", "needs-human"}, []string{"native-queue-policy"}, []string{"native-queue-policy"}},
		{"held, policy and a real check red", []string{"needs-human"}, []string{"unit", "native-queue-policy"}, []string{"native-queue-policy"}},
		{"label case differs", []string{"Needs-Human"}, []string{"native-queue-policy"}, []string{"native-queue-policy"}},
		{"check name case and padding differ", []string{"needs-human"}, []string{" Native-Queue-Policy "}, []string{" Native-Queue-Policy "}},
		{"not held", []string{"size/L"}, []string{"native-queue-policy"}, nil},
		{"held, policy not red", []string{"needs-human"}, []string{"unit"}, nil},
		{"held, nothing red", []string{"needs-human"}, nil, nil},
	}
	for _, c := range cases {
		if got := HeldPolicyChecks(c.labels, c.red); !slices.Equal(got, c.want) {
			t.Fatalf("%s: HeldPolicyChecks = %v, want %v", c.name, got, c.want)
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
