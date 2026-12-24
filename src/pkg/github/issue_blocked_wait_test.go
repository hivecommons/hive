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
		refs       []BlockedRef
		event      string
	}{
		{name: "the newest marker wins", body: BlockedOnMarker(repo, 1), comments: []string{BlockedOnMarker(repo, 2), "<!-- hive:blocked-on issue=acme/web#3 -->"}, refs: []BlockedRef{ref("acme/web", 3)}},
		{name: "an owner action is an event", comments: []string{BlockedOwnerMarker("the first outside report")}, event: "the first outside report"},
		{name: "an outside event with its date", comments: []string{BlockedOutsideEventMarker("the first outside report", time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC))}, event: "the first outside report (the hive checks again on 2027-01-05)"},
		{name: "a sentence names the blocker", body: "Not yet: blocked until #202 lands.", refs: []BlockedRef{ref(repo, 202)}},
		{name: "a sentence names another repository", comments: []string{"This waits on PR acme/web#9."}, refs: []BlockedRef{ref("acme/web", 9)}},
		{name: "a dormant tracker", body: "# What\nA deliberately **dormant** tracker for one event: the first request from @dana.\n", event: "A deliberately dormant tracker for one event: the first request from dana"},
		{name: "a mention of an issue is not a blocker", body: "Follow-up to #12."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReadBlockedWait(repo, tc.body, tc.comments)
			if !slices.Equal(got.Refs, tc.refs) || got.Event != tc.event {
				t.Fatalf("got %+v, want refs %v event %q", got, tc.refs, tc.event)
			}
		})
	}
}
