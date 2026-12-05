package github

import (
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/evidence"
)

// stubReviewComplexity runs the measurement synchronously with a fixed
// result and a fresh cache, and counts the forge measurements.
func stubReviewComplexity(t *testing.T, d *evidence.ComplexityDelta, pr *gh.PullRequest) *int {
	t.Helper()
	calls := new(int)
	oldMeasure, oldGo := reviewComplexityMeasure, reviewComplexityGo
	reviewComplexityMeasure = func(_ *Client, _ string, _ int, _ string, _ bool) (*evidence.ComplexityDelta, *gh.PullRequest) {
		*calls++
		return d, pr
	}
	reviewComplexityGo = func(f func()) { f() }
	resetReviewComplexityCache()
	t.Cleanup(func() {
		reviewComplexityMeasure, reviewComplexityGo = oldMeasure, oldGo
		resetReviewComplexityCache()
	})
	return calls
}

func resetReviewComplexityCache() {
	reviewComplexityState.Lock()
	reviewComplexityState.done = map[string]*evidence.ComplexityDelta{}
	reviewComplexityState.running = map[string]bool{}
	reviewComplexityState.Unlock()
}

func TestReviewComplexityDeltaRecordsInBundleAndServesKicks(t *testing.T) {
	root := withEvidenceRoot(t)
	warnings := 1
	measured := &evidence.ComplexityDelta{
		Threshold: 15, Files: 2, BaseMaxCyclo: 9, HeadMaxCyclo: 17, MaxCycloDelta: 8, OverThresholdDelta: 1,
		WarningsDelta: &warnings, WarningsDeltaByTool: map[string]int{"go vet": 1},
		Crossed: []evidence.ComplexityFunction{{File: "pkg/a/a.go", Name: "Run", Cyclo: 17}},
	}
	pr := &gh.PullRequest{
		Number: gh.Ptr(7),
		User:   &gh.User{Login: gh.Ptr("hive-app[bot]"), Type: gh.Ptr("Bot")},
		Base:   &gh.PullRequestBranch{SHA: gh.Ptr("base1")},
		Head:   &gh.PullRequestBranch{SHA: gh.Ptr("h1")},
	}
	calls := stubReviewComplexity(t, measured, pr)
	c := evidenceMergeClient(t, &evidenceMergeFixture{head: "h1"}, &ReviewEvidenceSettings{Enabled: true, Complexity: true})

	// The first kick never waits on the measurement.
	if d := c.ReviewComplexityDelta("o/r", 7, "h1"); d != nil {
		t.Fatalf("first call = %+v, want nil while the measurement runs", d)
	}
	if *calls != 1 {
		t.Fatalf("measurements = %d, want 1", *calls)
	}
	b := mustLoadBundle(t, root, "h1")
	if b.ComplexityDelta == nil || b.ComplexityDelta.MaxCycloDelta != 8 || len(b.ComplexityDelta.Crossed) != 1 {
		t.Fatalf("bundle complexity_delta = %+v, want the measured delta", b.ComplexityDelta)
	}
	if err := (ReviewEvidenceVerifier{}).Verify(b); err != nil {
		t.Fatalf("bundle with complexity delta does not verify: %v", err)
	}

	// A later kick reads the cached delta.
	d := c.ReviewComplexityDelta("o/r", 7, "h1")
	if d == nil || d.HeadMaxCyclo != 17 || d.WarningsDelta == nil || *d.WarningsDelta != 1 || d.Crossed[0].Name != "Run" {
		t.Fatalf("cached delta = %+v, want the measured one", d)
	}

	// After a restart the bundle answers without measuring again.
	resetReviewComplexityCache()
	if d := c.ReviewComplexityDelta("o/r", 7, "h1"); d == nil || d.OverThresholdDelta != 1 {
		t.Fatalf("delta from bundle = %+v, want the recorded one", d)
	}
	if *calls != 1 {
		t.Fatalf("measurements = %d after restart, want still 1", *calls)
	}
}

func TestReviewComplexityDeltaOff(t *testing.T) {
	withEvidenceRoot(t)
	calls := stubReviewComplexity(t, &evidence.ComplexityDelta{Threshold: 15, Files: 1}, nil)
	for name, settings := range map[string]*ReviewEvidenceSettings{
		"not wired":      nil,
		"evidence off":   {Complexity: true},
		"complexity off": {Enabled: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := evidenceMergeClient(t, &evidenceMergeFixture{head: "h1"}, settings)
			if d := c.ReviewComplexityDelta("o/r", 7, "h1"); d != nil {
				t.Fatalf("delta = %+v, want nil", d)
			}
		})
	}
	if *calls != 0 {
		t.Fatalf("measurements = %d, want 0 when off", *calls)
	}
}

func TestReviewComplexityDeltaFailureNotRetried(t *testing.T) {
	root := withEvidenceRoot(t)
	calls := stubReviewComplexity(t, nil, nil)
	c := evidenceMergeClient(t, &evidenceMergeFixture{head: "h1"}, &ReviewEvidenceSettings{Enabled: true, Complexity: true})
	for i := 0; i < 3; i++ {
		if d := c.ReviewComplexityDelta("o/r", 7, "h1"); d != nil {
			t.Fatalf("delta = %+v, want nil after a failed measurement", d)
		}
	}
	if *calls != 1 {
		t.Fatalf("measurements = %d, want 1 (a failure is cached)", *calls)
	}
	if _, err := LoadReviewEvidence(ReviewEvidencePath(root, "o/r", 7, "h1")); err == nil {
		t.Fatal("a failed measurement started a bundle")
	}
}
