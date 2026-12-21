package github

import (
	"context"
	"strings"
	"testing"
)

// hivecommons/hive#25168, #25422: a red head is rework, not review, so the
// external verdict route refuses it before admitting any perspective. A
// verdict recorded there would be bound to a commit the fix lane replaces,
// and a replacement at that head is then refused as a duplicate.

func stubExternalVerdictRed(t *testing.T, checks []string) {
	t.Helper()
	old := externalVerdictHeadRed
	externalVerdictHeadRed = func(_ *Client, _ context.Context, _ string, _ int, _, _ string) []string {
		return checks
	}
	t.Cleanup(func() { externalVerdictHeadRed = old })
}

func TestSubmitExternalVerdictRefusesRedHead(t *testing.T) {
	head := externalTestHead
	tc := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: head, Author: "someone", Base: "v6"})
	stubExternalVerdictRed(t, []string{"unit"})

	out, err := tc.client.SubmitExternalVerdict(context.Background(),
		externalRequest("o/r", 1, "granted", externalReport(t, "o/r", 1, "security", "approve", head)))
	if err != nil {
		t.Fatalf("SubmitExternalVerdict error = %v", err)
	}
	if out.OK || out.Status != ExternalVerdictRefusedRedCI {
		t.Fatalf("outcome = %+v, want the red_ci refusal", out)
	}
	if !strings.Contains(out.Reason, "unit") {
		t.Fatalf("reason = %q, want the failing check named", out.Reason)
	}
	if len(tc.posted) != 0 {
		t.Fatalf("posted %d reviews on a red head, want 0", len(tc.posted))
	}
}

// The refusal is not a blanket: a stubbed green/readable head admits the
// verdict exactly as before.
func TestSubmitExternalVerdictAdmitsWhenHeadIsNotRed(t *testing.T) {
	head := externalTestHead
	tc := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: head, Author: "someone", Base: "v6"})
	stubExternalVerdictRed(t, nil)

	out, err := tc.client.SubmitExternalVerdict(context.Background(),
		externalRequest("o/r", 1, "granted", externalReport(t, "o/r", 1, "security", "approve", head)))
	if err != nil {
		t.Fatalf("SubmitExternalVerdict error = %v", err)
	}
	if !out.OK {
		t.Fatalf("outcome = %+v, want the verdict recorded", out)
	}
	if len(tc.posted) != 1 {
		t.Fatalf("posted %d reviews, want 1", len(tc.posted))
	}
}
