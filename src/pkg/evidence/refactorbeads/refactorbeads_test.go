package refactorbeads

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/evidence/complexity"
)

// pair returns two snapshots of repo where every listed file has one
// function that rose from 20 to 20+rise.
func pair(repo string, rises map[string]int) (complexity.Snapshot, complexity.Snapshot) {
	prev := complexity.Snapshot{Repo: repo, Month: "2026-10", Threshold: 15}
	cur := complexity.Snapshot{Repo: repo, Month: "2026-11", Threshold: 15, Ref: "abc"}
	for file, rise := range rises {
		prev.Hotspots = append(prev.Hotspots, complexity.Function{File: file, Name: "F", Cyclo: 20})
		cur.Hotspots = append(cur.Hotspots, complexity.Function{File: file, Name: "F", Cyclo: 20 + rise})
	}
	return prev, cur
}

func newFiler(t *testing.T, now time.Time) *Filer {
	t.Helper()
	st, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Filer{Store: st, Now: func() time.Time { return now }}
}

func actions(out []Outcome) map[string]string {
	m := map[string]string{}
	for _, o := range out {
		m[o.Key] = o.Action
	}
	return m
}

func TestFileCapsPerRepoPerWeekByPriority(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	f := newFiler(t, now)
	prev, cur := pair("o/a", map[string]int{"a.go": 1, "b.go": 2, "c.go": 3, "d.go": 4, "e.go": 5})
	out := f.File(prev, cur)
	got := actions(out)
	for _, k := range []string{"file:e.go", "file:d.go", "file:c.go"} {
		if got[k] != "filed" {
			t.Errorf("%s = %q, want filed (top three by score)", k, got[k])
		}
	}
	for _, k := range []string{"file:b.go", "file:a.go"} {
		if got[k] != "capped" {
			t.Errorf("%s = %q, want capped at the default weekly cap of 3", k, got[k])
		}
	}
	if out[0].Key != "file:e.go" {
		t.Errorf("first outcome = %s, want the highest score first", out[0].Key)
	}

	// Closing a bead does not free the week's budget.
	for _, o := range out {
		if o.Action == "filed" {
			if err := f.Store.Close(o.BeadID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := actions(f.File(prev, cur)); got["file:b.go"] != "capped" {
		t.Errorf("after closing, b.go = %q, want still capped this week", got["file:b.go"])
	}

	// Still capped a minute before the week is up.
	f.Now = func() time.Time { return now.Add(Week - time.Minute) }
	if got := actions(f.File(prev, cur)); got["file:b.go"] != "capped" {
		t.Errorf("just under a week, b.go = %q, want still capped", got["file:b.go"])
	}
	f.Now = func() time.Time { return now }

	// Another repo has its own budget.
	p2, c2 := pair("o/b", map[string]int{"a.go": 1})
	if got := actions(f.File(p2, c2)); got["file:a.go"] != "filed" {
		t.Errorf("other repo = %q, want filed", got["file:a.go"])
	}

	// A week later the budget is back; the three already filed for this pair
	// stay filed, so only the two that were over the cap are new.
	f.Now = func() time.Time { return now.Add(Week) }
	filed := 0
	for _, o := range f.File(prev, cur) {
		if o.Action == "filed" {
			filed++
		}
	}
	if filed != 2 {
		t.Errorf("next week filed %d, want the 2 never filed", filed)
	}
}

func TestFileConfiguredCap(t *testing.T) {
	f := newFiler(t, time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	f.WeeklyCap = 1
	prev, cur := pair("o/a", map[string]int{"a.go": 1, "b.go": 2})
	got := actions(f.File(prev, cur))
	if got["file:b.go"] != "filed" || got["file:a.go"] != "capped" {
		t.Fatalf("cap 1 = %v", got)
	}
}

func TestFileDedupesOpenBeadPerFile(t *testing.T) {
	f := newFiler(t, time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	f.WeeklyCap = 10
	prev, cur := pair("o/a", map[string]int{"a.go": 3})
	// A second function in the same file regresses too: one bead per file.
	prev.Hotspots = append(prev.Hotspots, complexity.Function{File: "a.go", Name: "G", Cyclo: 16})
	cur.Hotspots = append(cur.Hotspots, complexity.Function{File: "a.go", Name: "G", Cyclo: 17})
	out := f.File(prev, cur)
	if len(out) != 2 || out[0].Action != "filed" || out[1].Action != "open" || out[1].BeadID != out[0].BeadID {
		t.Fatalf("same file twice = %+v, want one filed and one deduped onto it", out)
	}
	if again := f.File(prev, cur); again[0].Action != "open" || again[0].BeadID != out[0].BeadID {
		t.Fatalf("re-run = %+v, want the open bead reused", again)
	}
	if n := len(f.Store.List(beads.ListFilter{})); n != 1 {
		t.Fatalf("store holds %d beads, want 1", n)
	}

	b, err := f.Store.Get(out[0].BeadID)
	if err != nil {
		t.Fatal(err)
	}
	if b.Actor != Agent || !b.IsHiveFiled() || b.Type != beads.TypeTask {
		t.Errorf("bead actor=%q hive=%v type=%q, want quality lane hive-filed task", b.Actor, b.IsHiveFiled(), b.Type)
	}
	if b.Meta(MetaRepo) != "o/a" || b.Meta(MetaKey) != "file:a.go" || b.Meta(MetaEvidence) == "" {
		t.Errorf("metadata = %v", b.Metadata)
	}
	if !strings.Contains(b.Title, "a.go F cyclomatic complexity rose 20 to 23") {
		t.Errorf("title = %q", b.Title)
	}
	for _, want := range []string{"complexity/2026-10.json", "ref abc", "do no harm", "No nolint"} {
		if !strings.Contains(b.Notes, want) {
			t.Errorf("body missing %q:\n%s", want, b.Notes)
		}
	}

	// Once closed, a recurrence in a later pair opens a new bead.
	if err := f.Store.Close(out[0].BeadID); err != nil {
		t.Fatal(err)
	}
	prev.Month, cur.Month = "2026-11", "2026-12"
	if again := f.File(prev, cur); again[0].Action != "filed" || again[0].BeadID == out[0].BeadID {
		t.Fatalf("after close = %+v, want a new bead", again)
	}
}

func TestFileChurnRaisesPriority(t *testing.T) {
	f := newFiler(t, time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	f.WeeklyCap = 1
	f.Churn = func(repo, file string) int {
		if file == "busy.go" {
			return 10
		}
		return 0
	}
	prev, cur := pair("o/a", map[string]int{"busy.go": 1, "quiet.go": 5})
	got := actions(f.File(prev, cur))
	if got["file:busy.go"] != "filed" || got["file:quiet.go"] != "capped" {
		t.Fatalf("churn ranking = %v, want the high-churn file first", got)
	}
}

func TestFileWarningsAndNilStore(t *testing.T) {
	if out := (&Filer{}).File(complexity.Snapshot{}, complexity.Snapshot{}); out != nil {
		t.Fatalf("nil store filed %v", out)
	}
	f := newFiler(t, time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	prev := complexity.Snapshot{Repo: "o/a", Month: "2026-10", WarningsByTool: map[string]int{"go vet": 1}}
	cur := complexity.Snapshot{Repo: "o/a", Month: "2026-11", WarningsByTool: map[string]int{"go vet": 4}}
	out := f.File(prev, cur)
	if len(out) != 1 || out[0].Key != "warnings:go vet" || out[0].Action != "filed" {
		t.Fatalf("warnings = %+v", out)
	}
	b, _ := f.Store.Get(out[0].BeadID)
	if !strings.Contains(b.Title, "go vet warnings rose 1 to 4") {
		t.Errorf("title = %q", b.Title)
	}
	for _, want := range []string{"go vet findings in o/a rose from 1 to 4", "The go vet finding count falls"} {
		if !strings.Contains(b.Notes, want) {
			t.Errorf("warnings body missing %q:\n%s", want, b.Notes)
		}
	}
}

func TestFileEqualScoresKeepDiffOrder(t *testing.T) {
	f := newFiler(t, time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	f.WeeklyCap = 1
	prev, cur := pair("o/a", map[string]int{"a.go": 2, "b.go": 2})
	got := actions(f.File(prev, cur))
	if got["file:a.go"] != "filed" || got["file:b.go"] != "capped" {
		t.Fatalf("tie = %v, want a.go (first in Diff order) filed", got)
	}
}

// Overflow is dropped on purpose: a regression capped in one month's pass is
// not carried into the next month's, which only sees new rises.
func TestFileDropsCappedOverflow(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	f := newFiler(t, now)
	f.WeeklyCap = 1
	prev, cur := pair("o/a", map[string]int{"a.go": 1, "b.go": 2})
	if got := actions(f.File(prev, cur)); got["file:b.go"] != "filed" || got["file:a.go"] != "capped" {
		t.Fatalf("first pass = %v", got)
	}
	next := cur
	next.Month = "2026-12"
	f.Now = func() time.Time { return now.Add(30 * 24 * time.Hour) }
	if out := f.File(cur, next); len(out) != 0 {
		t.Fatalf("next month = %+v, want nothing: the capped a.go did not rise again", out)
	}
}

func TestFileNeverRefilesSameEvidence(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	f := newFiler(t, now)
	f.WeeklyCap = 1
	prev, cur := pair("o/a", map[string]int{"a.go": 1})
	first := f.File(prev, cur)
	if len(first) != 1 || first[0].Action != "filed" {
		t.Fatalf("first = %+v", first)
	}
	if err := f.Store.Close(first[0].BeadID); err != nil {
		t.Fatal(err)
	}
	f.Now = func() time.Time { return now.Add(2 * Week) }
	if got := actions(f.File(prev, cur)); got["file:a.go"] != "duplicate" {
		t.Fatalf("closed = %v, want duplicate", got)
	}
	if err := f.Store.Archive(first[0].BeadID); err != nil {
		t.Fatal(err)
	}
	if got := actions(f.File(prev, cur)); got["file:a.go"] != "duplicate" {
		t.Fatalf("archived = %v, want duplicate", got)
	}

	// The archived bead still counts toward its week.
	f.Now = func() time.Time { return now }
	p2, c2 := pair("o/a", map[string]int{"b.go": 1})
	if got := actions(f.File(p2, c2)); got["file:b.go"] != "capped" {
		t.Fatalf("same week = %v, want capped", got)
	}

	// A later snapshot pair is new evidence.
	f.Now = func() time.Time { return now.Add(2 * Week) }
	prev.Month, cur.Month = "2026-11", "2026-12"
	if got := actions(f.File(prev, cur)); got["file:a.go"] != "filed" {
		t.Fatalf("new evidence = %v, want filed", got)
	}
}

func TestFileFilesNothingWhenArchiveUnreadable(t *testing.T) {
	dir := t.TempDir()
	st, err := beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "archive.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	prev, cur := pair("o/a", map[string]int{"a.go": 1})
	out := (&Filer{Store: st}).File(prev, cur)
	if len(out) != 1 || out[0].Action != "error" || out[0].Err == nil {
		t.Fatalf("out = %+v", out)
	}
	n := 0
	st.ReadEach(beads.ListFilter{}, func(*beads.Bead) { n++ })
	if n != 0 {
		t.Fatalf("filed %d beads", n)
	}
}
