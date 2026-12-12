package upstreamwatch

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// fakeCandidateSource is an in-memory fork and upstream.
type fakeCandidateSource struct {
	forkPoint  time.Time
	prs        []ForkPR
	through    time.Time
	files      map[int][]ChangedFile
	head       UpstreamHead
	upstream   map[string]string
	origins    []UpstreamPR
	forkPoints int
	listedFrom []time.Time
	fileReads  []int
	filesErr   error
}

func (f *fakeCandidateSource) ForkPoint(context.Context) (time.Time, error) {
	f.forkPoints++
	return f.forkPoint, nil
}

func (f *fakeCandidateSource) MergedForkPRs(_ context.Context, since time.Time) (MergedListing, error) {
	f.listedFrom = append(f.listedFrom, since)
	var out []ForkPR
	for _, pr := range f.prs {
		if !pr.MergedAt.Before(since) {
			out = append(out, pr)
		}
	}
	slices.SortFunc(out, func(a, b ForkPR) int { return a.MergedAt.Compare(b.MergedAt) })
	return MergedListing{PRs: out, Through: f.through}, nil
}

func (f *fakeCandidateSource) ForkPRFiles(_ context.Context, number int) ([]ChangedFile, error) {
	f.fileReads = append(f.fileReads, number)
	if f.filesErr != nil {
		return nil, f.filesErr
	}
	return f.files[number], nil
}

func (f *fakeCandidateSource) UpstreamHead(context.Context) (UpstreamHead, error) {
	return f.head, nil
}

func (f *fakeCandidateSource) UpstreamFile(_ context.Context, _, path string) (string, bool, error) {
	content, ok := f.upstream[path]
	return content, ok, nil
}

func (f *fakeCandidateSource) ForkOriginPRs(context.Context) ([]UpstreamPR, error) {
	return f.origins, nil
}

// fakeLabeler records the writes to fork PRs.
type fakeLabeler struct {
	labels   map[int]bool
	comments map[int][]string
	addErr   error
}

func (l *fakeLabeler) AddLabel(_ context.Context, number int, label string) error {
	if l.addErr != nil {
		return l.addErr
	}
	if label != config.UpstreamCandidateLabel {
		return errors.New("unexpected label " + label)
	}
	if l.labels == nil {
		l.labels = map[int]bool{}
	}
	l.labels[number] = true
	return nil
}

func (l *fakeLabeler) RemoveLabel(_ context.Context, number int, _ string) error {
	delete(l.labels, number)
	return nil
}

func (l *fakeLabeler) Comment(_ context.Context, number int, body string) error {
	if l.comments == nil {
		l.comments = map[int][]string{}
	}
	l.comments[number] = append(l.comments[number], body)
	return nil
}

const (
	upstreamA = "package a\n\nfunc A() int {\n\treturn 1\n}\n"
	fixedA    = "package a\n\nfunc A() int {\n\treturn 2\n}\n"
)

// fixA is the fork's fix of pkg/a.go: A returns 2 instead of 1.
func fixA() ChangedFile {
	return ChangedFile{Path: "pkg/a.go", Status: "modified", Changes: 2, Patch: strings.Join([]string{
		"@@ -2,4 +2,4 @@",
		"",
		" func A() int {",
		"-\treturn 1",
		"+\treturn 2",
		" }",
	}, "\n")}
}

func hivePR(n int, title string, at time.Time) ForkPR {
	return ForkPR{Number: n, Title: title, Author: "hive-bot", URL: "https://github.com/me/widgets/pull/" + strconv.Itoa(n), MergedAt: at}
}

func candidateSource(prs ...ForkPR) *fakeCandidateSource {
	src := &fakeCandidateSource{
		forkPoint: t0,
		prs:       prs,
		through:   t0.Add(72 * time.Hour),
		files:     map[int][]ChangedFile{},
		head:      UpstreamHead{Branch: "main", SHA: "0123456789abcdef0123"},
		upstream:  map[string]string{"pkg/a.go": upstreamA},
	}
	for _, pr := range prs {
		src.files[pr.Number] = []ChangedFile{fixA()}
	}
	return src
}

