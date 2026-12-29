package github

import (
	"slices"
	"strings"
	"testing"
)

// The messages are native-queue-policy's own, as read on hivecommons/hive on
// 2026-12-29: #27865 was held by its label, #27983 wore the label and was red
// for a failed check.
const (
	heldPolicyMessage     = "native-queue-policy: Unhandled error: Error: #27865 is held by label needs-human; not eligible for admission (PR state, not a CI failure: re-evaluated on the next synchronize, ready_for_review or hold-label change)"
	providerPolicyMessage = "native-queue-policy: changelog-fragment-guard: failure on 38242a7455b8a2c682676af01044e9bd433b29ae (per-PR provider verdict, not a shared CI incident: fix it on this PR; the next push re-evaluates)"
)

func TestRedOnlyForNeedsHumanReadsTheChecksOwnMessage(t *testing.T) {
	label := []string{"size/L", "Needs-Human"}
	for name, tc := range map[string]struct {
		labels               []string
		check                string
		annotations, excerpt string
		want                 bool
	}{
		"held by the label":                {labels: label, annotations: heldPolicyMessage, want: true},
		"beside another check's message":   {labels: label, annotations: "test: Failing shard(s): test-sliced\n" + heldPolicyMessage, want: true},
		"only the excerpt was kept":        {labels: label, excerpt: heldPolicyMessage, want: true},
		"red for a provider":               {labels: label, annotations: providerPolicyMessage},
		"held, and red for a provider too": {labels: label, annotations: heldPolicyMessage + "\n" + providerPolicyMessage},
		"held by another label too":        {labels: label, annotations: strings.Replace(heldPolicyMessage, "label needs-human;", "label needs-human, do-not-merge/hold;", 1)},
		"held by another label":            {labels: label, annotations: strings.Replace(heldPolicyMessage, "label needs-human;", "label hold;", 1)},
		"a draft":                          {labels: label, annotations: "native-queue-policy: Unhandled error: Error: #7 is a draft; not eligible for admission"},
		"no message was read":              {labels: label},
		"the label is off again":           {annotations: heldPolicyMessage},
		"another check with that message":  {labels: label, check: "test", annotations: strings.Replace(heldPolicyMessage, "native-queue-policy", "test", 1)},
	} {
		check := tc.check
		if check == "" {
			check = NativeQueuePolicyCheck
		}
		p := PullRequest{Labels: tc.labels, CIFailureAnnotations: tc.annotations, CIFailureExcerpt: tc.excerpt}
		if got := p.RedOnlyForNeedsHuman(check); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestWithoutNeedsHumanRedLeavesEveryOtherFact(t *testing.T) {
	both := func() []string { return []string{NativeQueuePolicyCheck, "test"} }
	p := PullRequest{Labels: []string{"needs-human"}, CIStatus: "failure", CIFailureAnnotations: heldPolicyMessage,
		FailingChecks: both(), FailingCheckRunIDs: []int64{1, 2}, BaseRedChecks: []string{NativeQueuePolicyCheck},
		Protection: &ProtectionFacts{FailingRequiredChecks: both()}, CIActivity: &PRCIActivity{Required: both()}}
	got := p.WithoutNeedsHumanRed()
	rest := []string{"test"}
	if !slices.Equal(got.FailingChecks, rest) || !slices.Equal(got.FailingCheckRunIDs, []int64{2}) || len(got.BaseRedChecks) != 0 ||
		!slices.Equal(got.Protection.FailingRequiredChecks, rest) || !slices.Equal(got.CIActivity.Required, rest) || got.CIStatus != "failure" {
		t.Fatalf("judged as %+v", got)
	}
	if !slices.Equal(p.FailingChecks, both()) || !slices.Equal(p.Protection.FailingRequiredChecks, both()) || !slices.Equal(p.CIActivity.Required, both()) {
		t.Fatalf("the pull request itself was changed: %+v", p)
	}
	p.CIFailureAnnotations = providerPolicyMessage
	if got := p.WithoutNeedsHumanRed(); !slices.Equal(got.FailingChecks, both()) || len(got.BaseRedChecks) != 1 {
		t.Fatalf("a red for another reason was dropped: %+v", got)
	}
}
