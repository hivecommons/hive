package github

import (
	"strings"
	"testing"
)

func TestWithDraftFirstMarker(t *testing.T) {
	body := withDraftFirstMarker("Fixes #1\n")
	if !HasDraftFirstMarker(body) || !strings.HasPrefix(body, "Fixes #1\n\n") {
		t.Fatalf("marker not appended after the body: %q", body)
	}
	if again := withDraftFirstMarker(body); again != body {
		t.Fatalf("marker appended twice: %q", again)
	}
	if got := withDraftFirstMarker(""); got != DraftFirstMarker {
		t.Fatalf("empty body = %q", got)
	}
}

func TestDraftFirstCreateOffLeavesBodyUnchanged(t *testing.T) {
	c := &Client{org: "acme"}
	if _, body := c.draftFirstCreate("widget", "Fixes #1"); body != "Fixes #1" {
		t.Fatalf("draft-first unset changed the body: %q", body)
	}
	c.SetDraftFirst(func(repo string) bool { return repo == "acme/widget" })
	if _, body := c.draftFirstCreate("gadget", "Fixes #1"); body != "Fixes #1" {
		t.Fatalf("draft-first off for the repo changed the body: %q", body)
	}
	if _, body := c.draftFirstCreate("widget", "Fixes #1"); !HasDraftFirstMarker(body) {
		t.Fatalf("draft-first repo body lacks the marker: %q", body)
	}
}

func TestSameCommit(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"abc123", "ABC123", true},
		{"abc123def", "abc123", true},
		{"abc123", "abd", false},
		{"", "abc", false},
	} {
		if got := SameCommit(tc.a, tc.b); got != tc.want {
			t.Errorf("SameCommit(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestNoteAndTakeDraftFirstRows(t *testing.T) {
	c := &Client{}
	c.noteDraftFirstRow("acme/widget", PullRequest{Number: 1})
	c.noteDraftFirstRow("acme/widget", PullRequest{Number: 2})
	if rows := c.takeDraftFirstRows("acme/widget"); len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2", rows)
	}
	if rows := c.takeDraftFirstRows("acme/widget"); len(rows) != 0 {
		t.Fatalf("rows taken twice: %+v", rows)
	}
}
