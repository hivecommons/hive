package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func TestHeldDuplicateIsNotKeptUpToDate(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Org = "o"
	held := []github.PullRequest{{Repo: "r", Number: 1, Labels: []string{"hold"}}, {Repo: "r", Number: 2, Labels: []string{github.DuplicatePRLabel}}}
	got := heldOutsideCIPressure(cfg, held, nil)
	if len(got) != 1 || got[0].Number != 1 {
		t.Fatalf("refresh list = %+v, want only the ordinary held PR", got)
	}
}
