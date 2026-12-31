package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

type fakeArchivedRepos struct {
	archived  map[string]bool
	err       error
	asked     []string
	forgotten []string
}

func (f *fakeArchivedRepos) Archived(_ context.Context, owner, repo string) (bool, error) {
	f.asked = append(f.asked, owner+"/"+repo)
	return f.archived[owner+"/"+repo], f.err
}

func (f *fakeArchivedRepos) ForgetArchived(repo string) { f.forgotten = append(f.forgotten, repo) }

func TestSyncArchivedReposPausesAndResumes(t *testing.T) {
	cfg := &config.Config{Project: config.ProjectConfig{Org: "acme", Repos: []string{"widgets", "gadgets"}}}
	source := &fakeArchivedRepos{archived: map[string]bool{"acme/widgets": true}}

	syncArchivedRepos(context.Background(), cfg, source, discardLogger())
	if !cfg.IsRepoPaused("widgets") || cfg.IsRepoPaused("gadgets") {
		t.Fatalf("paused = %v, want only widgets", cfg.PausedRepoNames())
	}

	// A failed read keeps the last answer.
	source.err = errors.New("rate limited")
	syncArchivedRepos(context.Background(), cfg, source, discardLogger())
	if !cfg.IsRepoPaused("widgets") {
		t.Fatal("a failed read must not resume an archived repo")
	}

	// The paused repo is still read, so the unarchive is seen.
	source.err = nil
	source.archived = nil
	source.asked, source.forgotten = nil, nil
	archivedAdvisoryRepos.Store("widgets", struct{}{})
	t.Cleanup(func() { archivedAdvisoryRepos.Delete("widgets") })

	syncArchivedRepos(context.Background(), cfg, source, discardLogger())
	if cfg.IsRepoPaused("widgets") {
		t.Fatal("an unarchived repo must resume")
	}
	if !slices.Contains(source.asked, "acme/widgets") {
		t.Errorf("asked = %v, want the paused repo checked", source.asked)
	}
	if !slices.Contains(source.forgotten, "acme/widgets") {
		t.Errorf("forgotten = %v, want the client memo dropped", source.forgotten)
	}
	if _, ok := archivedAdvisoryRepos.Load("widgets"); ok {
		t.Error("the advisory memo must be dropped on unarchive")
	}
}
