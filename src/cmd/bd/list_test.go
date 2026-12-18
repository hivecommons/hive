package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
)

// seedSeen creates one open advisory bead per title in dir and stamps each
// with a last-seen time ageDays[i] days ago, returning the ids in title order.
func seedSeen(t *testing.T, dir string, actor string, titles []string, ageDays []int) []string {
	t.Helper()
	store, err := beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ids := make([]string, len(titles))
	for i, title := range titles {
		b, err := store.Create(title, beads.TypeAdvisory, beads.Priority(2), actor, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetLastSeenAt(b.ID, now.Add(-time.Duration(ageDays[i])*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		ids[i] = b.ID
	}
	return ids
}

func decodeRows(t *testing.T, out string) []map[string]interface{} {
	t.Helper()
	var rows []map[string]interface{}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("output is not a JSON array: %v\n%s", err, out)
	}
	return rows
}

func TestParseAge(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"7d":  7 * 24 * time.Hour,
		"0d":  0,
		"72h": 72 * time.Hour,
		"90m": 90 * time.Minute,
	} {
		got, err := parseAge(in)
		if err != nil || got != want {
			t.Errorf("parseAge(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "d", "-1d", "xd", "-2h", "soon"} {
		if _, err := parseAge(in); err == nil {
			t.Errorf("parseAge(%q) succeeded; want error", in)
		}
	}
}

func TestParseFields(t *testing.T) {
	got, err := parseFields(" id, title ,last_seen_at")
	if err != nil || strings.Join(got, ",") != "id,title,last_seen_at" {
		t.Errorf("parseFields = %v, %v", got, err)
	}
	if _, err := parseFields("id,titel"); err == nil || !strings.Contains(err.Error(), "titel") {
		t.Errorf("parseFields with a typo: err = %v; want it named", err)
	}
	if _, err := parseFields(" , "); err == nil {
		t.Error("parseFields of no fields succeeded; want error")
	}
}

func TestListQuerySortSeenFallsBackToCreated(t *testing.T) {
	now := time.Now()
	mk := func(id string, created time.Time, seen *time.Time) *beads.Bead {
		b := &beads.Bead{ID: id}
		b.CreatedAt.Time = created
		b.UpdatedAt.Time = created
		if seen != nil {
			s := beads.Bead{}
			s.CreatedAt.Time = *seen
			b.LastSeenAt = &s.CreatedAt
		}
		return b
	}
	recent := now.Add(-time.Hour)
	// "old" was created long ago and never re-confirmed; "refreshed" was
	// created earlier still but confirmed an hour ago.
	items := []*beads.Bead{
		mk("refreshed", now.Add(-100*time.Hour), &recent),
		mk("old", now.Add(-50*time.Hour), nil),
		mk("new", now.Add(-10*time.Hour), nil),
	}
	got, err := listQuery{sortBy: sortSeen, now: now}.apply(append([]*beads.Bead(nil), items...))
	if err != nil {
		t.Fatal(err)
	}
	if ids := beadIDs(got); ids != "old,new,refreshed" {
		t.Errorf("sort seen = %s; want old,new,refreshed", ids)
	}
	got, _ = listQuery{sortBy: sortCreated, reverse: true, limit: 2, now: now}.apply(append([]*beads.Bead(nil), items...))
	if ids := beadIDs(got); ids != "new,old" {
		t.Errorf("sort created reverse limit 2 = %s; want new,old", ids)
	}
	got, _ = listQuery{sortBy: sortSeen, olderThan: 20 * time.Hour, now: now}.apply(append([]*beads.Bead(nil), items...))
	if ids := beadIDs(got); ids != "old" {
		t.Errorf("older than 20h = %s; want old (refreshed was seen an hour ago)", ids)
	}
	if _, err := (listQuery{sortBy: "priority"}).apply(nil); err == nil {
		t.Error("unknown sort key accepted")
	}
}

func beadIDs(items []*beads.Bead) string {
	ids := make([]string, len(items))
	for i, b := range items {
		ids[i] = b.ID
	}
	return strings.Join(ids, ",")
}

// The issue's own workaround: the 10 least recently confirmed, id and title
// only. Here: the 2 least recently seen of 4, as JSON projected to id,title.
func TestCmdListLimitSortSeenFields(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BD_DIR", dir)
	ids := seedSeen(t, dir, "supervisor",
		[]string{"two days", "ten days", "one day", "five days"},
		[]int{2, 10, 1, 5})

	out := captureStdout(t, func() {
		cmdList([]string{"--json", "--status=open", "--sort", "seen", "--limit", "2", "--fields", "id,title"})
	})
	rows := decodeRows(t, out)
	if len(rows) != 2 {
		t.Fatalf("--limit 2 printed %d rows:\n%s", len(rows), out)
	}
	if rows[0]["id"] != ids[1] || rows[1]["id"] != ids[3] {
		t.Errorf("rows = %v; want ten days then five days", rows)
	}
	for _, r := range rows {
		if len(r) != 2 {
			t.Errorf("row %v carries fields beyond id,title", r)
		}
	}

	out = captureStdout(t, func() {
		cmdList([]string{"--sort=seen", "--reverse", "--limit=1", "--brief"})
	})
	if want := ids[2] + "\tone day\n"; out != want {
		t.Errorf("--brief --reverse --limit 1 = %q; want %q", out, want)
	}
}

func TestCmdListOlderThan(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BD_DIR", dir)
	ids := seedSeen(t, dir, "supervisor", []string{"fresh", "stale"}, []int{1, 9})

	out := captureStdout(t, func() {
		cmdList([]string{"--older-than", "7d", "--brief"})
	})
	if strings.Contains(out, ids[0]) || !strings.Contains(out, ids[1]) {
		t.Errorf("--older-than 7d = %q; want only the stale bead %s", out, ids[1])
	}
}

func TestCmdListRejectsBadOptions(t *testing.T) {
	for _, args := range [][]string{
		{"list", "--sort", "priority"},
		{"list", "--limit", "-1"},
		{"list", "--fields", "id,nope"},
		{"list", "--fields", "id", "--brief"},
		{"list", "--older-than", "soon"},
	} {
		out := runMainExpectExit1(t, args...)
		if !strings.Contains(out, "bd list:") {
			t.Errorf("bd %v output = %q; want a bd list: error", args, out)
		}
	}
}

func TestCmdShow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BD_DIR", dir)
	ids := seedSeen(t, dir, "supervisor", []string{"show me"}, []int{0})

	out := runMain(t, "show", ids[0], "--json")
	var b beads.Bead
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		t.Fatalf("bd show output is not a bead: %v\n%s", err, out)
	}
	if b.ID != ids[0] || b.Title != "show me" {
		t.Errorf("bd show = %+v; want bead %s", b, ids[0])
	}
}

func TestCmdShowErrorsExit1(t *testing.T) {
	for _, args := range [][]string{
		{"show"},
		{"show", "a", "b"},
		{"show", "--verbose", "a"},
		{"show", "no-such-bead"},
	} {
		out := runMainExpectExit1(t, args...)
		if !strings.Contains(out, "bd show:") {
			t.Errorf("bd %v output = %q; want a bd show: error", args, out)
		}
	}
}

func TestCmdCloseOlderThan(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BD_DIR", dir)
	ids := seedSeen(t, dir, "quality", []string{"fresh", "stale"}, []int{1, 9})
	other := seedSeen(t, dir, "scanner", []string{"stale elsewhere"}, []int{9})

	// Dry run reports the stale bead and closes nothing.
	out := captureStdout(t, func() {
		cmdClose([]string{"--older-than", "7d", "--actor", "quality", "--dry-run"})
	})
	if !strings.Contains(out, "Would close bead "+ids[1]) || strings.Contains(out, ids[0]) || strings.Contains(out, other[0]) {
		t.Errorf("dry run output = %q; want only %s", out, ids[1])
	}
	if b, _ := reloadStore(t, dir).Get(ids[1]); b.Status != beads.StatusOpen {
		t.Fatalf("dry run closed %s (status %s)", ids[1], b.Status)
	}

	out = captureStdout(t, func() {
		cmdClose([]string{"--older-than", "7d", "--actor", "quality"})
	})
	if !strings.Contains(out, "Closed 1 bead(s)") {
		t.Errorf("close output = %q; want one bead closed", out)
	}
	s := reloadStore(t, dir)
	for id, want := range map[string]beads.Status{
		ids[0]:   beads.StatusOpen,   // seen within 7d
		ids[1]:   beads.StatusClosed, // stale, matching actor
		other[0]: beads.StatusOpen,   // stale, other actor
	} {
		b, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if b.Status != want {
			t.Errorf("bead %s status = %s; want %s", id, b.Status, want)
		}
	}
	if b, _ := s.Get(ids[1]); b.Meta("close_reason") != "older than 7d" || b.ClosedAt == nil {
		t.Errorf("closed bead close_reason = %q, closed_at = %v", b.Meta("close_reason"), b.ClosedAt)
	}
}

func TestCmdCloseMultipleIDs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BD_DIR", dir)
	ids := seedSeen(t, dir, "quality", []string{"a", "b", "c"}, []int{0, 0, 0})

	captureStdout(t, func() { cmdClose(ids[:2]) })
	s := reloadStore(t, dir)
	for i, want := range []beads.Status{beads.StatusClosed, beads.StatusClosed, beads.StatusOpen} {
		if b, _ := s.Get(ids[i]); b.Status != want {
			t.Errorf("bead %s status = %s; want %s", ids[i], b.Status, want)
		}
	}
}

func TestCmdCloseOlderThanErrorsExit1(t *testing.T) {
	for _, args := range [][]string{
		{"close"},
		{"close", "--dry-run"},
		{"close", "--older-than", "0d"},
		{"close", "--older-than", "soon"},
		{"close", "--older-than", "7d", "extra-id"},
	} {
		out := runMainExpectExit1(t, args...)
		if !strings.Contains(out, "bd close:") {
			t.Errorf("bd %v output = %q; want a bd close: error", args, out)
		}
	}
}
