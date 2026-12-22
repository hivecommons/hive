package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// withVerifiedReviewBundle is the bridge from the verified review evidence
// bundle to the stage engine: a complete changes_requested bundle reaches
// the lane's verdict even while review-verdicts.json still reads as awaiting
// (hivecommons/hive#25460). A partial bundle adds nothing, and a bundle for
// another head never claims this one.
func TestWithVerifiedReviewBundleReadsTheHeadsEvidence(t *testing.T) {
	root := t.TempDir()
	old := github.ReviewEvidenceRoot
	github.ReviewEvidenceRoot = root
	t.Cleanup(func() { github.ReviewEvidenceRoot = old })

	perspectives := []string{"correctness", "security", "intent-alignment", "style", "docs-currency"}
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	write := func(head string, reported int, edits map[string]string) {
		t.Helper()
		b := &evidence.Bundle{
			SchemaVersion: evidence.SchemaVersion,
			ID:            evidence.BundleID("acme/widget", 25460, head),
			Repo:          "acme/widget", Number: 25460, HeadSHA: head, BaseSHA: "base",
			Author:    evidence.Author{Login: "clubanderson", Kind: evidence.AuthorHuman},
			CreatedAt: at, UpdatedAt: at,
			Policy: evidence.Policy{Perspectives: perspectives},
		}
		for i, p := range perspectives {
			if i >= reported {
				continue
			}
			v := "approve"
			if o, ok := edits[p]; ok {
				v = o
			}
			b.Verdicts = append(b.Verdicts, evidence.Verdict{Perspective: p, Verdict: v, RecordedAt: at})
		}
		hash, err := evidence.Hash(b)
		if err != nil {
			t.Fatal(err)
		}
		b.Hash = hash
		data, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		path := github.ReviewEvidencePath(root, "acme/widget", 25460, head)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("head25460", 5, map[string]string{"style": "changes_requested"})
	write("partial", 3, map[string]string{"style": "changes_requested"})

	cfg := &config.Config{}
	got := withVerifiedReviewBundle(cfg, "acme/widget", 25460, "head25460", automerge.ContributorLaneVerdict{Configured: true})
	if got.VerifiedBundleHead != "head25460" || !got.VerifiedBundleComplete || got.VerifiedBundleVerdict != "changes_requested" {
		t.Fatalf("complete bundle = %+v", got)
	}
	if partial := withVerifiedReviewBundle(cfg, "acme/widget", 25460, "partial", automerge.ContributorLaneVerdict{Configured: true}); partial.VerifiedBundleComplete || partial.VerifiedBundleVerdict != "" {
		t.Fatalf("partial bundle = %+v, want no advance", partial)
	}
	if stale := withVerifiedReviewBundle(cfg, "acme/widget", 25460, "newhead", automerge.ContributorLaneVerdict{Configured: true}); stale.VerifiedBundleComplete || stale.VerifiedBundleHead != "" {
		t.Fatalf("missing bundle for the new head = %+v, want none", stale)
	}
}
