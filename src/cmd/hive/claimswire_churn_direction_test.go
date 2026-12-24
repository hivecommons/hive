package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The hive's own kicks drop the churn a standing direction answered, and
// count it again once a later pull request spent the direction.
func TestChurnSinceDirection(t *testing.T) {
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	pr := github.IssuePRRecord{PRNumber: 1, State: github.PRStateMerged, PROpenedAt: at.Add(-time.Hour)}
	churn := github.IssueChurn{Repo: "org/repo", Issue: 7, Merged: []github.IssuePRRecord{pr, pr, pr}}
	store := stagelabels.NewStore("", nil)
	held := func() bool { return churnSinceDirection(store, "org/repo", 7, churn).NeedsHumanTriage() }
	if !held() {
		t.Fatal("no direction: the churn hold stands")
	}
	store.NoteDirection(stagelabels.Key("org/repo", 7), at, false)
	if held() {
		t.Fatal("a standing direction answers the pull requests opened before it")
	}
	store.NoteDirection(stagelabels.Key("org/repo", 7), at, true)
	if !held() {
		t.Fatal("a spent direction no longer answers the churn")
	}
}
