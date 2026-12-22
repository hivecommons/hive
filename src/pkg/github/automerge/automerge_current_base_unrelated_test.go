package automerge

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// hivecommons/hive#26258 rule 5: a refresh that cannot matter is skipped.
// Behind the default-off auto_merge.current_base_skip_unrelated, and only
// where GitHub itself does not require up-to-date branches, a head behind
// only by commits that provably touch no file the pull request changes
// counts as current. The risk bounds hold: a delta that touches the PR's
// files or any build or dependency file refreshes, a delta deeper than the
// commit bound refreshes, and the setting off refreshes as before.
func TestCurrentBaseGateSkipsUnrelatedBaseDelta(t *testing.T) {
	for _, tc := range []struct {
		name           string
		skipUnrelated  bool
		mergeableState string
		delta          []*gh.CommitFile
		deltaCommits   int
		wantCurrent    bool
	}{
		{name: "unrelated delta is treated as current", skipUnrelated: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("other.go")}}, wantCurrent: true},
		{name: "delta touching the pull request's file refreshes", skipUnrelated: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("file2.go")}}},
		{name: "delta touching a build file refreshes", skipUnrelated: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("go.mod")}}},
		{name: "delta touching a workflow refreshes", skipUnrelated: true, delta: []*gh.CommitFile{{Filename: gh.Ptr(".github/workflows/ci.yml")}}},
		{name: "delta past the commit bound refreshes", skipUnrelated: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("other.go")}}, deltaCommits: unrelatedDeltaMaxCommits + 1},
		{name: "setting off refreshes", delta: []*gh.CommitFile{{Filename: gh.Ptr("other.go")}}},
		{name: "a base GitHub requires current refreshes", skipUnrelated: true, mergeableState: "behind", delta: []*gh.CommitFile{{Filename: gh.Ptr("other.go")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, srv := newPreparationAPI(t)
			c := preparationEngine(srv.URL, NewBasePreparationStore(""))
			var logs bytes.Buffer
			c.logger = slog.New(slog.NewTextHandler(&logs, nil))
			c.currentBaseSkipUnrelated = func() bool { return tc.skipUnrelated }
			if tc.mergeableState != "" {
				api.prs[2].MergeableState = gh.Ptr(tc.mergeableState)
			}
			if tc.delta != nil {
				api.baseDelta["mb1...main"] = tc.delta
			}
			if tc.deltaCommits != 0 {
				api.baseDeltaCommits["mb1...main"] = tc.deltaCommits
			}
			ev, reason, stop, err := c.currentBaseGate(context.Background(), "acme/widget", "acme", "widget", 2, "main", "head2", true, "behind", api.prs[2])
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantCurrent {
				if stop || reason != "" || ev.BranchUpdated || api.updates[2] != 0 {
					t.Fatalf("unrelated delta refreshed anyway: stop=%v reason=%q updated=%v", stop, reason, api.updates[2])
				}
				if !strings.Contains(logs.String(), currentBaseUnrelatedDeltaReason) {
					t.Fatalf("skip not logged:\n%s", logs.String())
				}
				return
			}
			if !stop || !ev.BranchUpdated || api.updates[2] != 1 {
				t.Fatalf("the head must refresh: stop=%v reason=%q event=%+v updates=%v", stop, reason, ev, api.updates[2])
			}
		})
	}
}

// The build/dependency bound is deliberately broad: the manifests,
// lockfiles, build entry points and workflow trees a base delta may never
// touch for the skip, while ordinary source paths outside the delta stay
// skippable.
func TestIsBuildOrDependencyPath(t *testing.T) {
	for path, want := range map[string]bool{
		"go.mod": true, "package-lock.json": true, "Cargo.lock": true, "Makefile": true,
		"build.gradle": true, "build.gradle.kts": true, "Dockerfile": true,
		".github/workflows/ci.yml": true, "vendor/golang.org/x/foo/foo.go": true,
		"sub/go.mod": false, "src/foo.go": false, "docs/guide.md": false,
		"": false, "../go.mod": false,
	} {
		if got := isBuildOrDependencyPath(path); got != want {
			t.Errorf("isBuildOrDependencyPath(%q) = %v, want %v", path, got, want)
		}
	}
}
