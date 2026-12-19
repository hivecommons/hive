package github

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/sentinel"
	"github.com/hivecommons/hive/pkg/writeback"
)

func TestSentinelMarkerBodyDigestSeparatesChangedHeads(t *testing.T) {
	d := DecideSentinelAction("sentinel-alert", SentinelAuthorTrust{}, false)
	findings := []sentinel.Finding{{Rule: sentinel.RuleSensitivePath, Summary: "changes 1 sensitive path(s)", Paths: []string{"Justfile"}}}
	filesA := []sentinel.File{{Path: "Justfile", Status: "modified", Patch: "@@ -1 +1 @@\n-a\n+b\n"}}
	filesB := []sentinel.File{{Path: "Justfile", Status: "modified", Patch: "@@ -1 +1 @@\n-a\n+c\n"}}
	a, digestA := sentinelMarkerBody(d, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "eve", findings, filesA, 0, "")
	b, digestB := sentinelMarkerBody(d, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "eve", findings, filesB, 0, "")
	same, digestSame := sentinelMarkerBody(d, "cccccccccccccccccccccccccccccccccccccccc", "eve", findings, filesA, 0, "")
	if digestA == "" || sentinelCommentDigest(a) != digestA || sentinelCommentDigest(b) != digestB {
		t.Fatalf("each body must carry its own digest: a=%q b=%q", digestA, digestB)
	}
	if writeback.SameItemHash(a) == writeback.SameItemHash(b) {
		t.Fatal("heads whose flagged changes differ must not dedupe as the same comment")
	}
	if digestSame != digestA || writeback.SameItemHash(same) != writeback.SameItemHash(a) {
		t.Fatal("heads whose flagged changes are the same must share the digest")
	}
	if adopted, _ := sentinelMarkerBody(d, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "hive[bot]", findings, filesA, 25206, "Karibhou"); !strings.Contains(adopted, sentinelAdoptedNote(25206, "Karibhou")) {
		t.Fatal("an adopted PR's marker must carry the adopted note")
	}
}
