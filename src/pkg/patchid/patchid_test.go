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
