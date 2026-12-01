package upstreamwatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// fakeHistory is a CommitHistory over in-memory commits. upstream is keyed by
// every ref that resolves to a commit (its SHA, or a tag); fork is the fork's
// default branch, newest first. ForkCommits drops Files, as the list API
// does, so a match has to be confirmed through ForkCommit.
type fakeHistory struct {
	upstream map[string]Commit
	fork     []Commit

	upErr   error
	listErr error
	getErr  error

	listed  int
	fetched []string
}

func (f *fakeHistory) UpstreamCommit(_ context.Context, ref string) (Commit, bool, error) {
	if f.upErr != nil {
		return Commit{}, false, f.upErr
	}
	c, ok := f.upstream[ref]
	return c, ok, nil
}

func (f *fakeHistory) ForkCommits(_ context.Context, since, until time.Time, limit int) ([]Commit, error) {
	f.listed++
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []Commit
	for _, c := range f.fork {
		if c.CommitDate.Before(since) || c.CommitDate.After(until) {
			continue
		}
		c.Files = nil
		out = append(out, c)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (f *fakeHistory) ForkCommit(_ context.Context, sha string) (Commit, error) {
	f.fetched = append(f.fetched, sha)
	if f.getErr != nil {
		return Commit{}, f.getErr
	}
	for _, c := range f.fork {
		if c.SHA == sha {
			return c, nil
		}
	}
	return Commit{}, fmt.Errorf("no fork commit %s", sha)
}

func patchFile(name, patch string) *gh.CommitFile {
	return &gh.CommitFile{Filename: gh.Ptr(name), Status: gh.Ptr("modified"), Patch: gh.Ptr(patch)}
}

func commitAt(sha, subject string, at time.Time, files ...*gh.CommitFile) Commit {
	return Commit{SHA: sha, Subject: subject, AuthorDate: at, CommitDate: at, Files: files}
}

const (
	upFixSHA      = "a1a1a1a1a1a1a1a1"
	upBumpSHA     = "a2a2a2a2a2a2a2a2"
	upFeatSHA     = "a3a3a3a3a3a3a3a3"
	upNextBumpSHA = "a4a4a4a4a4a4a4a4"
	forkFixSHA    = "f1b2c3d4e5f60718"
	forkBumpSHA   = "f2c3d4e5f6071829"
	forkOwnSHA    = "f9e8d7c6b5a49382"
)

// rewrittenFixture is an upstream and a fork whose history is the upstream's
// with rewritten hashes: the same subjects, dates and diffs under different
// SHAs, as Danathar/sensi carries iprak/sensi (hivecommons/hive#20911). The
// fork's copy of the fix sits at other line numbers, which a patch-id
// ignores. The fork also has a version bump of its own whose subject
// collides with a later upstream bump, and the upstream has a feature the
// fork lacks.
func rewrittenFixture() *fakeHistory {
	fix := commitAt(upFixSHA, "fix: null panic (#41)", t0.Add(time.Hour),
		patchFile("a.go", "@@ -10,3 +10,3 @@ func f() {\n \tx := 1\n-\treturn nil\n+\treturn &x\n }"))
	bump := commitAt(upBumpSHA, "chore: bumping version to 2.2.4", t0.Add(2*time.Hour),
		patchFile("manifest.json", "@@ -3 +3 @@\n-  \"version\": \"2.2.3\",\n+  \"version\": \"2.2.4\","))
	feat := commitAt(upFeatSHA, "feat: humidity sensor (#43)", t0.Add(3*time.Hour),
		patchFile("b.go", "@@ -1 +1,2 @@\n package b\n+var humidity = 1"))
	nextBump := commitAt(upNextBumpSHA, "chore: bumping version", t0.Add(4*time.Hour),
		patchFile("manifest.json", "@@ -3 +3 @@\n-  \"version\": \"2.2.4\",\n+  \"version\": \"2.2.5\","))
	return &fakeHistory{
		upstream: map[string]Commit{
			upFixSHA: fix, upBumpSHA: bump, "v2.2.4": bump, upFeatSHA: feat, upNextBumpSHA: nextBump,
		},
		fork: []Commit{
			commitAt(forkOwnSHA, "chore: bumping version", t0.Add(3*time.Hour+30*time.Minute),
				patchFile("manifest.json", "@@ -3 +3 @@\n-  \"version\": \"2.2.4\",\n+  \"version\": \"2.2.4-fork.1\",")),
			commitAt(forkBumpSHA, bump.Subject, bump.AuthorDate, bump.Files...),
			commitAt(forkFixSHA, fix.Subject, fix.AuthorDate,
				patchFile("a.go", "@@ -14,3 +14,3 @@ func f() {\n \tx := 1\n-\treturn nil\n+\treturn &x\n }")),
		},
	}
}

func mergedPR(n int, at time.Time, mergeSHA string, files ...string) Item {
	it := prItem(n, at, files...)
	it.MergeCommitSHA = mergeSHA
	return it
}

func rewrittenItems() []Item {
	return []Item{
		mergedPR(41, t0.Add(time.Hour+5*time.Minute), upFixSHA, "a.go"),
		{Kind: KindRelease, Ref: RefRelease("v2.2.4"), Title: "v2.2.4", Timestamp: t0.Add(2*time.Hour + 10*time.Minute)},
		mergedPR(43, t0.Add(3*time.Hour+5*time.Minute), upFeatSHA, "b.go"),
		mergedPR(44, t0.Add(4*time.Hour+5*time.Minute), upNextBumpSHA, "manifest.json"),
	}
}

// A fork whose history is the upstream's with rewritten hashes already
// carries upstream#41 and release v2.2.4: they are recorded as skipped with
// the fork commit named, never filed. upstream#44 shares its subject with a
// fork commit but not its diff, and upstream#43 is genuinely new: both are
// still filed (hivecommons/hive#20911).
func TestWatchRun_SkipsChangesTheForkAlreadyCarries(t *testing.T) {
	store := &memStore{state: State{}}
	filer := &fakeFiler{}
	hist := rewrittenFixture()
	w := New(Options{Repo: "widgets", Upstream: testUpstream, History: hist},
		&fakeSource{items: rewrittenItems()},
		&fakeContents{exists: map[string]bool{"a.go": true, "b.go": true, "manifest.json": true}}, store, filer)
	res, err := w.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"upstream#41", "release:v2.2.4"}; !reflect.DeepEqual(res.Skipped, want) {
		t.Errorf("Skipped = %v, want %v", res.Skipped, want)
	}
	if want := []string{"upstream#43", "upstream#44"}; !reflect.DeepEqual(res.Filed, want) {
		t.Errorf("Filed = %v, want %v", res.Filed, want)
	}
	if len(filer.filed) != 2 {
		t.Errorf("opened %d fork issues, want 2", len(filer.filed))
	}
	rs := store.state["widgets"]
	for ref, sha := range map[string]string{"upstream#41": forkFixSHA[:7], "release:v2.2.4": forkBumpSHA[:7]} {
		rec, ok := rs.Record(ref)
		if !ok || rec.Status != StatusSkipped || !strings.Contains(rec.Reason, "already in the fork as "+sha) {
			t.Errorf("%s record = %+v, want skipped naming fork commit %s", ref, rec, sha)
		}
	}
	if !rs.Watermark.Equal(t0.Add(4*time.Hour + 5*time.Minute)) {
		t.Errorf("Watermark = %v, want past every handled item", rs.Watermark)
	}
}

// A presence probe that cannot answer holds the item exactly like a Judge
// error: nothing is filed or skipped and the watermark stays put, so the
// next pass retries it. An API error never reads as "already present".
func TestWatchRun_PresenceErrorHoldsTheItem(t *testing.T) {
	for name, breakIt := range map[string]func(*fakeHistory){
		"upstream commit": func(h *fakeHistory) { h.upErr = errors.New("rate limited") },
		"fork listing":    func(h *fakeHistory) { h.listErr = errors.New("rate limited") },
		"fork commit":     func(h *fakeHistory) { h.getErr = errors.New("rate limited") },
	} {
		t.Run(name, func(t *testing.T) {
			hist := rewrittenFixture()
			breakIt(hist)
			store := &memStore{state: State{}}
			filer := &fakeFiler{}
			w := New(Options{Repo: "widgets", Upstream: testUpstream, History: hist},
				&fakeSource{items: rewrittenItems()[:1]},
				&fakeContents{exists: map[string]bool{"a.go": true}}, store, filer)
			res, err := w.Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), "presence") {
				t.Fatalf("err = %v, want a presence error", err)
			}
			if len(res.Filed) != 0 || len(res.Skipped) != 0 || len(filer.filed) != 0 || len(filer.searched) != 0 {
				t.Fatalf("held item was handled: res=%+v filed=%d searched=%d", res, len(filer.filed), len(filer.searched))
			}
			rs := store.state["widgets"]
			if _, ok := rs.Record("upstream#41"); ok {
				t.Error("held item was recorded")
			}
			if !rs.Watermark.Equal(t0) {
				t.Errorf("Watermark = %v, want held at the fork point %v", rs.Watermark, t0)
			}
		})
	}
}

