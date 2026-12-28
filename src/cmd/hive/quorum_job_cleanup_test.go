package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
)

type fakeQuorumJobRemover struct {
	removed []string
	err     error
}

func (f fakeQuorumJobRemover) RemoveLeftoverQuorumJobs(context.Context) ([]string, error) {
	return f.removed, f.err
}

// Boot runs the cleanup unconditionally, so no test of this package may get
// the real remover.
func init() {
	newQuorumJobRemover = func() quorumJobRemover { return fakeQuorumJobRemover{} }
}

func TestLeftoverQuorumJobRemovalAuditsEachJobEvenWhenIncomplete(t *testing.T) {
	var audits []string
	audit := func(user, action, detail, agent string) {
		audits = append(audits, user+"|"+action+"|"+detail)
	}
	remover := fakeQuorumJobRemover{removed: []string{"hive-quorum-a", "hive-quorum-b"}, err: errors.New("one delete failed")}
	removeLeftoverQuorumJobs(context.Background(), remover, audit, slog.New(slog.NewTextHandler(io.Discard, nil)))
	want := []string{"hive|quorum_job_reaped|job=hive-quorum-a", "hive|quorum_job_reaped|job=hive-quorum-b"}
	if !slices.Equal(audits, want) {
		t.Fatalf("audits = %v, want %v", audits, want)
	}
}
