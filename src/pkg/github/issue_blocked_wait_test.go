package github

import (
	"slices"
	"testing"
	"time"
)

func TestReadBlockedWait(t *testing.T) {
	const repo = "acme/api"
	ref := func(r string, n int) BlockedRef { return BlockedRef{Repo: r, Number: n} }
	for _, tc := range []struct {
		name, body string
		comments   []string
		report     string
		refs       []BlockedRef
		event      string
	}{
		{name: "the newest marker wins", body: BlockedOnMarker(repo, 1), comments: []string{BlockedOnMarker(repo, 2), "<!-- hive:blocked-on issue=acme/web#3 -->"}, refs: []BlockedRef{ref("acme/web", 3)}},
		{name: "an owner action is an event", comments: []string{BlockedOwnerMarker("the first outside report")}, event: "the first outside report"},
		{name: "an outside event with its date", comments: []string{BlockedOutsideEventMarker("the first outside report", time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC))}, event: "the first outside report (the hive checks again on 2027-01-05)"},
		{name: "a sentence names the blocker", body: "Not yet: blocked until #202 lands.", refs: []BlockedRef{ref(repo, 202)}},
		{name: "a worker's report names the blocker", report: "This waits on PR acme/web#9", refs: []BlockedRef{ref("acme/web", 9)}},
		{name: "a worker's report is an event", report: "Upstream has not shipped an unattended mode", event: "Upstream has not shipped an unattended mode"},
		{name: "a comment is not a report", comments: []string{"The other change waits on #9."}},
		{name: "one issue under two spellings", body: "Blocked by #354. Still blocked by acme/api#354, and waiting on ACME/api#354.", refs: []BlockedRef{ref(repo, 354)}},
		{name: "an instruction about waiting is not a blocker (forager#337)", body: "**Test before you open a PR.** If your task instructions say not to wait for CI, that applies only after the PR is open. Nothing waits for CI."},
		{name: "the issue says it is blocked", body: "Notes.\nThis stays blocked until the vendor publishes the schema.", event: "This stays blocked until the vendor publishes the schema"},
		{name: "a mention of an issue is not a blocker", body: "Follow-up to #12."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReadBlockedWait(repo, tc.body, tc.comments, tc.report)
			if !slices.Equal(got.Refs, tc.refs) || got.Event != tc.event {
				t.Fatalf("got %+v, want refs %v event %q", got, tc.refs, tc.event)
			}
		})
	}
}

func TestBlockedRefSpellings(t *testing.T) {
	var w BlockedWait
	w.AddRef("acme/api", BlockedRef{Repo: "acme/api", Number: 354})
	w.AddRef("acme/api", BlockedRef{Repo: "api", Number: 354})
	if len(w.Refs) != 1 || w.Refs[0].From("acme/api") != "#354" {
		t.Fatalf("refs = %+v", w.Refs)
	}
	for _, other := range []BlockedRef{{Repo: "acme/web", Number: 354}, {Repo: "web", Number: 354}, {Repo: "other/api", Number: 354}} {
		w.AddRef("acme/api", other)
	}
	if len(w.Refs) != 3 || w.Refs[1].From("acme/api") != "acme/web#354" {
		t.Fatalf("refs = %+v, want acme/web once and other/api", w.Refs)
	}
}