// The verdict the filing used is recorded with the filed ref, and a later
// pass checks each open filed ref again with the fork window reaching to now,
// so the upstream-port kick hands the closing agent the same check's current
// answer (hivecommons/hive#20911). The recheck only reads: the issue stays
// open and filed.
func TestWatchRun_RechecksPresenceOfOpenFiledRefs(t *testing.T) {
	ctx := context.Background()
	store := &memStore{state: State{}}
	filer := &fakeFiler{}
	hist := rewrittenFixture()
	now := t0.Add(5 * time.Hour)
	opts := Options{Repo: "widgets", Upstream: testUpstream, History: hist, Now: func() time.Time { return now }}
	contents := &fakeContents{exists: map[string]bool{"a.go": true, "b.go": true, "manifest.json": true}}
	if _, err := New(opts, &fakeSource{items: rewrittenItems()}, contents, store, filer).Run(ctx); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	rs := store.state["widgets"]
	rec, _ := rs.Record("upstream#43")
	if rec == nil || rec.UpstreamCommit != upFeatSHA || rec.Presence == nil || rec.Presence.Present || !rec.Presence.CheckedAt.Equal(now) {
		t.Fatalf("filed record = %+v, want the upstream commit and the filing's not-present verdict", rec)
	}

	// A month later the fork cherry-picks the feature: the same patch and
	// author date, committed far past the filing window.
	feat := hist.upstream[upFeatSHA]
	pick := commitAt("f5f5f5f5f5f5f5f5", feat.Subject, feat.AuthorDate, feat.Files...)
	pick.CommitDate = t0.Add(30 * 24 * time.Hour)
	hist.fork = append([]Commit{pick}, hist.fork...)
	now = t0.Add(31 * 24 * time.Hour)
	if _, err := New(opts, &fakeSource{items: rewrittenItems()}, contents, store, filer).Run(ctx); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	rec, _ = rs.Record("upstream#43")
	if rec.Status != StatusFiled || rec.Presence == nil || !rec.Presence.Present || rec.Presence.ForkSHA != pick.SHA ||
		!strings.Contains(rec.Presence.How, "same patch") || !rec.Presence.CheckedAt.Equal(now) {
		t.Errorf("rechecked record = %+v presence %+v, want still filed and present as %s", rec, rec.Presence, pick.SHA)
	}
	rec, _ = rs.Record("upstream#44")
	if rec.Presence == nil || rec.Presence.Present || !rec.Presence.CheckedAt.Equal(now) {
		t.Errorf("upstream#44 presence = %+v, want a fresh not-present verdict", rec.Presence)
	}
	if len(filer.filed) != 2 {
		t.Errorf("opened %d fork issues, want the first pass's 2 only", len(filer.filed))
	}

	// A recheck that cannot answer leaves the verdict unknown, never stale
	// or present, and surfaces the error.
	hist.listErr = errors.New("rate limited")
	now = now.Add(24 * time.Hour)
	_, err := New(opts, &fakeSource{items: rewrittenItems()}, contents, store, filer).Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "presence") {
		t.Fatalf("err = %v, want the presence recheck error", err)
	}
	for _, ref := range []string{"upstream#43", "upstream#44"} {
		if rec, _ := rs.Record(ref); rec.Status != StatusFiled || rec.Presence != nil {
			t.Errorf("%s after a failed recheck = %+v presence %+v, want filed with no verdict", ref, rec, rec.Presence)
		}
	}
}

