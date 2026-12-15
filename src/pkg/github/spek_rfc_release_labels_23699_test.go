package github

import (
	"testing"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

// A released RFC's children get the labels its publish asked for (the
// spek:labels block) that the repository still has, spelled the
// repository's way; never the RFC's own approval label, and never a
// requested label the repository has since deleted (hivecommons/hive#23699).
func TestReleaseSpekRFCs_ChildrenGetThePublishLabels(t *testing.T) {
	s := newSpekReleaseServer(t)
	block, err := spekmarker.FormatLabels([]string{"v6", "gone", "hold"})
	if err != nil {
		t.Fatal(err)
	}
	s.repoLabels = []string{"V6", HumanAckLabel, "hold"}
	s.add(spekFakeIssue{Number: spekReleaseRFC, Title: "[dashboard] RFC: Diamond", Body: diamondRFCBody(t) + "\n\n" + block, Labels: []string{"V6", HumanAckLabel}})
	c := newSpekReleaseClient(t, s)

	res := runSpekRelease(t, c, HumanAckLabel)
	if res.Filed != 4 || res.Errors != 0 {
		t.Fatalf("result = %+v, want 4 filed, no errors", res)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.created {
		labels := s.issues[n].Labels
		if !hasLabelFoldName(labels, "V6") {
			t.Errorf("child #%d labels = %v, want the publish's V6", n, labels)
		}
		for _, never := range []string{HumanAckLabel, "gone", "hold"} {
			if hasLabelFoldName(labels, never) {
				t.Errorf("child #%d labels = %v, must not carry %q", n, labels, never)
			}
		}
	}
}

// An RFC published before the block existed files its children with no
// publish labels and reads no repository labels.
func TestReleaseSpekRFCs_NoLabelsBlockFilesUnlabelled(t *testing.T) {
	s := newSpekReleaseServer(t)
	s.repoLabels = []string{"v6"}
	s.add(spekFakeIssue{Number: spekReleaseRFC, Title: "[dashboard] RFC: Diamond", Body: diamondRFCBody(t), Labels: []string{"v6", HumanAckLabel}})
	c := newSpekReleaseClient(t, s)

	if res := runSpekRelease(t, c, HumanAckLabel); res.Filed != 4 || res.Errors != 0 {
		t.Fatalf("result = %+v, want 4 filed, no errors", res)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.created {
		if hasLabelFoldName(s.issues[n].Labels, "v6") || hasLabelFoldName(s.issues[n].Labels, HumanAckLabel) {
			t.Errorf("child #%d labels = %v, want no label copied from the RFC", n, s.issues[n].Labels)
		}
	}
}
