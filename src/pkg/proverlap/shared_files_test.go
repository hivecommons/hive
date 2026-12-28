package proverlap

import (
	"reflect"
	"testing"
)

// Only paths two or more heads change are listed, the most shared first and
// then by path, each with its pull requests in order.
func TestSharedFiles(t *testing.T) {
	file := func(paths ...string) []FileChange {
		var out []FileChange
		for _, p := range paths {
			out = append(out, FileChange{Path: p})
		}
		return out
	}
	heads := []Head{
		{Number: 9, Files: file("b.go", "z.go", "only9.go", "")},
		{Number: 3, Files: file("b.go", "a.go", "z.go")},
		{Number: 5, Files: file("z.go", "a.go", "only5.go", "z.go")},
	}
	want := []SharedFile{
		{Path: "z.go", PRs: []int{3, 5, 9}},
		{Path: "a.go", PRs: []int{3, 5}},
		{Path: "b.go", PRs: []int{3, 9}},
	}
	if got := SharedFiles(heads); !reflect.DeepEqual(got, want) {
		t.Fatalf("shared files = %+v, want %+v", got, want)
	}
	if got := SharedFiles(heads[:1]); len(got) != 0 {
		t.Fatalf("one head shares %+v with itself, want nothing", got)
	}
	if got := SharedFiles(nil); len(got) != 0 {
		t.Fatalf("no heads = %+v, want nothing", got)
	}
}
