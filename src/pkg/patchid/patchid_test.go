package patchid

import (
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func file(patch string) []*gh.CommitFile {
	return []*gh.CommitFile{{Filename: gh.Ptr("main.go"), Status: gh.Ptr("modified"), Patch: gh.Ptr(patch)}}
}

func TestFromFiles(t *testing.T) {
	base, ok := FromFiles(file("@@ -10,3 +10,4 @@ func main() {\n \tx := 1\n+\ty := 2\n-\tz := 3\n }"))
	if !ok {
		t.Fatal("a readable patch produced no patch-id")
	}
	if got, ok := FromFiles(file("@@ -14,3 +14,4 @@ func main() {\n \tw := 0\n+\ty  :=  2\n-\tz := 3\n }")); !ok || got != base {
		t.Error("shifted line numbers, context or whitespace changed the patch-id")
	}
	if got, _ := FromFiles(file("@@ -10,3 +10,4 @@ func main() {\n \tx := 1\n+\ty := 4\n-\tz := 3\n }")); got == base {
		t.Error("a different change kept the patch-id")
	}
	if _, ok := FromFiles([]*gh.CommitFile{{Filename: gh.Ptr("big.bin"), Status: gh.Ptr("modified"), Changes: gh.Ptr(5)}}); ok {
		t.Error("a file without a patch or blob SHA produced a patch-id")
	}
	if _, ok := FromFiles(make([]*gh.CommitFile, maxFiles)); ok {
		t.Error("a possibly truncated file list produced a patch-id")
	}
}

// A file GitHub sends without a patch is compared by its blob: a binary
// change is the same change only with the same resulting blob, and a pure
// rename with nothing changed stays digestable even without a blob SHA,
// rather than making the whole commit impossible to compare.
func TestFromFilesWithoutPatch(t *testing.T) {
	blob := func(sha string) []*gh.CommitFile {
		return []*gh.CommitFile{{Filename: gh.Ptr("logo.png"), Status: gh.Ptr("modified"), SHA: gh.Ptr(sha), Changes: gh.Ptr(0)}}
	}
	same, ok := FromFiles(blob("b1"))
	if !ok {
		t.Fatal("a binary file with a blob SHA produced no patch-id")
	}
	if again, _ := FromFiles(blob("b1")); again != same {
		t.Error("the same blob changed the patch-id")
	}
	if other, _ := FromFiles(blob("b2")); other == same {
		t.Error("a different blob kept the patch-id")
	}
	rename := func(to string) []*gh.CommitFile {
		return []*gh.CommitFile{{Filename: gh.Ptr(to), PreviousFilename: gh.Ptr("old.go"), Status: gh.Ptr("renamed"), Changes: gh.Ptr(0)}}
	}
	moved, ok := FromFiles(rename("new.go"))
	if !ok {
		t.Fatal("a pure rename without a blob SHA produced no patch-id")
	}
	if elsewhere, _ := FromFiles(rename("other.go")); elsewhere == moved {
		t.Error("a rename to another name kept the patch-id")
	}
}
