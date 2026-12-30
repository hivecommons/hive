package askpolicy

import "testing"

// MergeReady is the one decision the board's "In the merge queue: it is
// ready" and the merge-gate labelling share (hivecommons/hive#28600): true
// only when nobody is asked, nothing is waited on, and the merge itself is
// the only step left.
func TestMergeReady(t *testing.T) {
	ready := Facts{Kind: KindPR, Author: TrustHive, ReviewFinished: true, CI: CIGreen}
	if !MergeReady(ready, nil) {
		t.Fatal("a green, reviewed, hive-authored pull request is not merge-ready")
	}
	if step := DefaultSettings().NextStep(ready, nil); step.Kind != StepMerge || step.Why != whyReady {
		t.Fatalf("next step = %+v, want the merge step saying it is ready", step)
	}
	notReady := []struct {
		name string
		f    Facts
	}{
		{"review not finished", Facts{Kind: KindPR, Author: TrustHive, CI: CIGreen}},
		{"CI unknown", Facts{Kind: KindPR, Author: TrustHive, ReviewFinished: true}},
		{"CI red", Facts{Kind: KindPR, Author: TrustHive, ReviewFinished: true, CI: CIRed}},
		{"conflicting", Facts{Kind: KindPR, Author: TrustHive, ReviewFinished: true, CI: CIGreen, Conflicting: true}},
		{"behind its base", Facts{Kind: KindPR, Author: TrustHive, ReviewFinished: true, CI: CIGreen, BehindBase: true}},
		{"a draft", Facts{Kind: KindPR, Author: TrustHive, ReviewFinished: true, CI: CIGreen, Draft: true}},
		{"held", Facts{Kind: KindPR, Author: TrustHive, ReviewFinished: true, CI: CIGreen, Held: true}},
		{"finished", Facts{Kind: KindPR, Author: TrustHive, ReviewFinished: true, CI: CIGreen, Finished: true}},
		{"an untrusted author asks a person", Facts{Kind: KindPR, Author: TrustUntrusted, ReviewFinished: true, CI: CIGreen}},
		{"blocked on another item", Facts{Kind: KindPR, Author: TrustHive, ReviewFinished: true, CI: CIGreen, BlockedOn: "#12"}},
		{"an issue is never in the merge queue", Facts{Kind: KindIssue}},
	}
	for _, tc := range notReady {
		t.Run(tc.name, func(t *testing.T) {
			if MergeReady(tc.f, nil) {
				t.Fatalf("%s: MergeReady = true, want false", tc.name)
			}
		})
	}
	// The author the board's contributor lane gives (a lane that takes the
	// author) does not ask, so a swarm-approved contributor-lane pull request
	// is merge-ready exactly as its row says.
	if !MergeReady(Facts{Kind: KindPR, Author: TrustTrusted, ReviewFinished: true, CI: CIGreen}, nil) {
		t.Fatal("a green, reviewed, lane-trusted pull request is not merge-ready")
	}
}