func candidates(src *fakeCandidateSource, store Store, writer CandidateLabeler, now time.Time, mutate ...func(*CandidateOptions)) *Candidates {
	opts := CandidateOptions{
		Repo: "widgets", Fork: "me/widgets", Upstream: testUpstream,
		IsHiveLogin: func(login string) bool { return login == "hive-bot" },
		Now:         func() time.Time { return now },
	}
	for _, m := range mutate {
		m(&opts)
	}
	return NewCandidates(opts, src, store, writer)
}

func TestCandidatesLabelsFixUpstreamStillNeeds(t *testing.T) {
	pr := hivePR(10, "🐛 fix: A returns 2", t0.Add(time.Hour))
	pr.Body = "Fixes #7"
	src := candidateSource(pr)
	src.files[10] = append(src.files[10],
		ChangedFile{Path: "pkg/a_test.go", Status: "modified", Patch: "@@ -1 +1 @@\n-x\n+y"},
		ChangedFile{Path: "docs/a.md", Status: "added", Patch: "@@ -0,0 +1 @@\n+doc"},
	)
	store, writer := &memStore{}, &fakeLabeler{}
	now := t0.Add(48 * time.Hour)

	res, err := candidates(src, store, writer, now).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Equal(res.Labeled, []int{10}) || len(res.Checked) != 0 || !res.Start.Equal(t0) {
		t.Fatalf("result = %+v, want #10 labelled, scanning from the fork point", res)
	}
	if !writer.labels[10] || len(writer.comments[10]) != 1 {
		t.Fatalf("writes = labels %v comments %v, want one label and one comment on #10", writer.labels, writer.comments)
	}
	body := writer.comments[10][0]
	for _, want := range []string{candidateMarker, "`up/widgets`", "`main` at `0123456`", "- `pkg/a.go`", "Nothing was sent upstream"} {
		if !strings.Contains(body, want) {
			t.Errorf("comment lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "a_test.go") || strings.Contains(body, "docs/a.md") {
		t.Errorf("comment lists non-code files:\n%s", body)
	}
	cs := store.state["widgets"].Candidates
	rec := cs.Records[10]
	if rec == nil || rec.Status != CandidateOpen || !rec.Labeled || rec.Issue != 7 || !rec.Backfill ||
		!slices.Equal(rec.Files, []string{"pkg/a.go"}) || rec.Branch != "main" {
		t.Fatalf("record = %+v, want a labelled backfilled candidate closing #7", rec)
	}
	if !cs.Cursor.Equal(src.through) || !cs.EnabledAt.Equal(now) {
		t.Errorf("cursor/enabled = %v/%v, want %v/%v", cs.Cursor, cs.EnabledAt, src.through, now)
	}

	// A second pass neither re-checks nor re-labels the PR.
	src.fileReads = nil
	if _, err := candidates(src, store, writer, now.Add(time.Hour)).Run(context.Background()); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if len(src.fileReads) != 0 || len(writer.comments[10]) != 1 {
		t.Errorf("second pass read %v and left %d comments, want nothing new", src.fileReads, len(writer.comments[10]))
	}
}

func TestCandidatesOutcomesThatAreNotLabelled(t *testing.T) {
	cases := []struct {
		name     string
		upstream map[string]string
		files    []ChangedFile
		origins  []UpstreamPR
		status   CandidateStatus
		reason   string
	}{
		{name: "upstream already carries it", upstream: map[string]string{"pkg/a.go": fixedA},
			status: CandidateUpstream, reason: "upstream already carries the change"},
		{name: "upstream diverged", upstream: map[string]string{"pkg/a.go": "package a\n\nfunc A() int {\n\treturn 3\n}\n"},
			status: CandidateNotApplicable, reason: "pkg/a.go: hunk 1 does not apply"},
		{name: "file missing upstream", upstream: map[string]string{},
			status: CandidateNotApplicable, reason: "pkg/a.go: does not exist upstream"},
		{name: "whitespace differs", upstream: map[string]string{"pkg/a.go": "package a\n\nfunc A() int {\n    return 1\n}\n"},
			status: CandidateNotApplicable, reason: "hunk 1 does not apply"},
		{name: "docs and tests only", files: []ChangedFile{
			{Path: "README.md", Status: "modified", Patch: "@@ -1 +1 @@\n-a\n+b"},
			{Path: "pkg/a_test.go", Status: "modified", Patch: "@@ -1 +1 @@\n-a\n+b"},
			{Path: ".github/workflows/ci.yml", Status: "modified", Patch: "@@ -1 +1 @@\n-a\n+b"},
		}, status: CandidateNoCode, reason: "no code changes"},
		{name: "sent upstream from the fork", origins: []UpstreamPR{
			{Number: 49, Body: "Carries me/widgets#100, fame/widgets#10 and https://github.com/me/widgets/pull/101"},
			{Number: 50, Body: "Port of https://github.com/me/widgets/pull/10"},
		}, status: CandidateSent, reason: "sent upstream as up/widgets#50 (open)"},
		{name: "sent upstream with the same patch", origins: []UpstreamPR{
			{Number: 51, Title: "fix A", Files: []ChangedFile{fixA()}},
		}, status: CandidateSent, reason: "sent upstream as up/widgets#51"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := candidateSource(hivePR(10, "fix(a): A returns 2", t0.Add(time.Hour)))
			if tc.upstream != nil {
				src.upstream = tc.upstream
			}
			if tc.files != nil {
				src.files[10] = tc.files
			}
			src.origins = tc.origins
			store, writer := &memStore{}, &fakeLabeler{}
			res, err := candidates(src, store, writer, t0.Add(48*time.Hour)).Run(context.Background())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(res.Labeled) != 0 || !slices.Equal(res.Checked, []int{10}) || len(writer.labels) != 0 || len(writer.comments) != 0 {
				t.Fatalf("result %+v, writes %v %v: want #10 checked and left alone", res, writer.labels, writer.comments)
			}
			rec := store.state["widgets"].Candidates.Records[10]
			if rec.Status != tc.status || !strings.Contains(rec.Reason, tc.reason) {
				t.Errorf("record = %s %q, want %s containing %q", rec.Status, rec.Reason, tc.status, tc.reason)
			}
		})
	}
}

func TestCandidatesSkipsNonFixAndNonHivePRs(t *testing.T) {
	human := hivePR(12, "🐛 fix: by a person", t0.Add(2*time.Hour))
	human.Author = "alice"
	labelled := hivePR(13, "[core] 🐛 fix: labelled hive", t0.Add(3*time.Hour))
	labelled.Author, labelled.Labels = "alice", []string{"author/hive"}
	src := candidateSource(
		hivePR(11, "✨ feature: not a fix", t0.Add(time.Hour)),
		human,
		labelled,
		hivePR(14, "fixup the thing", t0.Add(4*time.Hour)),
	)
	store := &memStore{}
	res, err := candidates(src, store, &fakeLabeler{}, t0.Add(48*time.Hour)).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Equal(src.fileReads, []int{13}) || !slices.Equal(res.Labeled, []int{13}) {
		t.Errorf("read %v labelled %v, want only #13 (a fix labelled hive-authored)", src.fileReads, res.Labeled)
	}
	if n := len(store.state["widgets"].Candidates.Records); n != 1 {
		t.Errorf("records = %d, want only the checked #13", n)
	}
}

// Turning the setting on backfills the fork's earlier fixes oldest first,
// capped per pass, and resumes where the cap stopped it.
func TestCandidatesBackfillIsCappedAndResumes(t *testing.T) {
	src := candidateSource(
		hivePR(1, "🐛 fix: one", t0.Add(1*time.Hour)),
		hivePR(2, "🐛 fix: two", t0.Add(2*time.Hour)),
		hivePR(3, "🐛 fix: three", t0.Add(3*time.Hour)),
	)
	store, writer := &memStore{}, &fakeLabeler{}
	enabled := t0.Add(48 * time.Hour)
	src.through = enabled
	capTwo := func(o *CandidateOptions) { o.MaxChecksPerRun = 2 }

	res, err := candidates(src, store, writer, enabled, capTwo).Run(context.Background())
	if err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if !slices.Equal(res.Labeled, []int{1, 2}) || !res.Capped || res.Remaining != 1 || !res.Backfilling {
		t.Fatalf("first pass = %+v, want #1 and #2, capped with 1 left, backfilling", res)
	}
	cs := store.state["widgets"].Candidates
	if !cs.Cursor.Equal(t0.Add(2 * time.Hour)) {
		t.Fatalf("cursor = %v, want the merge time of #2", cs.Cursor)
	}

	// A fix merged after the setting went on is not a backfill.
	src.prs = append(src.prs, hivePR(4, "🐛 fix: four", enabled.Add(time.Hour)))
	src.files[4] = []ChangedFile{fixA()}
	src.through = enabled.Add(2 * time.Hour)
	res, err = candidates(src, store, writer, enabled.Add(2*time.Hour), capTwo).Run(context.Background())
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if !slices.Equal(res.Labeled, []int{3, 4}) || res.Capped || res.Backfilling {
		t.Fatalf("second pass = %+v, want #3 and #4, done backfilling", res)
	}
	if !src.listedFrom[1].Equal(t0.Add(2 * time.Hour)) {
		t.Errorf("second pass listed from %v, want the saved cursor", src.listedFrom[1])
	}
	if src.forkPoints != 1 {
		t.Errorf("fork point read %d times, want once", src.forkPoints)
	}
	if !cs.Records[3].Backfill || store.state["widgets"].Candidates.Records[4].Backfill {
		t.Errorf("backfill flags = #3 %v #4 %v, want true/false", cs.Records[3].Backfill, store.state["widgets"].Candidates.Records[4].Backfill)
	}
}

func TestCandidatesSinceSetsAndRestartsTheScan(t *testing.T) {
	src := candidateSource(hivePR(1, "🐛 fix: old", t0.Add(time.Hour)), hivePR(2, "🐛 fix: new", t0.Add(30*time.Hour)))
	store := &memStore{}
	since := func(at time.Time) func(*CandidateOptions) {
		return func(o *CandidateOptions) { o.Since = at }
	}
	res, err := candidates(src, store, &fakeLabeler{}, t0.Add(48*time.Hour), since(t0.Add(24*time.Hour))).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if src.forkPoints != 0 || !slices.Equal(res.Labeled, []int{2}) {
		t.Fatalf("fork point reads %d, labelled %v: want candidates_since to skip the fork point and #1", src.forkPoints, res.Labeled)
	}
	// Moving candidates_since earlier restarts the scan from there.
	res, err = candidates(src, store, &fakeLabeler{}, t0.Add(49*time.Hour), since(t0)).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Start.Equal(t0) || !slices.Equal(res.Labeled, []int{1}) {
		t.Errorf("restarted pass = %+v, want a scan from t0 labelling #1", res)
	}
}

// A failed write records nothing and keeps the cursor before the PR, so the
// next pass tries it again.
func TestCandidatesRetryAfterWriteFailure(t *testing.T) {
	src := candidateSource(hivePR(10, "🐛 fix: A", t0.Add(time.Hour)))
	store, writer := &memStore{}, &fakeLabeler{addErr: errors.New("boom")}
	if _, err := candidates(src, store, writer, t0.Add(48*time.Hour)).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Run err = %v, want the label failure", err)
	}
	cs := store.state["widgets"].Candidates
	if cs.Records[10] != nil || !cs.Cursor.Equal(t0) {
		t.Fatalf("after failure: record %+v cursor %v, want none and the fork point", cs.Records[10], cs.Cursor)
	}
	writer.addErr = nil
	res, err := candidates(src, store, writer, t0.Add(49*time.Hour)).Run(context.Background())
	if err != nil || !slices.Equal(res.Labeled, []int{10}) {
		t.Fatalf("retry = %+v, %v; want #10 labelled", res, err)
	}
}

