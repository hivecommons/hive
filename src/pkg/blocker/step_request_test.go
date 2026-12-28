package blocker

import "testing"

// hivecommons/hive#27719: a worker's "this needs doing and I may not do it"
// reads into the hive's own step, and refuses anything that names a
// person-only thing (a secret, a certificate, a held first run's approval).

func TestHiveStepForReadsAWorkersRequest(t *testing.T) {
	cases := []struct {
		text string
		want HiveStep
	}{
		{"a maintainer must rerun ci on GitHub", HiveStepRerunCI},
		{"needs a re-run", HiveStepRerunCI},
		{"re-run the failed job", HiveStepRerunCI},
		{"CI needs to be restarted", HiveStepRerunCI},
		{"The live workflow failed once; someone has to re-trigger the workflow", HiveStepRerunCI},
		{"the branch must be rebased and I may not push", HiveStepRebase},
		{"update from base", HiveStepRebase},
		{"/retest", HiveStepRerunCI},
		{"a maintainer must comment /retest", HiveStepRerunCI},
		{"merge the base branch in", HiveStepRebase},
		{"the branch is pushed but I could not open the pull request", HiveStepOpenPRFromBranch},
		{"the hive claim is not live; open the pull request from the branch", HiveStepOpenPRFromBranch},
		{StepRequestMarker(HiveStepRerunCI, "run", "123"), HiveStepRerunCI},
		{StepRequestMarker(HiveStepRedispatch), HiveStepRedispatch},
		// Only a person can do these, whatever else the text says.
		{"owner must create the signing certificate and add the repository secrets", ""},
		{"a person must run and record the consented real call", ""},
		{"a maintainer must approve the workflow run for this fork, then re-run ci", ""},
		{"set the API key, then rerun ci", ""},
		{"a maintainer must allow the workflow run before the checks start", ""},
		// A marker does not turn a person's action into a step.
		{"a maintainer must add the NPM_TOKEN secret " + StepRequestMarker(HiveStepRerunCI), ""},
		// A branch name in a marker is not an ask.
		{StepRequestMarker(HiveStepOpenPRFromBranch, "branch", "fix/5-token"), HiveStepOpenPRFromBranch},
		// A step that is only mentioned is not what the report asks for.
		{"I rebased; a maintainer must decide on the OWNERS change", ""},
		{"I rebased the branch; a maintainer must review the OWNERS change", ""},
		{"re-run the failed job, then a maintainer must review the OWNERS change", ""},
		{"CI was re-run twice and the job still fails on the base branch", ""},
		// Nothing the hive does itself.
		{"waiting for the next upstream release", ""},
		{"grant the hub app contents:write on o/other", ""},
		{"", ""},
	}
	for _, tc := range cases {
		got, ok := HiveStepFor(tc.text)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("HiveStepFor(%q) = %q, %v; want %q", tc.text, got, ok, tc.want)
		}
	}
}

func TestStepRequestMarkerRoundTrips(t *testing.T) {
	marker := StepRequestMarker(HiveStepRerunCI, "run", "9876", "job", "live")
	if marker != "<!-- hive:request step=rerun-ci run=9876 job=live -->" {
		t.Fatalf("marker = %q", marker)
	}
	step, args, ok := ParseStepRequest("blocked.\n" + marker + "\n")
	if !ok || step != HiveStepRerunCI || args["run"] != "9876" || args["job"] != "live" {
		t.Fatalf("parsed %q %v %v", step, args, ok)
	}
	if branch, args, ok := ParseStepRequest(StepRequestMarker(HiveStepOpenPRFromBranch, "branch", "fix/thing")); !ok || branch != HiveStepOpenPRFromBranch || args["branch"] != "fix/thing" {
		t.Fatalf("branch request parsed %q %v %v", branch, args, ok)
	}
	// A worker may not ask for a step that is not the hive's to take for it:
	// a merge, or anything outside the closed set.
	for _, text := range []string{"<!-- hive:request step=merge -->", "<!-- hive:request step=approve-run -->", "no marker here"} {
		if _, _, ok := ParseStepRequest(text); ok {
			t.Errorf("ParseStepRequest(%q) accepted a step a worker may not ask for", text)
		}
	}
}
