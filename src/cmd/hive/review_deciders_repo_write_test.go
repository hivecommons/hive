package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// fakeRepoWriters answers ReviewRepoWriter from a fixed table keyed by
// "owner/repo login" (lower-cased); a missing key is an unknown read.
type fakeRepoWriters map[string]bool

func (f fakeRepoWriters) ReviewRepoWriter(_ context.Context, repo, login string) (bool, bool) {
	w, ok := f[strings.ToLower(repo+" "+login)]
	return w, ok
}

func decidersTestConfig() *config.Config {
	return &config.Config{Dashboard: config.DashboardConfig{AuthorizedUsers: []string{
		"github:clubanderson:owner", "github:castrojo:owner", "github:hanthor:merger", "github:dtg01100:read",
	}}}
}

// A dashboard owner with only read on the PR's repository is not addressed a
// HUMAN DECISION NEEDED line (hivecommons/hive#22716).
func TestReviewDecidersFor_DashboardOwnerWithReadOnRepoExcluded(t *testing.T) {
	perms := fakeRepoWriters{
		"projectbluefin/chairlift clubanderson": false, // GitHub: read
		"projectbluefin/chairlift castrojo":     true,
		"projectbluefin/chairlift hanthor":      true,
	}
	_, deciders := reviewDecidersFor(context.Background(), decidersTestConfig(), perms, "projectbluefin/chairlift", "dtg01100")
	if slices.Contains(deciders, "clubanderson") {
		t.Fatalf("deciders = %v: a dashboard owner with read on the repo must not be addressed", deciders)
	}
	if !slices.Contains(deciders, "castrojo") {
		t.Fatalf("deciders = %v: a dashboard owner who can write to the repo was dropped", deciders)
	}
}

// A repo writer with dashboard role merger stays a decider.
func TestReviewDecidersFor_RepoWriterMergerIncluded(t *testing.T) {
	perms := fakeRepoWriters{"projectbluefin/chairlift hanthor": true}
	_, deciders := reviewDecidersFor(context.Background(), decidersTestConfig(), perms, "projectbluefin/chairlift", "dtg01100")
	if !slices.Equal(deciders, []string{"hanthor"}) {
		t.Fatalf("deciders = %v, want [hanthor]", deciders)
	}
}

// An unknown permission (no reader, failed read, another forge) never
// produces an @-mention, and a merger author who cannot write to the repo is
// not the decider either.
func TestReviewDecidersFor_UnknownPermissionAndAuthor(t *testing.T) {
	cfg := decidersTestConfig()
	if can, deciders := reviewDecidersFor(context.Background(), cfg, nil, "projectbluefin/chairlift", "castrojo"); can || len(deciders) != 0 {
		t.Fatalf("no reader: authorCanDecide=%v deciders=%v, want false and none", can, deciders)
	}
	perms := fakeRepoWriters{"projectbluefin/chairlift clubanderson": false}
	if can, _ := reviewDecidersFor(context.Background(), cfg, perms, "projectbluefin/chairlift", "clubanderson"); can {
		t.Fatal("a dashboard owner author with read on the repo was treated as the decider")
	}
	perms["projectbluefin/chairlift castrojo"] = true
	if can, _ := reviewDecidersFor(context.Background(), cfg, perms, "projectbluefin/chairlift", "@castrojo"); !can {
		t.Fatal("a dashboard owner author who can write to the repo was not treated as the decider")
	}
}