// Rechecks are bounded per pass and go to the refs checked longest ago (or
// never) first, so every open ref is reached over successive passes.
func TestWatchRun_PresenceRechecksAreBounded(t *testing.T) {
	now := t0.Add(48 * time.Hour)
	refs := make(map[string]*RefRecord)
	total := presenceRechecksPerRun + 2
	for i := 0; i < total; i++ {
		ref := RefRelease(fmt.Sprintf("v1.%d", i))
		rec := &RefRecord{Ref: ref, Status: StatusFiled, IssueNumber: 10 + i}
		if i > 0 {
			// v1.0 has never been checked; the others oldest-first by index.
			rec.Presence = &PresenceVerdict{CheckedAt: t0.Add(time.Duration(i) * time.Hour)}
		}
		refs[ref] = rec
	}
	store := &memStore{state: State{"widgets": {Upstream: testUpstream, Watermark: t0, Refs: refs}}}
	hist := &fakeHistory{upstream: map[string]Commit{}}
	w := New(Options{Repo: "widgets", Upstream: testUpstream, History: hist, Now: func() time.Time { return now }},
		&fakeSource{}, &fakeContents{}, store, &fakeFiler{})
	if _, err := w.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var fresh []string
	for i := 0; i < total; i++ {
		ref := RefRelease(fmt.Sprintf("v1.%d", i))
		if p := store.state["widgets"].Refs[ref].Presence; p != nil && p.CheckedAt.Equal(now) {
			fresh = append(fresh, ref)
		}
	}
	var want []string
	for i := 0; i < presenceRechecksPerRun; i++ {
		want = append(want, RefRelease(fmt.Sprintf("v1.%d", i)))
	}
	if !reflect.DeepEqual(fresh, want) {
		t.Errorf("rechecked %v, want the %d checked longest ago %v", fresh, presenceRechecksPerRun, want)
	}
}