// A labelled candidate is checked again once a day; when the upstream picks
// the change up the label comes off with a note saying why.
func TestCandidatesRecheckRemovesLabel(t *testing.T) {
	src := candidateSource(hivePR(10, "🐛 fix: A", t0.Add(time.Hour)))
	store, writer := &memStore{}, &fakeLabeler{}
	now := t0.Add(48 * time.Hour)
	if _, err := candidates(src, store, writer, now).Run(context.Background()); err != nil || !writer.labels[10] {
		t.Fatalf("first Run: %v, labels %v", err, writer.labels)
	}

	src.upstream["pkg/a.go"] = fixedA
	src.origins = []UpstreamPR{{Number: 41, Merged: true, Body: "Upstreams me/widgets#10"}}
	res, err := candidates(src, store, writer, now.Add(time.Hour)).Run(context.Background())
	if err != nil || res.Rechecked != 0 || !writer.labels[10] {
		t.Fatalf("early pass = %+v, %v; want no recheck within a day", res, err)
	}

	res, err = candidates(src, store, writer, now.Add(25*time.Hour)).Run(context.Background())
	if err != nil {
		t.Fatalf("recheck Run: %v", err)
	}
	if res.Rechecked != 1 || !slices.Equal(res.Unlabeled, []int{10}) || writer.labels[10] {
		t.Fatalf("recheck = %+v, labels %v; want #10 unlabelled", res, writer.labels)
	}
	note := writer.comments[10][1]
	if !strings.Contains(note, candidateRemovedMarker) || !strings.Contains(note, "`up/widgets#41`") {
		t.Errorf("removal note = %q, want the marker and the upstream PR in a code span", note)
	}
	rec := store.state["widgets"].Candidates.Records[10]
	if rec.Labeled || rec.Status != CandidateUpstream || rec.UpstreamPR != 41 || !rec.UnlabeledAt.Equal(now.Add(25*time.Hour)) {
		t.Errorf("record = %+v, want unlabelled, upstream via #41", rec)
	}
	sum, ok := store.state.CandidateSummary("widgets", 0)
	if !ok || len(sum.Open) != 0 || sum.Counts[CandidateUpstream] != 1 {
		t.Errorf("summary = %+v, want no open candidates and one upstream", sum)
	}
}

