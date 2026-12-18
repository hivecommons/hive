package github

// Tests for the sentinel release-feedback loop (hivecommons/hive#22246):
// a maintainer release of a sentinel hold records the (path, change-shape)
// pair of every refinable flagged path with the head and the releasing
// maintainer, the seed corpus is always present, recording changes no
// alert decision, and behavior-class detections are never recorded.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/sentinel"
)

// releaseScriptsOnlyPatch is the discord/package.json change from
// hivecommons/hive#22173 (see pkg/sentinel/release_shape_test.go), with
// the hunk's trailing context trimmed to the lines shown.
const releaseScriptsOnlyPatch = "@@ -4,5 +4,6 @@\n" +
	"   \"description\": \"Discord bot for Hive pipeline agent interaction\",\n" +
	"   \"main\": \"bot.js\",\n" +
	"   \"scripts\": {\n" +
	"-    \"start\": \"node bot.js\"\n" +
	"+    \"start\": \"node bot.js\",\n" +
	"+    \"test\": \"node --test\"\n" +
	"   },\n"

// releaseFixture is the clearance-on-newer-head shape from
// TestSweepSentinelClearanceOnNewerHeadIsHonoured: the alert and marker
// are for head hA, the PR moved to hB, and a human removed the label with
// hB already in place.
func releaseFixture(files map[int][]map[string]any) *sentinelFixture {
	alertA := SentinelComment(DecideSentinelAction("sentinel-alert", SentinelAuthorTrust{}, false), "hA", "eve",
		[]sentinel.Finding{{Rule: sentinel.RuleSensitivePath, Summary: "sensitive", Paths: releaseFixturePaths(files)}})
	return &sentinelFixture{
		prs:          []map[string]any{sentinelPR(9, "eve", "hB")},
		files:        files,
		labelExists:  true,
		comments:     map[int][]string{9: {alertA}},
		commentUsers: map[int][]string{9: {"hive[bot]"}},
		timeline: map[int][]map[string]any{9: {
			sentinelTimelineLabel("labeled", "hive[bot]", "Bot", "2026-10-22T01:00:00Z"),
			sentinelTimelineForcePush("hB", "2026-10-22T06:25:30Z"),
			sentinelTimelineLabel("unlabeled", "danathar", "User", "2026-10-22T18:19:00Z"),
		}},
	}
}

// releaseFixturePaths names the files the alert comment lists.
func releaseFixturePaths(files map[int][]map[string]any) []string {
	var out []string
	for _, f := range files[9] {
		out = append(out, f["filename"].(string))
	}
	return out
}

// A release records the (path, shape) pair with the head and the releasing
// maintainer (#22246). The hunk-aware rule merged in #22243 keeps
// scripts-only package.json changes from raising a hold at all, so a live
// sweep no longer meets this shape; noteSentinelRelease is exercised
// directly with the finding set a pre-#22243 hold carried (which is also
// exactly what the seed corpus records).
func TestNoteSentinelReleaseRecordsPathShapeHeadAndMaintainer(t *testing.T) {
	srv := newSentinelServer(t, &sentinelFixture{})
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"o/r"})
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	pr := &gh.PullRequest{Number: gh.Ptr(9)}
	findings := []sentinel.Finding{{
		Rule:  sentinel.RuleSensitivePath,
		Paths: []string{"discord/package.json"},
	}}
	files := []sentinel.File{{
		Path: "discord/package.json", Status: "modified",
		Additions: 2, Deletions: 1, Patch: releaseScriptsOnlyPatch,
	}}
	records := c.noteSentinelRelease("o/r", pr, findings, files, "hB", "danathar", at)
	if len(records) != 1 {
		t.Fatalf("records=%+v", records)
	}
	rec := records[0]
	if rec.Repo != "o/r" || rec.Number != 9 || rec.Head != "hB" || rec.Path != "discord/package.json" ||
		rec.Shape != sentinel.ShapePackageJSONScriptsOnly || rec.ReleasedBy != "danathar" || !rec.At.Equal(at) {
		t.Fatalf("record=%+v", rec)
	}
	// The record sits next to the seeds in the corpus.
	all := c.SentinelReleaseRecords()
	if len(all) != 3 {
		t.Fatalf("records=%+v", all)
	}
	if all[2] != rec {
		t.Fatalf("the release record must follow the seeds: %+v", all)
	}

	// Behavior-class findings and shapeless paths record nothing: a
	// permissions widening has no normalized shape, and paths that are not
	// the refined file kinds never match.
	behavior := []sentinel.Finding{
		{Rule: sentinel.RuleSensitivePath, Paths: []string{".github/workflows/ci.yml"}},
		{Rule: sentinel.RulePermissionEscalation, Paths: []string{".github/workflows/ci.yml"}},
	}
	behaviorFiles := []sentinel.File{{
		Path: ".github/workflows/ci.yml", Status: "modified",
		Patch: "@@ -10,3 +10,4 @@ jobs:\n jobs:\n   test:\n+    permissions: write-all\n   steps:\n",
	}}
	if got := c.noteSentinelRelease("o/r", pr, behavior, behaviorFiles, "hB", "danathar", at); len(got) != 0 {
		t.Fatalf("behavior-class detections must record nothing: %+v", got)
	}
	if all := c.SentinelReleaseRecords(); len(all) != 3 {
		t.Fatalf("corpus must hold only the seeds and the one release: %+v", all)
	}
}