// PresenceFor answers the kick's question for one filed issue: the marker
// must name this repo's upstream, the ref must be filed as that very issue,
// and a verdict must be recorded. Anything else is unknown.
func TestRepoStatePresenceFor(t *testing.T) {
	v := &PresenceVerdict{Present: true, ForkSHA: forkFixSHA, How: "same patch, matched by subject", CheckedAt: t0}
	rs := &RepoState{Upstream: testUpstream, Refs: map[string]*RefRecord{
		"upstream#41":    {Ref: "upstream#41", Status: StatusFiled, IssueNumber: 7, Presence: v},
		"release:v2.2.4": {Ref: "release:v2.2.4", Status: StatusFiled, IssueNumber: 8, Presence: v},
		"upstream#42":    {Ref: "upstream#42", Status: StatusFiled, IssueNumber: 9},
		"upstream#43":    {Ref: "upstream#43", Status: StatusPorted, IssueNumber: 10, Presence: v},
	}}
	tests := []struct {
		marker string
		issue  int
		want   bool
	}{
		{"up/widgets#41", 7, true},
		{"up/widgets@v2.2.4", 8, true},
		{"up/widgets#41", 8, false},
		{"other/widgets#41", 7, false},
		{"up/widgets#42", 9, false},
		{"up/widgets#43", 10, false},
		{"up/widgets#4x1", 7, false},
		{"https://evil.test/x#41", 7, false},
		{"", 7, false},
	}
	for _, tc := range tests {
		got, ok := rs.PresenceFor(tc.marker, tc.issue)
		if ok != tc.want || (ok && got != *v) {
			t.Errorf("PresenceFor(%q, %d) = %+v %v, want found=%v", tc.marker, tc.issue, got, ok, tc.want)
		}
	}
}

func TestPresent(t *testing.T) {
	ctx := context.Background()
	at := t0.Add(time.Hour)
	upFile := patchFile("a.go", "@@ -1 +1 @@\n-a\n+b")

	t.Run("shared history carries the upstream commit itself", func(t *testing.T) {
		c := commitAt(upFixSHA, "fix: thing (#1)", at, upFile)
		h := &fakeHistory{upstream: map[string]Commit{upFixSHA: c}, fork: []Commit{c}}
		ok, sha, how, err := Present(ctx, h, mergedPR(1, at, upFixSHA, "a.go"))
		if err != nil || !ok || sha != upFixSHA || how != "same commit" {
			t.Fatalf("got %v %q %q %v", ok, sha, how, err)
		}
		if len(h.fetched) != 0 {
			t.Errorf("fetched %v; the SHA alone answers", h.fetched)
		}
	})

	t.Run("a reworded subject is selected by author date and confirmed by patch", func(t *testing.T) {
		h := &fakeHistory{
			upstream: map[string]Commit{upFixSHA: commitAt(upFixSHA, "fix: thing (#1)", at, upFile)},
			fork:     []Commit{commitAt(forkFixSHA, "fix: thing (upstream #1)", at, upFile)},
		}
		ok, sha, how, err := Present(ctx, h, mergedPR(1, at, upFixSHA, "a.go"))
		if err != nil || !ok || sha != forkFixSHA || !strings.Contains(how, "author date") {
			t.Fatalf("got %v %q %q %v", ok, sha, how, err)
		}
	})

	t.Run("an undigestable patch is never present on its subject alone", func(t *testing.T) {
		bin := func(adds int) *gh.CommitFile {
			return &gh.CommitFile{Filename: gh.Ptr("logo.png"), Status: gh.Ptr("modified"), Changes: gh.Ptr(adds), Additions: gh.Ptr(adds)}
		}
		up := commitAt(upFixSHA, "chore: new logo (#2)", at, bin(3))
		// Same subject and the same per-file line counts, but nothing proves
		// the content is the same, so the item is filed rather than hidden.
		h := &fakeHistory{upstream: map[string]Commit{upFixSHA: up}, fork: []Commit{commitAt(forkFixSHA, up.Subject, at, bin(3))}}
		if ok, sha, how, err := Present(ctx, h, mergedPR(2, at, upFixSHA, "logo.png")); err != nil || ok || sha != "" || how != "" {
			t.Fatalf("got %v %q %q %v, want not present", ok, sha, how, err)
		}
		if !reflect.DeepEqual(h.fetched, []string{forkFixSHA}) {
			t.Errorf("fetched %v; the subject still selects the candidate", h.fetched)
		}
	})

	t.Run("nothing to identify the change is not present and costs no call", func(t *testing.T) {
		h := &fakeHistory{}
		if ok, _, _, err := Present(ctx, h, prItem(3, at, "a.go")); err != nil || ok || h.listed != 0 {
			t.Fatalf("got %v %v listed=%d", ok, err, h.listed)
		}
	})

	t.Run("an upstream commit GitHub no longer has is not present", func(t *testing.T) {
		h := &fakeHistory{upstream: map[string]Commit{}}
		if ok, _, _, err := Present(ctx, h, mergedPR(4, at, upFixSHA, "a.go")); err != nil || ok || h.listed != 0 {
			t.Fatalf("got %v %v listed=%d", ok, err, h.listed)
		}
	})
}

