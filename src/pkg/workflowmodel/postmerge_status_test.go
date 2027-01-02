package workflowmodel

import "testing"

func TestResolvePostMergeStatusGreenWhenEveryColumnSucceeded(t *testing.T) {
	status, column, reason := ResolvePostMergeStatus(
		[]string{"main-ci", "release", "deploy"},
		map[string]PostMergeColumnVerdict{
			"main-ci": {Status: AttributionSuccess},
			"release": {Status: AttributionSuccess},
			"deploy":  {Status: AttributionSuccess},
		})
	if status != PostMergeGreen || column != "" || reason != "" {
		t.Fatalf("got %q %q %q, want green \"\" \"\"", status, column, reason)
	}
}

func TestResolvePostMergeStatusFirstUnsettledColumnDecides(t *testing.T) {
	cols := map[string]PostMergeColumnVerdict{
		"main-ci": {Status: AttributionSuccess},
		"release": {Status: AttributionFailed, Reason: "run 42 failed"},
		"deploy":  {Status: AttributionUnknown, Reason: "no finished run's range contains the merge commit"},
	}
	for _, tc := range []struct {
		chain  []string
		status string
		column string
		reason string
	}{
		{[]string{"main-ci", "release", "deploy"}, PostMergeRed, "release", "release: run 42 failed"},
		// Chain order decides, not map order: deploy before release.
		{[]string{"main-ci", "deploy", "release"}, PostMergeUnknown, "deploy", "deploy: no finished run's range contains the merge commit"},
		// A column missing from the verdicts is unknown with no run observed.
		{[]string{"main-ci", "release"}, PostMergeRed, "release", "release: run 42 failed"},
		{[]string{"main-ci"}, PostMergeGreen, "", ""},
	} {
		status, column, reason := ResolvePostMergeStatus(tc.chain, cols)
		if status != tc.status || column != tc.column || reason != tc.reason {
			t.Errorf("chain %v: got %q %q %q, want %q %q %q", tc.chain, status, column, reason, tc.status, tc.column, tc.reason)
		}
	}
}

func TestResolvePostMergeStatusRunningAndEmptyReason(t *testing.T) {
	status, column, reason := ResolvePostMergeStatus(
		[]string{"main-ci"},
		map[string]PostMergeColumnVerdict{"main-ci": {Status: AttributionUnknown, Running: true, Reason: "run 7 is in_progress"}})
	if status != PostMergeRunning || column != "main-ci" || reason != "main-ci: run 7 is in_progress" {
		t.Fatalf("got %q %q %q", status, column, reason)
	}
	// An unknown column with no recorded reason says so, never an empty
	// why.
	status, column, reason = ResolvePostMergeStatus([]string{"main-ci"}, map[string]PostMergeColumnVerdict{})
	if status != PostMergeUnknown || column != "main-ci" || reason != "main-ci: no run observed" {
		t.Fatalf("got %q %q %q", status, column, reason)
	}
}

func TestMergePostMergeColumnVerdicts(t *testing.T) {
	success := PostMergeColumnVerdict{Status: AttributionSuccess}
	failed := PostMergeColumnVerdict{Status: AttributionFailed, Reason: "run 1 failed"}
	running := PostMergeColumnVerdict{Status: AttributionUnknown, Running: true, Reason: "run 2 is in_progress"}
	unknown := PostMergeColumnVerdict{Status: AttributionUnknown, Reason: "no run observed"}
	for _, tc := range []struct {
		a, b, want PostMergeColumnVerdict
	}{
		{unknown, success, success},
		{success, failed, success},
		{failed, success, success},
		{failed, running, failed},
		{running, failed, failed},
		{running, unknown, running},
		{unknown, running, running},
		{unknown, unknown, unknown},
		// Two unknowns keep whichever recorded a reason.
		{PostMergeColumnVerdict{Status: AttributionUnknown}, unknown, unknown},
	} {
		if got := MergePostMergeColumnVerdicts(tc.a, tc.b); got != tc.want {
			t.Errorf("Merge(%+v, %+v) = %+v, want %+v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestPostMergeStateIDsFollowsTheChain(t *testing.T) {
	m := Bind(Scope{Forge: "github", Repository: "o/r"}, []Pipeline{
		{ID: PipelineID(SystemGitHubActions, ".github/workflows/ci.yml"), System: SystemGitHubActions, Path: ".github/workflows/ci.yml", Role: RolePRVerify},
		{ID: PipelineID(SystemGitHubActions, ".github/workflows/main.yml"), System: SystemGitHubActions, Path: ".github/workflows/main.yml", Role: RolePushVerify},
		{ID: PipelineID(SystemTekton, "tekton/release.yaml"), System: SystemTekton, Path: "tekton/release.yaml", Role: RoleRelease},
	}, nil, Coverage{})
	got := PostMergeStateIDs(m)
	// The pre-merge CI state is not post-merge; main-ci, release and the
	// done state follow the merge in chain order. The done state binds no
	// pipeline, so it is not a column to read.
	want := []string{"main-ci", "release"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if PostMergeStateIDs(nil) != nil {
		t.Fatal("nil model has no post-merge chain")
	}
}
