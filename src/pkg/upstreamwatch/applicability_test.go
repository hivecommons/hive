package upstreamwatch

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

// fakeContents is a ForkContents whose answers come from a map. A path listed
// in errs returns that error; a path present in exists returns its bool; any
// other path reports missing.
type fakeContents struct {
	exists map[string]bool
	errs   map[string]error
	calls  int
}

func (f *fakeContents) Exists(_ context.Context, path string) (bool, error) {
	f.calls++
	if err, ok := f.errs[path]; ok {
		return false, err
	}
	return f.exists[path], nil
}

func TestApplicable(t *testing.T) {
	ctx := context.Background()

	t.Run("no files is applicable", func(t *testing.T) {
		ok, present, err := Applicable(ctx, &fakeContents{}, Item{Kind: KindRelease})
		if err != nil || !ok || present != nil {
			t.Fatalf("got ok=%v present=%v err=%v", ok, present, err)
		}
	})

	t.Run("all files missing is not applicable", func(t *testing.T) {
		fc := &fakeContents{exists: map[string]bool{}}
		ok, present, err := Applicable(ctx, fc, Item{Files: []string{"a.go", "b.go"}})
		if err != nil || ok || len(present) != 0 {
			t.Fatalf("got ok=%v present=%v err=%v", ok, present, err)
		}
	})

	t.Run("some files present is applicable", func(t *testing.T) {
		fc := &fakeContents{exists: map[string]bool{"b.go": true}}
		ok, present, err := Applicable(ctx, fc, Item{Files: []string{"a.go", "b.go", "c.go"}})
		if err != nil || !ok || len(present) != 1 || present[0] != "b.go" {
			t.Fatalf("got ok=%v present=%v err=%v", ok, present, err)
		}
	})

	t.Run("api error propagates", func(t *testing.T) {
		boom := errors.New("boom")
		fc := &fakeContents{errs: map[string]error{"a.go": boom}}
		_, _, err := Applicable(ctx, fc, Item{Files: []string{"a.go", "b.go"}})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want boom", err)
		}
	})
}

func TestJudge(t *testing.T) {
	ctx := context.Background()

	applicable := Item{Kind: KindPR, Title: "fix: thing", Files: []string{"a.go"}, Additions: 2}
	fc := &fakeContents{exists: map[string]bool{"a.go": true}}
	j, err := Judge(ctx, fc, applicable, nil)
	if err != nil {
		t.Fatal(err)
	}
	if j.Class != ClassBugfix || j.Difficulty != DifficultyEasy || !j.Applicable {
		t.Fatalf("judgement = %+v", j)
	}
	if len(j.Present) != 1 || j.Present[0] != "a.go" || j.Reason != "" {
		t.Fatalf("present/reason = %v %q", j.Present, j.Reason)
	}

	missing := Item{Kind: KindPR, Title: "feat: thing", Files: []string{"gone.go"}}
	j2, err := Judge(ctx, &fakeContents{exists: map[string]bool{}}, missing, nil)
	if err != nil {
		t.Fatal(err)
	}
	if j2.Applicable || j2.Reason == "" || j2.Class != ClassFeature {
		t.Fatalf("judgement = %+v", j2)
	}

	boom := errors.New("boom")
	if _, err := Judge(ctx, &fakeContents{errs: map[string]error{"a.go": boom}}, applicable, nil); !errors.Is(err, boom) {
		t.Fatalf("Judge err = %v, want boom", err)
	}
}

