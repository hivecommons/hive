package dashboard

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/proverlap"
)

// fakeSharedFiles answers from fixed file lists and records what it was
// asked, so the test sees that only the train's members were compared.
type fakeSharedFiles struct {
	files   map[int][]string
	off     bool
	asked   map[int]string
	askedOf string
}

func (f *fakeSharedFiles) SharedFiles(repo string, heads map[int]string) ([]StageTrackerSharedFile, int, bool) {
	f.asked, f.askedOf = heads, repo
	if f.off {
		return nil, 0, false
	}
	var known []proverlap.Head
	pending := 0
	for n := range heads {
		paths, ok := f.files[n]
		if !ok {
			pending++
			continue
		}
		h := proverlap.Head{Number: n}
		for _, p := range paths {
			h.Files = append(h.Files, proverlap.FileChange{Path: p})
		}
		known = append(known, h)
	}
	shared := proverlap.SharedFiles(known)
	out := make([]StageTrackerSharedFile, len(shared))
	for i, s := range shared {
		out[i] = StageTrackerSharedFile{Path: s.Path, PRs: s.PRs}
	}
	return out, pending, true
}

// The list is made from the members of the base's line only (the front and
// the waiting tickets with an open row on that base), is ordered most shared
// first, and says how many members have no file list yet.
func TestStageTrackerAttachTrainOverlapMembersOnly(t *testing.T) {
	pr := func(n int, base string) StageTrackerItem {
		return StageTrackerItem{Kind: "pr", Repo: "acme/api", Number: n, BaseRef: base, Head: fmt.Sprintf("h%d", n)}
	}
	items := []StageTrackerItem{pr(7, "v6"), pr(8, "v6"), pr(9, "v6"), pr(20, "v6"), pr(30, "v5"), {Kind: "issue", Repo: "acme/api", Number: 8}}
	queues := []StageTrackerPreparationQueue{{Repo: "acme/api", BaseRef: "v6", State: "observed",
		Owner: &StageTrackerPreparation{Number: 7, State: "current"},
		Waiting: []StageTrackerPreparation{
			{Number: 8, State: "current"}, {Number: 9, State: "unverified"},
			{Number: 11, State: "inactive"}, // merged: no longer in the line
			{Number: 12, State: "current"},  // no open row in this payload
		}}}
	src := &fakeSharedFiles{files: map[int][]string{
		7:  {"src/b.go", "src/z.go", "only7.go"},
		8:  {"src/z.go", "src/a.go", "src/b.go"},
		20: {"src/z.go", "src/a.go"}, // open on v6, not in the line
		30: {"src/z.go"},
	}}
	modes := []StageTrackerMergeTrainMode{{Repo: "acme/api", BaseRef: "v6"}, {Repo: "acme/api", BaseRef: "v5"}}
	stageTrackerAttachTrainOverlap(modes, queues, items, src, func(r string) string { return "qualified/" + r })
	if want := map[int]string{7: "h7", 8: "h8", 9: "h9"}; !reflect.DeepEqual(src.asked, want) || src.askedOf != "qualified/acme/api" {
		t.Fatalf("compared %v of %q, want only the line's members %v of the qualified repository", src.asked, src.askedOf, want)
	}
	got := modes[0].Overlap
	want := &StageTrackerTrainOverlap{Members: 3, Pending: 1, Total: 2, Files: []StageTrackerSharedFile{
		{Path: "src/b.go", PRs: []int{7, 8}}, {Path: "src/z.go", PRs: []int{7, 8}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("v6 overlap = %+v, want %+v", got, want)
	}
	if modes[1].Overlap != nil {
		t.Fatalf("v5 overlap = %+v, want none: it has no line", modes[1].Overlap)
	}
	// The comparison switched off, or no source at all: nothing is claimed.
	off := []StageTrackerMergeTrainMode{{Repo: "acme/api", BaseRef: "v6"}}
	stageTrackerAttachTrainOverlap(off, queues, items, &fakeSharedFiles{off: true}, nil)
	stageTrackerAttachTrainOverlap(off, queues, items, nil, nil)
	if off[0].Overlap != nil {
		t.Fatalf("overlap with the comparison off = %+v, want none", off[0].Overlap)
	}
}

// The list is cut at the cap and keeps the full count; no shared file is an
// empty list, not an absent one, so the page can say "none"; and the cap
// bounds the bytes a base adds.
func TestMergeTrainOverlapOfCap(t *testing.T) {
	var files []StageTrackerSharedFile
	for i := 0; i < mergeTrainOverlapFilesShown+7; i++ {
		files = append(files, StageTrackerSharedFile{Path: fmt.Sprintf("src/pkg/dashboard/some_long_file_name_for_the_test_%03d.go", i), PRs: []int{27606, 27637}})
	}
	o := mergeTrainOverlapOf(files, 8, 0)
	if len(o.Files) != mergeTrainOverlapFilesShown || o.Total != mergeTrainOverlapFilesShown+7 || o.Files[0].Path != files[0].Path {
		t.Fatalf("overlap = %d files of total %d, want the first %d of %d", len(o.Files), o.Total, mergeTrainOverlapFilesShown, mergeTrainOverlapFilesShown+7)
	}
	const mostBytesPerBase = 3 * 1024
	if body, err := json.Marshal(o); err != nil || len(body) > mostBytesPerBase {
		t.Fatalf("a full list is %d bytes (err %v), want at most %d", len(body), err, mostBytesPerBase)
	}
	none := mergeTrainOverlapOf(nil, 2, 0)
	if body, _ := json.Marshal(none); string(body) != `{"members":2,"total":0,"files":[]}` {
		t.Fatalf("no shared file marshals as %s, want an empty list", body)
	}
}