func TestCandidatesRecheckFixedAnotherWay(t *testing.T) {
	src := candidateSource(hivePR(10, "🐛 fix: A", t0.Add(time.Hour)))
	store, writer := &memStore{}, &fakeLabeler{}
	now := t0.Add(48 * time.Hour)
	if _, err := candidates(src, store, writer, now).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	src.upstream["pkg/a.go"] = "package a\n\nfunc A() int {\n\treturn 42\n}\n"
	if _, err := candidates(src, store, writer, now.Add(25*time.Hour)).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	note := writer.comments[10][1]
	if writer.labels[10] || !strings.Contains(note, "no longer applies to the upstream (pkg/a.go: hunk 1 does not apply)") {
		t.Errorf("labels %v note %q, want the label off because the diff stopped applying", writer.labels, note)
	}
}

// Rechecks run least recently checked first, up to the per-pass cap; a
// candidate sent upstream from the fork loses its label with a note naming
// the upstream PR.
func TestCandidatesRecheckCappedAndSentUpstream(t *testing.T) {
	src := candidateSource(hivePR(11, "🐛 fix: A", t0.Add(2*time.Hour)), hivePR(10, "🐛 fix: A again", t0.Add(time.Hour)))
	store, writer := &memStore{}, &fakeLabeler{}
	now := t0.Add(48 * time.Hour)
	if _, err := candidates(src, store, writer, now).Run(context.Background()); err != nil || !writer.labels[10] || !writer.labels[11] {
		t.Fatalf("first Run: %v, labels %v", err, writer.labels)
	}

	src.origins = []UpstreamPR{{Number: 41, Body: "Ports me/widgets#10"}}
	capOne := func(o *CandidateOptions) { o.MaxChecksPerRun = 1 }
	res, err := candidates(src, store, writer, now.Add(25*time.Hour), capOne).Run(context.Background())
	if err != nil {
		t.Fatalf("recheck Run: %v", err)
	}
	if res.Rechecked != 1 || !slices.Equal(res.Unlabeled, []int{10}) || writer.labels[10] || !writer.labels[11] {
		t.Fatalf("recheck = %+v, labels %v; want only #10 rechecked and unlabelled", res, writer.labels)
	}
	if note := writer.comments[10][1]; !strings.Contains(note, "the change was sent upstream as `up/widgets#41`") {
		t.Errorf("removal note = %q, want the open upstream PR named", note)
	}
	rec := store.state["widgets"].Candidates.Records[10]
	if rec.Status != CandidateSent || rec.UpstreamPR != 41 || rec.Reason != "sent upstream as up/widgets#41 (open)" {
		t.Errorf("record = %+v, want sent as #41", rec)
	}
}