// TestJudgeExcludePaths covers upstream_watch exclude_paths (#23217): a fork
// that keeps an upstream directory it does not support must not get an issue
// for an upstream PR touching only that directory, even though the files exist
// on the fork.
func TestJudgeExcludePaths(t *testing.T) {
	ctx := context.Background()
	exclude := []string{"macos/**", ".github/workflows/macos-*"}
	fc := &fakeContents{exists: map[string]bool{
		"macos/a.sh":                    true,
		".github/workflows/macos-x.yml": true,
		"bootc-migrate/x.rs":            true,
	}}

	t.Run("every file excluded is not applicable", func(t *testing.T) {
		probe := &fakeContents{exists: fc.exists}
		item := Item{Kind: KindPR, Title: "fix(macos): sign", Files: []string{"macos/a.sh", ".github/workflows/macos-x.yml"}}
		j, err := Judge(ctx, probe, item, exclude)
		if err != nil {
			t.Fatal(err)
		}
		if j.Applicable || j.Reason != ExcludedReason || len(j.Present) != 0 {
			t.Fatalf("judgement = %+v, want not applicable with %q", j, ExcludedReason)
		}
		if j.Class != ClassBugfix {
			t.Errorf("class = %s, want bugfix: exclusion must not change classification", j.Class)
		}
		if probe.calls != 0 {
			t.Errorf("contents probed %d times for a fully excluded item, want 0", probe.calls)
		}
	})

	t.Run("excluded files are dropped from a mixed change", func(t *testing.T) {
		item := Item{Kind: KindPR, Title: "fix: migrate", Files: []string{"macos/a.sh", "bootc-migrate/x.rs"}}
		j, err := Judge(ctx, fc, item, exclude)
		if err != nil {
			t.Fatal(err)
		}
		if !j.Applicable || j.Reason != "" {
			t.Fatalf("judgement = %+v, want applicable", j)
		}
		if len(j.Present) != 1 || j.Present[0] != "bootc-migrate/x.rs" {
			t.Fatalf("present = %v, want only bootc-migrate/x.rs", j.Present)
		}
		if len(item.Files) != 2 {
			t.Errorf("caller's item.Files = %v, must not be modified", item.Files)
		}
	})

	t.Run("no exclude_paths keeps the old verdict", func(t *testing.T) {
		item := Item{Kind: KindPR, Title: "fix(macos): sign", Files: []string{"macos/a.sh", ".github/workflows/macos-x.yml"}}
		j, err := Judge(ctx, fc, item, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !j.Applicable || len(j.Present) != 2 {
			t.Fatalf("judgement = %+v, want applicable with both files present", j)
		}
	})

	t.Run("non-matching excludes keep the old verdict", func(t *testing.T) {
		item := Item{Kind: KindPR, Title: "fix: migrate", Files: []string{"bootc-migrate/x.rs", "gone.go"}}
		j, err := Judge(ctx, fc, item, exclude)
		if err != nil {
			t.Fatal(err)
		}
		if !j.Applicable || len(j.Present) != 1 || j.Present[0] != "bootc-migrate/x.rs" {
			t.Fatalf("judgement = %+v", j)
		}
	})

	t.Run("a release stays applicable", func(t *testing.T) {
		j, err := Judge(ctx, fc, Item{Kind: KindRelease, Ref: RefRelease("v1.0.0"), Title: "v1.0.0"}, []string{"**"})
		if err != nil {
			t.Fatal(err)
		}
		if !j.Applicable || j.Reason != "" {
			t.Fatalf("judgement = %+v, want a release applicable whatever exclude_paths says", j)
		}
	})
}

func TestGitHubForkContentsExists(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/fork-org/fork-repo/contents/present.go", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"type":"file","name":"present.go","path":"present.go"}`)
	})
	mux.HandleFunc("/repos/fork-org/fork-repo/contents/missing.go", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		writeJSON(w, `{"message":"Not Found"}`)
	})
	mux.HandleFunc("/repos/fork-org/fork-repo/contents/boom.go", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		writeJSON(w, `{"message":"boom"}`)
	})

	fc := NewGitHubForkContents(newTestClient(t, mux), "fork-org", "fork-repo")
	ctx := context.Background()

	if ok, err := fc.Exists(ctx, "present.go"); err != nil || !ok {
		t.Fatalf("present: ok=%v err=%v", ok, err)
	}
	if ok, err := fc.Exists(ctx, "missing.go"); err != nil || ok {
		t.Fatalf("missing: ok=%v err=%v", ok, err)
	}
	if _, err := fc.Exists(ctx, "boom.go"); err == nil {
		t.Fatal("boom: expected error")
	}
}
