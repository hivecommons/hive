package github

import "testing"

// The titles the dashboard publish files for each kind (hivecommons/hive#23706)
// read as the stage engine needs: an unapproved RFC is held for discussion,
// a released feature with its labels is not.
func TestSpekPublishTitlesDiscussionSignal(t *testing.T) {
	if got := issueDiscussionSignal(nil, "[spektacular] RFC: Add export"); got == "" {
		t.Error("an RFC published as `[spektacular] RFC: Add export` is not held for discussion")
	}
	if got := issueDiscussionSignal([]string{"kind/feature", "triage/accepted"}, "[spektacular] Add export"); got != "" {
		t.Errorf("a feature published as `[spektacular] Add export` reads as a discussion (%q)", got)
	}
	if !isRFCTitle("[spektacular] [RFC] Add export") {
		t.Error("`[spektacular] [RFC] Add export` does not read as an RFC")
	}
}