// A recheck that cannot read the PR fails the pass and leaves the label and
// record alone for the next pass.
func TestCandidatesRecheckReadFailureKeepsLabel(t *testing.T) {
	src := candidateSource(hivePR(10, "🐛 fix: A", t0.Add(time.Hour)))
	store, writer := &memStore{}, &fakeLabeler{}
	now := t0.Add(48 * time.Hour)
	if _, err := candidates(src, store, writer, now).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	src.filesErr = errors.New("boom")
	res, err := candidates(src, store, writer, now.Add(25*time.Hour)).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "recheck upstream candidates: fork PR #10") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Run err = %v, want the recheck read failure", err)
	}
	rec := store.state["widgets"].Candidates.Records[10]
	if res.Rechecked != 0 || !writer.labels[10] || !rec.Labeled || rec.Status != CandidateOpen || !rec.CheckedAt.Equal(now) {
		t.Errorf("after failure: result %+v labels %v record %+v, want everything unchanged", res, writer.labels, rec)
	}
}

func TestCandidateSummary(t *testing.T) {
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	state := State{
		"bare": {},
		"widgets": {Candidates: &CandidateState{
			Since: t0, Cursor: at(10), EnabledAt: at(20), LastRunAt: at(30),
			Records: map[int]*CandidateRecord{
				1: {PR: 1, Status: CandidateOpen, Labeled: true, MergedAt: at(1), CheckedAt: at(5)},
				2: {PR: 2, Status: CandidateOpen, Labeled: true, MergedAt: at(3), CheckedAt: at(4)},
				3: {PR: 3, Status: CandidateUpstream, MergedAt: at(2), CheckedAt: at(6)},
				4: {PR: 4, Status: CandidateNoCode, MergedAt: at(2), CheckedAt: at(6)},
				5: nil,
			},
		}},
	}
	for _, key := range []string{"missing", "bare"} {
		if _, ok := state.CandidateSummary(key, 0); ok {
			t.Errorf("CandidateSummary(%q) ok, want false before any pass", key)
		}
	}
	sum, ok := state.CandidateSummary("widgets", 3)
	if !ok || !sum.Backfilling || !sum.LastRunAt.Equal(at(30)) {
		t.Fatalf("summary = %+v, %v; want a backfilling summary", sum, ok)
	}
	prs := func(recs []CandidateRecord) []int {
		var out []int
		for _, r := range recs {
			out = append(out, r.PR)
		}
		return out
	}
	if got := prs(sum.Open); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("open = %v, want newest merge first", got)
	}
	if got := prs(sum.Recent); !slices.Equal(got, []int{4, 3, 1}) {
		t.Errorf("recent = %v, want newest check first, capped at 3", got)
	}
	if sum.Counts[CandidateOpen] != 2 || sum.Counts[CandidateUpstream] != 1 || sum.Counts[CandidateNoCode] != 1 {
		t.Errorf("counts = %v", sum.Counts)
	}
}

func TestMentionsRef(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"ports me/widgets#10.", true},
		{"me/widgets#10", true},
		{"ports me/widgets#100", false},
		{"me/widgets#101 and me/widgets#10", true},
		{"nothing here", false},
		{"fame/widgets#10", false},
		{"fame/widgets#10 then (me/widgets#10)", true},
	}
	for _, tc := range cases {
		if got := mentionsRef(tc.text, "me/widgets#10"); got != tc.want {
			t.Errorf("mentionsRef(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}
