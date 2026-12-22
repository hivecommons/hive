package prstage

import "testing"

// hivecommons/hive#26263: a merge-train member waiting its turn behind a
// front is withheld from the rework hand-outs; the front the train is
// rebasing, and a pull request no train ever seated, are not.
func TestWaitingTrainMember(t *testing.T) {
	cases := []struct {
		name                    string
		reason, head            string
		ejectedWhy, ejectedHead string
		want                    bool
		wantWait                TrainWait
	}{
		{
			name:     "seated behind a front",
			reason:   "merge-train:queued-behind#15074:3/5:0/0:stage_tracker.go,index.html",
			want:     true,
			wantWait: TrainWait{Front: 15074, Position: 3, Size: 5},
		},
		{
			name:     "admitted joins at the back",
			reason:   "merge-train:admitted#15074:0/4:0/0:stage_tracker.go",
			want:     true,
			wantWait: TrainWait{Front: 15074, Size: 4},
		},
		{
			name:   "ejected on this head for a base conflict",
			reason: "conflicting", head: "aaa",
			ejectedWhy: "conflicting", ejectedHead: "aaa",
			want: true, wantWait: TrainWait{Ejected: true},
		},
		{
			name:       "ejection without a head still waits",
			reason:     "conflicting",
			ejectedWhy: "conflicting",
			want:       true, wantWait: TrainWait{Ejected: true},
		},
		{
			name:   "ejection on another head is stale",
			reason: "conflicting", head: "bbb",
			ejectedWhy: "conflicting", ejectedHead: "aaa",
			want: false,
		},
		{
			name:   "ejected for a red check has a problem of its own",
			reason: "conflicting", head: "aaa",
			ejectedWhy: "ci-red", ejectedHead: "aaa",
			want: false,
		},
		{
			name:   "the front the train is rebasing does not wait",
			reason: "merge-train:rebasing#15085:1/3:1/2:stage_tracker.go",
			want:   false,
		},
		{
			name:   "a rebase-exhausted front is a person's",
			reason: "merge-train:rebase-exhausted#15085:1/3:2/2:stage_tracker.go",
			want:   false,
		},
		{
			name:   "a duplicate hold is not a wait",
			reason: "merge-train:duplicate-of#15100:42/0:0/0:",
			want:   false,
		},
		{
			name:   "no train at all",
			reason: "conflicting",
			want:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wait, ok := WaitingTrainMember(tc.reason, tc.head, tc.ejectedWhy, tc.ejectedHead)
			if ok != tc.want {
				t.Fatalf("WaitingTrainMember(%q, %q, %q, %q) = %+v, %v; want waiting=%v", tc.reason, tc.head, tc.ejectedWhy, tc.ejectedHead, wait, ok, tc.want)
			}
			if ok && tc.wantWait != (TrainWait{}) && wait != tc.wantWait {
				t.Fatalf("wait = %+v, want %+v", wait, tc.wantWait)
			}
		})
	}
}

// The withheld row's reason carries the member's slot when the seat knows
// it and stays honest without it (the ejection records why, not where).
func TestTrainWaitSentence(t *testing.T) {
	if got := (TrainWait{Position: 3, Size: 5}).Sentence(); got != "merge train · 3rd of 5 · rebased when it reaches the front" {
		t.Fatalf("seated sentence = %q", got)
	}
	if got := (TrainWait{Ejected: true}).Sentence(); got != "merge train · rebased when it reaches the front" {
		t.Fatalf("ejected sentence = %q", got)
	}
}

// Base-only rework is the base's, not the head's: behind or conflicting. A
// red check, a reviewer's change request or a DCO problem is the member's
// own and stays offered.
func TestBaseOnlyReworkReason(t *testing.T) {
	for _, reason := range []string{"conflicting", "not-mergeable", "label:needs-rebase"} {
		if !BaseOnlyReworkReason(reason) {
			t.Errorf("BaseOnlyReworkReason(%q) = false, want true", reason)
		}
	}
	for _, reason := range []string{"check-failing:unit", "changes-requested", "reviewer-verdict:changes_requested", "dco-missing", "", "merge-train:queued-behind#1:2/2:0/0:"} {
		if BaseOnlyReworkReason(reason) {
			t.Errorf("BaseOnlyReworkReason(%q) = true, want false", reason)
		}
	}
}
