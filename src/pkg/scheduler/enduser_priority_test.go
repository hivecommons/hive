package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// An end-user customer's issue is named as such on its kick line, so the
// order the agent reads is auditable from the row alone.
func TestIssuePriorityMarkerEndUser(t *testing.T) {
	issue := github.Issue{Repo: "o/r", Number: 7, Author: "ada", AuthorIsHuman: true, EndUser: true}
	if got := issuePriorityMarker(issue); got != "[end-user]" {
		t.Fatalf("marker = %q, want [end-user]", got)
	}
	// A priority label it also carries still names its scale.
	labelled := github.Issue{Repo: "o/r", Number: 8, Author: "ada", AuthorIsHuman: true, EndUser: true,
		Labels: []string{"priority/critical-urgent"}}
	if got := issuePriorityMarker(labelled); !strings.HasPrefix(got, "[end-user, priority/critical-urgent") {
		t.Fatalf("marker = %q, want the end-user and labels", got)
	}
	// A plain human issue is unchanged.
	plain := github.Issue{Repo: "o/r", Number: 9, Author: "bob", AuthorIsHuman: true}
	if got := issuePriorityMarker(plain); got != "[human]" {
		t.Fatalf("marker = %q, want [human]", got)
	}
}

// The note the kick prints promises the order the list is in.
func TestIssuePriorityNoteNamesEndUser(t *testing.T) {
	if !strings.Contains(issuePriorityNote, "end-user") {
		t.Fatalf("issuePriorityNote must name the end-user order: %q", issuePriorityNote)
	}
}

// bundlesFirst keeps an end-user issue ahead of a work package, as it does
// for a human-filed priority-labelled issue.
func TestBundlesFirstKeepsEndUserAhead(t *testing.T) {
	if !explicitlyPrioritised(github.Issue{Number: 1, Author: "ada", AuthorIsHuman: true, EndUser: true}) {
		t.Fatal("an end-user issue must be explicitly prioritised")
	}
	if explicitlyPrioritised(github.Issue{Number: 2, Author: "bob", AuthorIsHuman: true}) {
		t.Fatal("an ordinary human issue must not be explicitly prioritised")
	}
}
