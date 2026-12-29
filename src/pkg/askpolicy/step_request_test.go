package askpolicy

import "testing"

func TestHiveStepForReadsAWorkersRequest(t *testing.T) {
	cases := []struct {
		text string
		want StepKind
	}{
		{"a maintainer must rerun ci on GitHub", StepRerunCI},
		{"needs a re-run", StepRerunCI},
		{"re-run the failed job", StepRerunCI},
		{"CI needs to be restarted", StepRerunCI},
		{"The live workflow failed once; someone has to re-trigger the workflow", StepRerunCI},
		{"the branch must be rebased and I may not push", StepRebase},
		{"update from base, then it is green", StepRebase},
		{"the hive claim is not live; branch pushed but could not open the pull request", StepOpenPRFromBranch},
		{StepRequestMarker(StepRerunCI, "run", "123"), StepRerunCI},
		// Only a person can do these, whatever else the text says.
		{"owner must create the signing certificate and add the repository secrets", ""},
		{"a person must run and record the consented real call", ""},
		{"a maintainer must approve the workflow run for this fork, then re-run ci", ""},
		{"set the API key, then rerun ci", ""},
		// Nothing the hive does itself.
		{"waiting for the next upstream release", ""},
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
	marker := StepRequestMarker(StepRerunCI, "run", "9876", "job", "live")
	if marker != "<!-- hive:request step=rerun-ci run=9876 job=live -->" {
		t.Fatalf("marker = %q", marker)
	}
	step, args, ok := ParseStepRequest("blocked.\n" + marker + "\n")
	if !ok || step != StepRerunCI || args["run"] != "9876" || args["job"] != "live" {
		t.Fatalf("parsed %q %v %v", step, args, ok)
	}
	// A worker may not ask for a step that is not the hive's to take for it:
	// a merge, or anything outside the closed set.
	for _, text := range []string{"<!-- hive:request step=merge -->", "<!-- hive:request step=approve-run -->", "no marker here"} {
		if _, _, ok := ParseStepRequest(text); ok {
			t.Errorf("ParseStepRequest(%q) accepted a step a worker may not ask for", text)
		}
	}
}