// A sweep-level release changes no alert decision and is observed quietly:
// the hold on the permissions widening is released (label absent, marker
// rewritten as the cleared alert), the event names the maintainer, and
// nothing is recorded because the change has no refinable shape. With the
// hunk-aware rule of #22243 merged, holds that still fire are exactly the
// non-benign ones, so behavior-class releases are what a live sweep
// observes.
func TestSweepSentinelReleaseOfBehaviorClassNotRecorded(t *testing.T) {
	f := releaseFixture(map[int][]map[string]any{9: {{
		"filename": ".github/workflows/ci.yml", "status": "modified", "additions": 1, "deletions": 0,
		"patch": "@@ -10,3 +10,4 @@ jobs:\n jobs:\n   test:\n+    permissions: write-all\n   steps:\n",
	}}})
	srv := newSentinelServer(t, f)
	defer srv.Close()
	var audited []SentinelSweepEvent
	c := newTestClient(t, srv, "o", []string{"o/r"})
	c.SetAppBotLogin("hive[bot]")
	res, err := c.SweepSentinel(context.Background(), defaultSentinelOpts(func(e SentinelSweepEvent) { audited = append(audited, e) }))
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Released) != 1 || len(res.Released[0].ReleaseRecords) != 0 {
		t.Fatalf("behavior-class release must record nothing: %+v", res.Released)
	}
	ev := res.Released[0]
	if !ev.Released || ev.ReleasedBy != "danathar" || ev.HeadSHA != "hB" || ev.Number != 9 {
		t.Fatalf("event=%+v", ev)
	}
	if len(audited) != 1 || !audited[0].Released {
		t.Fatalf("audit=%+v", audited)
	}
	// The release changed no alert decision: no label re-applied, no new
	// alert comment, the marker rewritten as the cleared alert for hB.
	if got := f.labels[9]; len(got) != 0 {
		t.Fatalf("label re-applied after the release: %v", got)
	}
	if len(f.comments[9]) != 1 {
		t.Fatalf("comments=%v", f.comments[9])
	}
	if got := c.SentinelReleaseRecords(); len(got) != 2 {
		t.Fatalf("corpus must hold only the seeds: %+v", got)
	}

	// A second pass with a fresh client (the restart case) does not
	// duplicate anything and stays quiet.
	c2 := newTestClient(t, srv, "o", []string{"o/r"})
	c2.SetAppBotLogin("hive[bot]")
	res, err = c2.SweepSentinel(context.Background(), defaultSentinelOpts(nil))
	if err != nil || len(res.Released) != 1 || len(res.Flagged) != 0 {
		t.Fatalf("second pass must observe the release quietly: res=%+v err=%v", res, err)
	}
	if got := c2.SentinelReleaseRecords(); len(got) != 2 {
		t.Fatalf("records after the second pass=%+v", got)
	}
}

// The seed corpus (#22246): the two releases cited in #22233 are always
// present, with the head SHA and the releasing maintainer.
func TestSentinelReleaseSeedsPresent(t *testing.T) {
	srv := newSentinelServer(t, &sentinelFixture{})
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"o/r"})
	records := c.SentinelReleaseRecords()
	if len(records) != 2 {
		t.Fatalf("seed records=%+v", records)
	}
	hive, pluk := records[0], records[1]
	if hive.Repo != "hivecommons/hive" || hive.Number != 22173 || hive.Head != "c01691d6fc7cd6ade2c7aeed18bb4bb15868e029" ||
		hive.Path != "discord/package.json" || hive.Shape != sentinel.ShapePackageJSONScriptsOnly || hive.ReleasedBy == "" {
		t.Fatalf("hive seed=%+v", hive)
	}
	if pluk.Repo != "hivecommons/pluk" || pluk.Number != 542 || pluk.Head != "7d0c621c2bd1f8d4c1c272f68e4006ca4c37a01e" ||
		pluk.Path != ".github/workflows/mutation.yml" || pluk.Shape != sentinel.ShapeWorkflowNonPermission || pluk.ReleasedBy == "" {
		t.Fatalf("pluk seed=%+v", pluk)
	}
}

// The corpus and the dismissals persist across a restart through
// SetSentinelReleasesPath, and the seeds are re-added to a state file
// written before they existed.
func TestSentinelReleasesPersistAcrossRestart(t *testing.T) {
	srv := newSentinelServer(t, &sentinelFixture{})
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "sentinel-releases.json")

	c := newTestClient(t, srv, "o", []string{"o/r"})
	c.SetSentinelReleasesPath(path)
	c.RecordSentinelRelease(SentinelReleaseRecord{
		Repo: "myorg/repo1", Number: 5, Head: "ff003", Path: "discord/package.json",
		Shape: sentinel.ShapePackageJSONScriptsOnly, ReleasedBy: "danathar",
		At: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC),
	})
	c.DismissSentinelRefinement(".github/workflows/mutation.yml", sentinel.ShapeWorkflowNonPermission, "clubanderson")
	if got := c.SentinelReleaseRecords(); len(got) != 3 {
		t.Fatalf("records before restart=%+v", got)
	}

	// A state file the seeds predate still opens with them.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("state file: %v", err)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("state json: %v", err)
	}

	c2 := newTestClient(t, srv, "o", []string{"o/r"})
	c2.SetSentinelReleasesPath(path)
	records := c2.SentinelReleaseRecords()
	if len(records) != 3 {
		t.Fatalf("records after restart=%+v", records)
	}
	found := false
	for _, r := range records {
		if r.Path == "discord/package.json" && r.Repo == "myorg/repo1" && r.Head == "ff003" {
			found = true
		}
	}
	if !found {
		t.Fatalf("recorded release lost across restart: %+v", records)
	}
	dismissed := c2.SentinelRefinementDismissals()
	if len(dismissed) != 1 || dismissed[0].Path != ".github/workflows/mutation.yml" || dismissed[0].Shape != sentinel.ShapeWorkflowNonPermission {
		t.Fatalf("dismissals after restart=%+v", dismissed)
	}
}
