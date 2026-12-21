package main

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
)

// fakeMergedForge is a forge.Forge whose only working read is
// RecentlyMergedPulls; everything else the Forge interface needs is a stub.
type fakeMergedForge struct {
	pulls []forge.MergedPull
}

func (f fakeMergedForge) CreateIssueComment(context.Context, string, int, string) error { return nil }
func (f fakeMergedForge) AddLabels(context.Context, string, int, []string) error        { return nil }
func (f fakeMergedForge) Kind() forge.Kind                                              { return forge.KindForgejo }
func (f fakeMergedForge) GetRepo(context.Context, string) (*forge.Repo, error)          { return nil, nil }
func (f fakeMergedForge) ListOpenIssues(context.Context, string) ([]forge.Issue, error) {
	return nil, nil
}
func (f fakeMergedForge) ListOpenChangeRequests(context.Context, string) ([]forge.ChangeRequest, error) {
	return nil, nil
}
func (f fakeMergedForge) RemoveLabel(context.Context, string, int, string) error { return nil }
func (f fakeMergedForge) SetHold(context.Context, string, int, bool) error       { return nil }
func (f fakeMergedForge) RecentlyMergedPulls(_ context.Context, _ string, _ int) ([]forge.MergedPull, error) {
	return f.pulls, nil
}

// forgeWithoutMergedList stands in for a plain Gitea adapter: it implements
// forge.Forge but not RecentlyMergedPulls, so the lister must answer empty
// rather than call anything.
type forgeWithoutMergedList struct{}

func (f forgeWithoutMergedList) CreateIssueComment(context.Context, string, int, string) error {
	return nil
}
func (f forgeWithoutMergedList) AddLabels(context.Context, string, int, []string) error { return nil }
func (f forgeWithoutMergedList) Kind() forge.Kind                                       { return forge.KindGitea }
func (f forgeWithoutMergedList) GetRepo(context.Context, string) (*forge.Repo, error) {
	return nil, nil
}
func (f forgeWithoutMergedList) ListOpenIssues(context.Context, string) ([]forge.Issue, error) {
	return nil, nil
}
func (f forgeWithoutMergedList) ListOpenChangeRequests(context.Context, string) ([]forge.ChangeRequest, error) {
	return nil, nil
}
func (f forgeWithoutMergedList) RemoveLabel(context.Context, string, int, string) error { return nil }
func (f forgeWithoutMergedList) SetHold(context.Context, string, int, bool) error       { return nil }

func TestForgeClosedListerMapsMergedPulls(t *testing.T) {
	old := forgeMergedListerForRepo
	forgeMergedListerForRepo = func(*config.Config, string) (forge.Forge, error) {
		return fakeMergedForge{pulls: []forge.MergedPull{
			{Number: 94, Author: "octocat", Title: "fix: by a person", MergedAt: closedListerNow.Add(-time.Minute), URL: "https://forge.example.com/o/r/pulls/94"},
			{Number: 91, Author: "octocat", Title: "fix: last pass's news", MergedAt: closedListerNow.Add(-2 * time.Hour)},
		}}, nil
	}
	t.Cleanup(func() { forgeMergedListerForRepo = old })

	snaps, err := forgeClosedLister(&config.Config{})(context.Background(), "o/r", closedListerNow.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 {
		t.Fatalf("snaps = %+v, want only the merge inside the window", snaps)
	}
	got := snaps[0]
	if got.Repo != "o/r" || got.Number != 94 || !got.IsPR || got.State != "closed" || !got.Merged {
		t.Errorf("snapshot identity = %+v", got)
	}
	if got.Title != "fix: by a person" || got.Author != "octocat" || got.URL != "https://forge.example.com/o/r/pulls/94" {
		t.Errorf("snapshot provenance = %+v", got)
	}
	if !got.MergedAt.Equal(closedListerNow.Add(-time.Minute)) || !got.UpdatedAt.Equal(closedListerNow.Add(-time.Minute)) {
		t.Errorf("snapshot times = %+v", got)
	}
}

func TestForgeClosedListerSkipsForgesWithoutTheRead(t *testing.T) {
	old := forgeMergedListerForRepo
	forgeMergedListerForRepo = func(*config.Config, string) (forge.Forge, error) {
		return forgeWithoutMergedList{}, nil
	}
	t.Cleanup(func() { forgeMergedListerForRepo = old })

	snaps, err := forgeClosedLister(&config.Config{})(context.Background(), "o/r", closedListerNow.Add(-time.Hour))
	if err != nil {
		t.Fatalf("a forge without the read is an empty answer, not an error: %v", err)
	}
	if len(snaps) != 0 {
		t.Fatalf("snaps = %+v, want none", snaps)
	}
}

// closedListerNow pins the test's clock.
var closedListerNow = time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC)