func TestGitHubCommitHistory(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/up/widgets/commits/v2.2.4", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"sha":"a2a2","commit":{"message":"chore: bumping version to 2.2.4\n\nbody","author":{"date":"2026-09-01T02:00:00Z"},"committer":{"date":"2026-09-01T02:05:00Z"}},"files":[{"filename":"manifest.json","status":"modified","patch":"-1\n+2"}]}`)
	})
	mux.HandleFunc("/repos/up/widgets/commits/gone", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		writeJSON(w, `{"message":"No commit found for SHA: gone"}`)
	})
	var queries []string
	mux.HandleFunc("/repos/acme/widgets/commits", func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Query().Get("page") == "2" {
			writeJSON(w, `[{"sha":"c3","commit":{"message":"three"}},{"sha":"c4","commit":{"message":"four"}}]`)
			return
		}
		w.Header().Set("Link", `<http://`+r.Host+`/repos/acme/widgets/commits?page=2>; rel="next"`)
		writeJSON(w, `[{"sha":"c1","commit":{"message":"one\nmore"}},{"sha":"c2","commit":{"message":"two"}}]`)
	})
	mux.HandleFunc("/repos/acme/widgets/commits/c2", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"sha":"c2","commit":{"message":"two"},"files":[{"filename":"a.go","patch":"+x"}]}`)
	})
	h := NewGitHubCommitHistory(newTestClient(t, mux), "acme", "widgets", "up/widgets")
	ctx := context.Background()

	up, found, err := h.UpstreamCommit(ctx, "v2.2.4")
	if err != nil || !found || up.SHA != "a2a2" || up.Subject != "chore: bumping version to 2.2.4" ||
		!up.AuthorDate.Equal(mustTime(t, "2026-09-01T02:00:00Z")) || !up.CommitDate.Equal(mustTime(t, "2026-09-01T02:05:00Z")) || len(up.Files) != 1 {
		t.Fatalf("UpstreamCommit = %+v %v %v", up, found, err)
	}
	if _, found, err := h.UpstreamCommit(ctx, "gone"); err != nil || found {
		t.Fatalf("missing upstream commit = %v %v, want not found and no error", found, err)
	}

	since, until := mustTime(t, "2026-09-01T00:00:00Z"), mustTime(t, "2026-09-08T00:00:00Z")
	list, err := h.ForkCommits(ctx, since, until, 3)
	if err != nil {
		t.Fatal(err)
	}
	var shas []string
	for _, c := range list {
		shas = append(shas, c.SHA+":"+c.Subject)
	}
	if want := []string{"c1:one", "c2:two", "c3:three"}; !reflect.DeepEqual(shas, want) {
		t.Errorf("ForkCommits = %v, want %v (limit honoured)", shas, want)
	}
	if len(queries) == 0 || !strings.Contains(queries[0], "since=2026-09-01") || !strings.Contains(queries[0], "until=2026-09-08") {
		t.Errorf("list queries = %v, want the window passed", queries)
	}

	got, err := h.ForkCommit(ctx, "c2")
	if err != nil || got.SHA != "c2" || len(got.Files) != 1 {
		t.Fatalf("ForkCommit = %+v %v", got, err)
	}
}
