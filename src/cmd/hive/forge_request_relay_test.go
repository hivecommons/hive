package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
)

// fakeRelayWriter records the writes the relay makes.
type fakeRelayWriter struct {
	specs    []forge.ChangeRequestSpec
	issues   []string
	labels   [][]string
	comments []string
	removed  []string
	closed   []int
	edits    []fakeEditCall
	reviews  []fakePostedReview
	replies  []fakePostedReply
	crErr    error
	issueErr error
	closeErr error
	existed  bool
	writeErr error
}

// fakeEditCall is one edit_pr the writer performed.
type fakeEditCall struct {
	repo   string
	number int
	title  *string
	body   *string
}

// fakePostedReview is one PR-level review the writer posted.
type fakePostedReview struct {
	repo   string
	number int
	event  forge.ReviewEvent
	body   string
}

// fakePostedReply is one review-thread reply the writer posted.
type fakePostedReply struct {
	repo      string
	number    int
	commentID int64
	body      string
}

func (f *fakeRelayWriter) CreateIssueComment(_ context.Context, _ string, _ int, body string) error {
	f.comments = append(f.comments, body)
	return f.writeErr
}

func (f *fakeRelayWriter) AddLabels(_ context.Context, _ string, _ int, labels []string) error {
	f.labels = append(f.labels, labels)
	return f.writeErr
}

func (f *fakeRelayWriter) RemoveLabel(_ context.Context, _ string, _ int, label string) error {
	f.removed = append(f.removed, label)
	return f.writeErr
}

func (f *fakeRelayWriter) CloseIssue(_ context.Context, _ string, number int) error {
	f.closed = append(f.closed, number)
	return f.closeErr
}

func (f *fakeRelayWriter) EditChangeRequest(_ context.Context, repo string, number int, title, body *string) error {
	f.edits = append(f.edits, fakeEditCall{repo: repo, number: number, title: title, body: body})
	return f.writeErr
}

func (f *fakeRelayWriter) PostChangeRequestReview(_ context.Context, repo string, number int, event forge.ReviewEvent, body string) error {
	f.reviews = append(f.reviews, fakePostedReview{repo: repo, number: number, event: event, body: body})
	return f.writeErr
}

func (f *fakeRelayWriter) ReplyToChangeRequestReviewComment(_ context.Context, repo string, number int, commentID int64, body string) error {
	f.replies = append(f.replies, fakePostedReply{repo: repo, number: number, commentID: commentID, body: body})
	return f.writeErr
}

func (f *fakeRelayWriter) CreateIssue(_ context.Context, _ string, title, _ string, labels []string) (forge.IssueRef, error) {
	f.issues = append(f.issues, title)
	f.labels = append(f.labels, labels)
	if f.issueErr != nil && !errors.Is(f.issueErr, forge.ErrLabelsNotApplied) {
		return forge.IssueRef{}, f.issueErr
	}
	return forge.IssueRef{Number: 77, URL: "https://fj.example/acme/widgets/issues/77"}, f.issueErr
}

func (f *fakeRelayWriter) CreateChangeRequest(_ context.Context, _ string, spec forge.ChangeRequestSpec) (forge.ChangeRequestRef, error) {
	f.specs = append(f.specs, spec)
	if f.crErr != nil && !errors.Is(f.crErr, forge.ErrLabelsNotApplied) {
		return forge.ChangeRequestRef{}, f.crErr
	}
	return forge.ChangeRequestRef{Number: 42, URL: "https://fj.example/acme/widgets/pulls/42", AlreadyExisted: f.existed}, f.crErr
}

type relayHarness struct {
	relay  *forgeRequestRelay
	writer *fakeRelayWriter
	cfg    *config.Config
}

func newRelayHarness(t *testing.T) *relayHarness {
	t.Helper()
	h := newRelayHarnessWithConfig(t, forgejoOnlyConfig("https://fj.example"))
	prev := forgeRelayWriterForRepo
	t.Cleanup(func() { forgeRelayWriterForRepo = prev })
	forgeRelayWriterForRepo = func(*config.Config, string) (forgeRelayWriter, error) { return h.writer, nil }
	return h
}

// newRelayHarnessWithConfig builds the relay harness on cfg without
// substituting the writer, so a test can drive the real adapter a repo's
// forge builds (the GitLab create seams, #22081).
func newRelayHarnessWithConfig(t *testing.T, cfg *config.Config) *relayHarness {
	t.Helper()
	h := &relayHarness{writer: &fakeRelayWriter{}, cfg: cfg}

	uid := os.Getuid()
	ownerOnly := func(agent string, fileUID int) error {
		if agent != "worker" || fileUID != uid {
			return fmt.Errorf("agent %q (uid %d) may not write", agent, fileUID)
		}
		return nil
	}
	h.relay = newForgeRequestRelay(func() *config.Config { return h.cfg },
		ownerOnly,
		func(agent string, fileUID int, _ string) error { return ownerOnly(agent, fileUID) },
		discardLogger())
	h.relay.prDir = t.TempDir()
	h.relay.issueDir = t.TempDir()
	h.relay.pushDir = t.TempDir()
	h.relay.reviewDir = t.TempDir()
	h.relay.mergeDir = t.TempDir()
	h.relay.cloneDir = t.TempDir()
	h.relay.readDir = t.TempDir()
	h.relay.openedPath = filepath.Join(t.TempDir(), "opened.json")
	return h
}

func writeRelayRequest(t *testing.T, dir, name string, req any) string {
	t.Helper()
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readRelayResult(t *testing.T, reqPath string, into any) {
	t.Helper()
	b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("no result for %s: %v", reqPath, err)
	}
	if err := json.Unmarshal(b, into); err != nil {
		t.Fatal(err)
	}
}

func assertExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Stat(path)
	if got := err == nil; got != want {
		t.Errorf("%s exists = %v, want %v", path, got, want)
	}
}

func goodPR() github.PRRequest {
	return github.PRRequest{Repo: "widgets", Head: "fix-1", Title: "fix: one", Body: "Fixes #1", Agent: "worker"}
}

func TestForgeRelayOpensHeldPR(t *testing.T) {
	h := newRelayHarness(t)
	path := writeRelayRequest(t, h.relay.prDir, "a.json", goodPR())
	h.relay.scanOnce(context.Background())

	if len(h.writer.specs) != 1 {
		t.Fatalf("specs = %v", h.writer.specs)
	}
	spec := h.writer.specs[0]
	if spec.Head != "fix-1" || spec.Title != "fix: one" || spec.Body != "Fixes #1" {
		t.Errorf("spec = %+v", spec)
	}
	if len(spec.Labels) != 1 || spec.Labels[0] != github.ReadyForReviewLabelName() {
		t.Errorf("labels = %v, want only the ready-for-review gate", spec.Labels)
	}
	var resp github.PRResponse
	readRelayResult(t, path, &resp)
	if !resp.OK || resp.Number != 42 || resp.Error != "" {
		t.Errorf("resp = %+v", resp)
	}
	assertExists(t, path, false)
}

func TestForgeRelayPRLabelFailureIsReported(t *testing.T) {
	h := newRelayHarness(t)
	h.writer.crErr = fmt.Errorf("%w: boom", forge.ErrLabelsNotApplied)
	path := writeRelayRequest(t, h.relay.prDir, "a.json", goodPR())
	h.relay.scanOnce(context.Background())

	var resp github.PRResponse
	readRelayResult(t, path, &resp)
	if !resp.OK || resp.Number != 42 || !strings.Contains(resp.Error, "labels were not applied") {
		t.Errorf("resp = %+v, want an OK open that names the missing gate label", resp)
	}
	assertExists(t, path, false)
}

func TestForgeRelayPRRefusals(t *testing.T) {
	cases := map[string]struct {
		mutate func(*relayHarness, *github.PRRequest)
		suffix string
		errHas string
	}{
		"wrong agent": {func(_ *relayHarness, r *github.PRRequest) { r.Agent = "intruder" }, ".denied", "authorization denied"},
		"nil authz":   {func(h *relayHarness, _ *github.PRRequest) { h.relay.prAuthz = nil }, ".denied", "fail closed"},
		"unmanaged":   {func(_ *relayHarness, r *github.PRRequest) { r.Repo = "other" }, ".rejected", "not managed"},
		"paused": {func(h *relayHarness, _ *github.PRRequest) {
			h.cfg.Project.PausedRepos = []config.RepoPause{{Repo: "widgets"}}
		}, ".rejected", "repo rejected"},
		"detached head": {func(_ *relayHarness, r *github.PRRequest) { r.Head = "HEAD" }, ".rejected", "head rejected"},
		"empty body":    {func(_ *relayHarness, r *github.PRRequest) { r.Body = " " }, ".rejected", "title and a body"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newRelayHarness(t)
			req := goodPR()
			tc.mutate(h, &req)
			path := writeRelayRequest(t, h.relay.prDir, "a.json", req)
			h.relay.scanOnce(context.Background())

			if len(h.writer.specs) != 0 {
				t.Fatalf("opened a PR on a refused request: %v", h.writer.specs)
			}
			var resp github.PRResponse
			readRelayResult(t, path, &resp)
			if resp.OK || !strings.Contains(resp.Error, tc.errHas) {
				t.Errorf("resp = %+v, want an error containing %q", resp, tc.errHas)
			}
			assertExists(t, path+tc.suffix, true)
		})
	}
}

func TestForgeRelayPRBaseFailsClosed(t *testing.T) {
	tests := []struct {
		name       string
		base       string
		lookupErr  error
		listErr    error
		crs        []forge.ChangeRequest
		opened     []forgeOpenedChangeRequest
		rawOpened  string
		openedMode os.FileMode
		// openedAs replaces the record with a symlink to a valid record or a
		// directory ("symlink", "dir").
		openedAs   string
		wantOpen   bool
		wantLookup bool
		wantSuffix string
	}{
		{name: "implicit default", wantOpen: true},
		{name: "default", base: "main", wantOpen: true, wantLookup: true},
		{name: "qualified default", base: "refs/heads/main", wantOpen: true, wantLookup: true},
		{name: "unrelated branch", base: "topic", wantOpen: true, wantLookup: true},
		{name: "person branch", base: "person-fix", crs: []forge.ChangeRequest{{Number: 7, Author: "person"}}, wantLookup: true, wantSuffix: ".rejected"},
		{name: "qualified person branch", base: "refs/heads/person-fix", crs: []forge.ChangeRequest{{Number: 7, Author: "person"}}, wantLookup: true, wantSuffix: ".rejected"},
		{name: "merge commit exemption", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "person", Labels: []string{"merge-method/merge"}}}, wantOpen: true, wantLookup: true},
		{name: "unknown author", base: "topic", crs: []forge.ChangeRequest{{Number: 7}}, wantLookup: true},
		{name: "hive-authored per record", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, opened: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 7, Head: "topic"}}, wantOpen: true, wantLookup: true},
		{name: "hive-authored qualified base", base: "refs/heads/topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, opened: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 7, Head: "topic"}}, wantOpen: true, wantLookup: true},
		{name: "record for another number", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, opened: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 8, Head: "topic"}}, wantLookup: true, wantSuffix: ".rejected"},
		{name: "record for another head", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, opened: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 7, Head: "other"}}, wantLookup: true, wantSuffix: ".rejected"},
		{name: "record for another repo", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, opened: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/gadgets", Number: 7, Head: "topic"}}, wantLookup: true, wantSuffix: ".rejected"},
		{name: "hive record and a person's PR", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}, {Number: 9, Author: "person"}}, opened: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 7, Head: "topic"}}, wantLookup: true, wantSuffix: ".rejected"},
		{name: "unknown author with record", base: "topic", crs: []forge.ChangeRequest{{Number: 7}}, opened: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 7, Head: "topic"}}, wantLookup: true},
		{name: "unreadable record", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, rawOpened: "{not json", wantLookup: true},
		{name: "record writable by others", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, opened: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 7, Head: "topic"}}, openedMode: 0o666, wantLookup: true},
		{name: "record for another forge instance", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, opened: []forgeOpenedChangeRequest{{Forge: "https://other.example", Repo: "acme/widgets", Number: 7, Head: "topic"}}, wantLookup: true, wantSuffix: ".rejected"},
		{name: "legacy record without forge instance", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, rawOpened: `[{"repo":"acme/widgets","number":7,"head":"topic"}]`, wantLookup: true, wantSuffix: ".rejected"},
		{name: "symlinked record", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, opened: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 7, Head: "topic"}}, openedAs: "symlink", wantLookup: true},
		{name: "directory at record path", base: "topic", crs: []forge.ChangeRequest{{Number: 7, Author: "hive-bot"}}, openedAs: "dir", wantLookup: true},
		{name: "listing failure", base: "topic", listErr: errors.New("forge unavailable"), wantLookup: true},
		{name: "default lookup failure", base: "main", lookupErr: errors.New("forge unavailable"), wantLookup: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newRelayHarness(t)
			if tt.opened != nil || tt.rawOpened != "" {
				raw := []byte(tt.rawOpened)
				if tt.opened != nil {
					var err error
					if raw, err = json.Marshal(tt.opened); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(h.relay.openedPath, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				if tt.openedMode != 0 {
					if err := os.Chmod(h.relay.openedPath, tt.openedMode); err != nil {
						t.Fatal(err)
					}
				}
			}
			placeOpenedRecordAs(t, h.relay.openedPath, tt.openedAs)
			prev := forgeRepoDefaultBranch
			t.Cleanup(func() { forgeRepoDefaultBranch = prev })
			lookups := 0
			forgeRepoDefaultBranch = func(_ context.Context, _ *config.Config, _ string) (string, error) {
				lookups++
				return "main", tt.lookupErr
			}
			prevList := forgeRepoChangeRequestsForSource
			t.Cleanup(func() { forgeRepoChangeRequestsForSource = prevList })
			forgeRepoChangeRequestsForSource = func(_ context.Context, _ *config.Config, _, branch string) ([]forge.ChangeRequest, error) {
				if branch != strings.TrimPrefix(tt.base, "refs/heads/") {
					t.Errorf("looked up branch %q", branch)
				}
				return tt.crs, tt.listErr
			}
			req := goodPR()
			req.Base = tt.base
			path := writeRelayRequest(t, h.relay.prDir, "a.json", req)
			h.relay.scanOnce(context.Background())

			var resp github.PRResponse
			readRelayResult(t, path, &resp)
			if (lookups > 0) != tt.wantLookup {
				t.Fatalf("default branch lookups = %d, want lookup %v", lookups, tt.wantLookup)
			}
			if tt.wantOpen {
				if !resp.OK || len(h.writer.specs) != 1 {
					t.Fatalf("resp = %+v, writes = %+v, want an opened PR", resp, h.writer.specs)
				}
				assertExists(t, path, false)
				return
			}
			if resp.OK || len(h.writer.specs) != 0 || !strings.Contains(resp.Error, github.GatePersonPRBase) {
				t.Fatalf("resp = %+v, writes = %+v, want a person's-PR base refusal", resp, h.writer.specs)
			}
			if tt.wantSuffix != "" {
				assertExists(t, path+tt.wantSuffix, true)
				assertExists(t, path, false)
			} else {
				assertExists(t, path, true)
				if (tt.lookupErr != nil || tt.listErr != nil) && !strings.Contains(resp.Error, "forge unavailable") {
					t.Fatalf("resp = %+v, want retryable lookup failure", resp)
				}
				for i := 1; i < forgeRelayMaxAttempts; i++ {
					h.relay.scanOnce(context.Background())
				}
				assertExists(t, path+".failed", true)
				if len(h.writer.specs) != 0 {
					t.Fatalf("opened PR after lookup failures: %+v", h.writer.specs)
				}
			}
		})
	}
}

func TestForgeRelayRecordsOpenedChangeRequests(t *testing.T) {
	tests := []struct {
		name    string
		repo    string
		existed bool
		crErr   error
		want    []forgeOpenedChangeRequest
	}{
		{name: "new change request", repo: "widgets", want: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 42, Head: "fix-1"}}},
		{name: "qualified repo", repo: "acme/widgets", want: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 42, Head: "fix-1"}}},
		{name: "reused change request is not recorded", repo: "widgets", existed: true},
		// Opened without its review gate label is still opened by the hive.
		{name: "labels not applied", repo: "widgets", crErr: fmt.Errorf("%w: boom", forge.ErrLabelsNotApplied), want: []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 42, Head: "fix-1"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newRelayHarness(t)
			h.writer.existed = tt.existed
			h.writer.crErr = tt.crErr
			req := goodPR()
			req.Repo = tt.repo
			writeRelayRequest(t, h.relay.prDir, "a.json", req)
			h.relay.scanOnce(context.Background())
			if len(h.writer.specs) != 1 {
				t.Fatalf("specs = %+v, want one opened PR", h.writer.specs)
			}
			got, err := readForgeOpened(h.relay.openedPath)
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Fatalf("record = %+v, want %+v", got, tt.want)
			}
			if tt.want != nil {
				fi, err := os.Stat(h.relay.openedPath)
				if err != nil {
					t.Fatal(err)
				}
				if fi.Mode().Perm() != 0o600 {
					t.Fatalf("record mode = %v, want 0600", fi.Mode().Perm())
				}
			}
		})
	}
}

func TestForgeRelayPRTransientFailureRetriesThenQuarantines(t *testing.T) {
	h := newRelayHarness(t)
	h.writer.crErr = errors.New("forgejo API returned status 502")
	path := writeRelayRequest(t, h.relay.prDir, "a.json", goodPR())
	for i := 1; i < forgeRelayMaxAttempts; i++ {
		h.relay.scanOnce(context.Background())
		assertExists(t, path, true)
	}
	h.relay.scanOnce(context.Background())
	assertExists(t, path, false)
	assertExists(t, path+".failed", true)
	if len(h.writer.specs) != forgeRelayMaxAttempts {
		t.Errorf("attempts = %d, want %d", len(h.writer.specs), forgeRelayMaxAttempts)
	}
}

func TestForgeRelayMalformedAndUnsafeFiles(t *testing.T) {
	h := newRelayHarness(t)
	bad := filepath.Join(h.relay.prDir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A fresh unparsable file may be a write in progress: it is left alone.
	h.relay.scanOnce(context.Background())
	assertExists(t, bad, true)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(bad, old, old); err != nil {
		t.Fatal(err)
	}
	h.relay.scanOnce(context.Background())
	assertExists(t, bad+".bad", true)

	target := writeRelayRequest(t, t.TempDir(), "t.json", goodPR())
	link := filepath.Join(h.relay.prDir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	h.relay.scanOnce(context.Background())
	assertExists(t, link+".rejected", true)
	if len(h.writer.specs) != 0 {
		t.Errorf("opened a PR from an unsafe file: %v", h.writer.specs)
	}
}

func TestForgeRelayIssueKinds(t *testing.T) {
	h := newRelayHarness(t)
	dir := h.relay.issueDir
	create := writeRelayRequest(t, dir, "1.json", github.IssueRequest{Repo: "widgets", Title: "Broken widget rendering", Body: "Widgets disappear after the page reloads.", Labels: []string{"kind/bug"}, Agent: "worker"})
	comment := writeRelayRequest(t, dir, "2.json", github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 5, Body: "hi", Agent: "worker"})
	label := writeRelayRequest(t, dir, "3.json", github.IssueRequest{Kind: "label", Repo: "widgets", Number: 5, Labels: []string{"kind/bug"}, RemoveLabels: []string{"triage"}, Agent: "worker"})
	h.relay.scanOnce(context.Background())

	var resp github.IssueResponse
	readRelayResult(t, create, &resp)
	if !resp.OK || resp.Number != 77 {
		t.Errorf("create resp = %+v", resp)
	}
	if len(h.writer.issues) != 1 || h.writer.issues[0] != "Broken widget rendering" {
		t.Errorf("issues = %v", h.writer.issues)
	}
	if got := h.writer.labels[0]; len(got) != 2 || got[0] != "kind/bug" || got[1] != config.OriginLabelForAgent("worker") {
		t.Errorf("create labels = %v, want kind/bug and the agent's origin label", got)
	}
	if len(h.writer.comments) != 1 || h.writer.comments[0] != "hi" {
		t.Errorf("comments = %v", h.writer.comments)
	}
	if len(h.writer.removed) != 1 || h.writer.removed[0] != "triage" {
		t.Errorf("removed = %v", h.writer.removed)
	}
	for _, p := range []string{create, comment, label} {
		assertExists(t, p, false)
	}
}

func TestForgeRelayIssueCreateLabelFailureKeepsNumber(t *testing.T) {
	h := newRelayHarness(t)
	h.writer.issueErr = fmt.Errorf("%w: boom", forge.ErrLabelsNotApplied)
	path := writeRelayRequest(t, h.relay.issueDir, "1.json", github.IssueRequest{Repo: "widgets", Title: "Broken widget rendering", Body: "Widgets disappear after the page reloads.", Agent: "worker"})
	h.relay.scanOnce(context.Background())

	var resp github.IssueResponse
	readRelayResult(t, path, &resp)
	if !resp.OK || resp.Number != 77 || resp.Error == "" {
		t.Errorf("resp = %+v, want OK with the created number and the label error", resp)
	}
	assertExists(t, path, false)
}

func TestForgeRelayRejectsIssueProbesBeforeAuthorization(t *testing.T) {
	t.Setenv("HIVE_ISSUE_MIN_TITLE_LENGTH", "8")
	t.Setenv("HIVE_ISSUE_MIN_BODY_LENGTH", "20")
	cases := []struct {
		name, title, body, field string
		lowMinimums              bool
	}{
		{"short title", "broken", "Widgets disappear after the page reloads.", "title", false},
		{"short body", "Broken widget rendering", "broken", "body", false},
		{"x title", "x", "Widgets disappear after the page reloads.", "title", true},
		{"test title", "test", "Widgets disappear after the page reloads.", "title", true},
		{"foo title", "foo", "Widgets disappear after the page reloads.", "title", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.lowMinimums {
				t.Setenv("HIVE_ISSUE_MIN_TITLE_LENGTH", "1")
				t.Setenv("HIVE_ISSUE_MIN_BODY_LENGTH", "1")
			}
			h := newRelayHarness(t)
			authorized := false
			h.relay.issueAuthz = func(string, int, string) error {
				authorized = true
				return nil
			}
			path := writeRelayRequest(t, h.relay.issueDir, "1.json", github.IssueRequest{
				Repo: "widgets", Title: tc.title, Body: tc.body, Agent: "worker",
			})
			h.relay.scanOnce(context.Background())

			var resp github.IssueResponse
			readRelayResult(t, path, &resp)
			if resp.OK || !strings.Contains(strings.ToLower(resp.Error), tc.field) {
				t.Errorf("resp = %+v, want actionable %s error", resp, tc.field)
			}
			if authorized || len(h.writer.issues) != 0 {
				t.Errorf("rejected request reached authorization or forge: authorized=%v issues=%v", authorized, h.writer.issues)
			}
			assertExists(t, path, false)
			assertExists(t, path+".bad", true)
		})
	}
}

func TestForgeRelayIssueRefusals(t *testing.T) {
	cases := map[string]struct {
		req    github.IssueRequest
		nilAz  bool
		suffix string
		errHas string
	}{
		"gate label":      {github.IssueRequest{Kind: "label", Repo: "widgets", Number: 5, RemoveLabels: []string{"hold"}, Agent: "worker"}, false, ".bad", "hive-controlled"},
		"ready label":     {github.IssueRequest{Kind: "label", Repo: "widgets", Number: 5, RemoveLabels: []string{github.ReadyForReviewLabelName()}, Agent: "worker"}, false, ".bad", "hive-controlled"},
		"lgtm":            {github.IssueRequest{Kind: "label", Repo: "widgets", Number: 5, Labels: []string{"lgtm"}, Agent: "worker"}, false, ".bad", "hive-controlled"},
		"approved":        {github.IssueRequest{Kind: "label", Repo: "widgets", Number: 5, Labels: []string{"approved-direction"}, Agent: "worker"}, false, ".bad", "hive-controlled"},
		"needs-human off": {github.IssueRequest{Kind: "label", Repo: "widgets", Number: 5, RemoveLabels: []string{"needs-human"}, Agent: "worker"}, false, ".bad", "hive-controlled"},
		"stage on create": {github.IssueRequest{Repo: "widgets", Title: "Broken widget rendering", Body: "Widgets disappear after the page reloads.", Labels: []string{"stage/010-actionable"}, Agent: "worker"}, false, ".bad", "hive-controlled"},
		"no title":        {github.IssueRequest{Repo: "widgets", Agent: "worker"}, false, ".bad", "requires repo and title"},
		"no body":         {github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 5, Agent: "worker"}, false, ".bad", "requires repo, number, and body"},
		"no labels":       {github.IssueRequest{Kind: "label", Repo: "widgets", Number: 5, Agent: "worker"}, false, ".bad", "at least one label"},
		"unsupported":     {github.IssueRequest{Kind: "request_review", Repo: "widgets", Number: 5, Reviewers: []string{"alice"}, Agent: "worker"}, false, ".rejected", "not supported"},
		"wrong agent":     {github.IssueRequest{Repo: "widgets", Title: "Broken widget rendering", Body: "Widgets disappear after the page reloads.", Agent: "intruder"}, false, ".denied", "authorization denied"},
		"nil authz":       {github.IssueRequest{Repo: "widgets", Title: "Broken widget rendering", Body: "Widgets disappear after the page reloads.", Agent: "worker"}, true, ".denied", "fail closed"},
		"unmanaged":       {github.IssueRequest{Repo: "other", Title: "Broken widget rendering", Body: "Widgets disappear after the page reloads.", Agent: "worker"}, false, ".rejected", "not managed"},
		"out of scope":    {github.IssueRequest{Repo: "widgets", Title: "Broken widget rendering", Body: "Widgets disappear after the page reloads.", Agent: "worker"}, false, ".rejected", "repo rejected"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newRelayHarness(t)
			if tc.nilAz {
				h.relay.issueAuthz = nil
			}
			if name == "out of scope" {
				h.cfg.Project.PausedRepos = []config.RepoPause{{Repo: "widgets"}}
			}
			path := writeRelayRequest(t, h.relay.issueDir, "1.json", tc.req)
			h.relay.scanOnce(context.Background())

			if len(h.writer.issues)+len(h.writer.comments)+len(h.writer.labels)+len(h.writer.removed) != 0 {
				t.Fatalf("wrote on a refused request: %+v", h.writer)
			}
			var resp github.IssueResponse
			readRelayResult(t, path, &resp)
			if resp.OK || !strings.Contains(resp.Error, tc.errHas) {
				t.Errorf("resp = %+v, want an error containing %q", resp, tc.errHas)
			}
			assertExists(t, path+tc.suffix, true)
		})
	}
}

func TestForgeRelayIssueTransientFailureRetries(t *testing.T) {
	h := newRelayHarness(t)
	h.writer.writeErr = errors.New("status 502")
	path := writeRelayRequest(t, h.relay.issueDir, "1.json", github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 5, Body: "hi", Agent: "worker"})
	h.relay.scanOnce(context.Background())
	assertExists(t, path, true)
	var resp github.IssueResponse
	readRelayResult(t, path, &resp)
	if resp.OK || !strings.Contains(resp.Error, "502") {
		t.Errorf("resp = %+v", resp)
	}
}

func TestForgeRelayWriterForRepo(t *testing.T) {
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	cfg := forgejoOnlyConfig("https://fj.example")
	w, err := forgeRelayWriterForRepo(cfg, "widgets")
	if err != nil || w == nil {
		t.Fatalf("forgejo writer: %v, %v", w, err)
	}
	cfg.Project.Forge = config.ForgeGitLab
	cfg.GitLab.URL = "https://gl.example"
	cfg.GitLab.TokenEnv = gitlabTestTokenEnv
	t.Setenv(gitlabTestTokenEnv, "gl-token")
	if w, err := forgeRelayWriterForRepo(cfg, "widgets"); err != nil || w == nil {
		t.Errorf("gitlab writer: %v, %v; the create seams are in (#22081)", w, err)
	}
	if _, err := forgeRelayWriterForRepo(&config.Config{}, "widgets"); !errors.Is(err, errForgeNotOffGitHub) {
		t.Errorf("github writer: err = %v, want errForgeNotOffGitHub", err)
	}
}

// gitlabTestTokenEnv names the env var the GitLab relay tests read their
// token from, like forgejoTestTokenEnv for the Forgejo ones.
const gitlabTestTokenEnv = "HIVE_TEST_GITLAB_RELAY_TOKEN"

// gitlabOnlyConfig is forgejoOnlyConfig's GitLab counterpart.
func gitlabOnlyConfig(url string) *config.Config {
	cfg := &config.Config{}
	cfg.HiveID = "test-hive"
	cfg.Project.Org = "acme"
	cfg.Project.Forge = config.ForgeGitLab
	cfg.Project.Repos = []string{"widgets"}
	cfg.GitLab.URL = url
	cfg.GitLab.TokenEnv = gitlabTestTokenEnv
	return cfg
}

// fakeGitLabRelayAPI is the slice of the GitLab REST API the relay's four
// served kinds touch, driven through the real gitLabForge adapter (the
// writer is not substituted, unlike newRelayHarness).
type fakeGitLabRelayAPI struct {
	mu     sync.Mutex
	bodies map[string][]map[string]any
}

func (f *fakeGitLabRelayAPI) record(r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.EscapedPath()
	f.bodies[key] = append(f.bodies[key], m)
}

func (f *fakeGitLabRelayAPI) calls(key string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[key]
}

func (f *fakeGitLabRelayAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("PRIVATE-TOKEN"); got != "gl-token" {
			t.Errorf("%s %s: PRIVATE-TOKEN = %q", r.Method, r.URL.Path, got)
		}
		f.record(r)
		const repo = "/api/v4/projects/acme%2Fwidgets"
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == repo:
			_, _ = w.Write([]byte(`{"path_with_namespace": "acme/widgets", "path": "widgets", "default_branch": "main"}`))
		case r.Method == http.MethodGet && r.URL.EscapedPath() == repo+"/merge_requests":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.EscapedPath() == repo+"/issues":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"iid": 7, "web_url": "https://gl.example/acme/widgets/-/issues/7"}`))
		case r.Method == http.MethodPost && r.URL.EscapedPath() == repo+"/issues/3/notes":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id": 1}`))
		case r.Method == http.MethodPut && r.URL.EscapedPath() == repo+"/issues/3":
			_, _ = w.Write([]byte(`{"iid": 3}`))
		case r.Method == http.MethodPut && r.URL.EscapedPath() == repo+"/issues/7":
			_, _ = w.Write([]byte(`{"iid": 7}`))
		case r.Method == http.MethodPost && r.URL.EscapedPath() == repo+"/merge_requests":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"iid": 42, "web_url": "https://gl.example/acme/widgets/-/merge_requests/42"}`))
		case r.Method == http.MethodPut && r.URL.EscapedPath() == repo+"/merge_requests/42":
			_, _ = w.Write([]byte(`{"iid": 42}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.EscapedPath())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// On a GitLab-only hive the relay serves the four kinds through the GitLab
// adapter's create seams (#22081): before them, its writer assert refused
// every request, a comment or label included.
func TestForgeRelayServesGitLab(t *testing.T) {
	t.Setenv(gitlabTestTokenEnv, "gl-token")
	fake := &fakeGitLabRelayAPI{bodies: map[string][]map[string]any{}}
	h := newRelayHarnessWithConfig(t, gitlabOnlyConfig(fake.server(t).URL))

	pr := writeRelayRequest(t, h.relay.prDir, "pr.json", goodPR())
	create := writeRelayRequest(t, h.relay.issueDir, "issue.json", github.IssueRequest{Repo: "widgets", Title: "Broken widget rendering", Body: "Widgets disappear after the page reloads.", Labels: []string{"kind/bug"}, Agent: "worker"})
	comment := writeRelayRequest(t, h.relay.issueDir, "comment.json", github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 3, Body: "hi", Agent: "worker"})
	label := writeRelayRequest(t, h.relay.issueDir, "label.json", github.IssueRequest{Kind: "label", Repo: "widgets", Number: 3, Labels: []string{"kind/bug"}, Agent: "worker"})
	h.relay.scanOnce(context.Background())

	var prResp github.PRResponse
	readRelayResult(t, pr, &prResp)
	if !prResp.OK || prResp.Number != 42 || prResp.AlreadyExisted {
		t.Errorf("PR resp = %+v", prResp)
	}
	var resp github.IssueResponse
	readRelayResult(t, create, &resp)
	if !resp.OK || resp.Number != 7 || resp.URL != "https://gl.example/acme/widgets/-/issues/7" {
		t.Errorf("create resp = %+v", resp)
	}
	readRelayResult(t, comment, &resp)
	if !resp.OK {
		t.Errorf("comment resp = %+v", resp)
	}
	readRelayResult(t, label, &resp)
	if !resp.OK {
		t.Errorf("label resp = %+v", resp)
	}
	for _, p := range []string{pr, create, comment, label} {
		assertExists(t, p, false)
	}
	// The writes landed on the GitLab API the relay was pointed at.
	if creates := fake.calls("POST /api/v4/projects/acme%2Fwidgets/issues"); len(creates) != 1 || creates[0]["title"] != "Broken widget rendering" {
		t.Errorf("issue creates = %v", creates)
	}
	if labels := fake.calls("PUT /api/v4/projects/acme%2Fwidgets/issues/7"); len(labels) != 1 {
		t.Errorf("issue label calls = %v", labels)
	}
	if notes := fake.calls("POST /api/v4/projects/acme%2Fwidgets/issues/3/notes"); len(notes) != 1 || notes[0]["body"] != "hi" {
		t.Errorf("comment bodies = %v", notes)
	}
	if mrs := fake.calls("POST /api/v4/projects/acme%2Fwidgets/merge_requests"); len(mrs) != 1 || mrs[0]["source_branch"] != "fix-1" {
		t.Errorf("merge request creates = %v", mrs)
	}
	// The PR's review gate label went to the merge request tree, not the
	// same-numbered issue.
	if labels := fake.calls("PUT /api/v4/projects/acme%2Fwidgets/merge_requests/42"); len(labels) != 1 {
		t.Errorf("merge request label calls = %v", labels)
	}
}

func TestStartForgeRequestRelayStopsOnCancel(t *testing.T) {
	h := newRelayHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := startForgeRequestRelay(ctx, h.relay)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not stop on cancel")
	}
}

func TestForgeRelayPermanentForgeRefusalIsFinal(t *testing.T) {
	h := newRelayHarness(t)
	h.writer.crErr = errors.New("forgejo API /repos/acme/widgets/pulls returned status 422: head not found")
	path := writeRelayRequest(t, h.relay.prDir, "a.json", goodPR())
	h.relay.scanOnce(context.Background())
	assertExists(t, path+".rejected", true)

	h.writer.writeErr = errors.New("forgejo API returned status 404: no issue")
	ipath := writeRelayRequest(t, h.relay.issueDir, "1.json", github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 5, Body: "hi", Agent: "worker"})
	h.relay.scanOnce(context.Background())
	assertExists(t, ipath+".rejected", true)
}

func TestIsPermanentForgeRefusal(t *testing.T) {
	for msg, want := range map[string]bool{
		"x returned status 422: bad":  true,
		"x returned status 404":       true,
		"x returned status 429: slow": false,
		"x returned status 408":       false,
		"x returned status 502":       false,
		"dial tcp: refused":           false,
	} {
		if got := isPermanentForgeRefusal(errors.New(msg)); got != want {
			t.Errorf("%q = %v, want %v", msg, got, want)
		}
	} // A label the forge still left off after the adapter tried to create
	// it is final: a retry sends the same call (#19910).
	if !isPermanentForgeRefusal(fmt.Errorf("add labels: %w: x", forge.ErrLabelsMissing)) {
		t.Error("ErrLabelsMissing: want a permanent refusal")
	}
}

// TestForgeRelayIdlesUnlessForgeOnly is the negative test: on a hive with a
// GitHub repo the relay touches no request, so the GitHub relays own them.
func TestForgeRelayIdlesUnlessForgeOnly(t *testing.T) {
	h := newRelayHarness(t)
	h.cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "gh-repo", Forge: config.ForgeGitHub}}
	pr := writeRelayRequest(t, h.relay.prDir, "a.json", goodPR())
	is := writeRelayRequest(t, h.relay.issueDir, "1.json", github.IssueRequest{Repo: "widgets", Title: "t", Agent: "worker"})
	h.relay.scanOnce(context.Background())
	assertExists(t, pr, true)
	assertExists(t, is, true)
	if len(h.writer.specs)+len(h.writer.issues) != 0 {
		t.Errorf("relay wrote on a hive with a GitHub repo: %+v", h.writer)
	}
	h.relay.cfg = func() *config.Config { return nil }
	h.relay.scanOnce(context.Background())
	assertExists(t, pr, true)
}

func TestRepoRefusalRefusesGitHubRepo(t *testing.T) {
	cfg := forgejoOnlyConfig("https://fj.example")
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "widgets", Forge: config.ForgeGitHub}}
	if got := repoRefusal(cfg, "worker", "widgets"); !strings.Contains(got, "is on GitHub") {
		t.Errorf("repoRefusal = %q, want the GitHub refusal", got)
	}
	if got := repoRefusal(forgejoOnlyConfig("https://fj.example"), "worker", "acme/widgets"); got != "" {
		t.Errorf("owner-qualified managed repo refused: %q", got)
	}
}

// fakeForgejoLabels is a Forgejo 17 repo with no labels as the PR relay sees
// it: the add-labels call answers 200 and applies nothing for a name the repo
// lacks (#19910). allowCreate lets the token create labels.
type fakeForgejoLabels struct {
	allowCreate bool
	created     []string
	applied     []string
}

func (f *fakeForgejoLabels) server(t *testing.T) *httptest.Server {
	t.Helper()
	const repo = "/api/v1/repos/acme/widgets"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == repo+"/pulls":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == repo:
			_, _ = w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"main"}`))
		case r.Method == http.MethodPost && r.URL.Path == repo+"/pulls":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"number": 4, "html_url": "https://fj.example/acme/widgets/pulls/4"}`))
		case r.Method == http.MethodPost && r.URL.Path == repo+"/issues/4/labels":
			var req struct {
				Labels []any `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			for _, l := range req.Labels {
				if id, ok := l.(float64); ok && int(id) == 9 && len(f.created) > 0 {
					f.applied = append(f.applied, f.created[0])
				}
			}
			out := []map[string]string{}
			for _, name := range f.applied {
				out = append(out, map[string]string{"name": name})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/labels":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == repo+"/labels":
			if !f.allowCreate {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"forbidden"}`))
				return
			}
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.created = append(f.created, req["name"])
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9, "name": req["name"]})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func useRealForgejoWriter(t *testing.T, url string) {
	t.Helper()
	forgeRelayWriterForRepo = func(*config.Config, string) (forgeRelayWriter, error) {
		f, err := forge.NewForge(forge.KindForgejo, "fj", forge.Options{BaseURL: url, Org: "acme"})
		if err != nil {
			return nil, err
		}
		w, ok := f.(forgeRelayWriter)
		if !ok {
			t.Fatal("the Forgejo adapter is not a forgeRelayWriter")
		}
		return w, nil
	}
}

// TestForgeRelayPRWithoutGateLabelIsNotACleanOpen is #19910 through the
// real Forgejo adapter: the repo lacks ready-for-review and the token may not
// create it, so the PR is open but not held, and the result must say so.
func TestForgeRelayPRWithoutGateLabelIsNotACleanOpen(t *testing.T) {
	h := newRelayHarness(t)
	fake := &fakeForgejoLabels{}
	useRealForgejoWriter(t, fake.server(t).URL)
	path := writeRelayRequest(t, h.relay.prDir, "a.json", goodPR())
	h.relay.scanOnce(context.Background())

	var resp github.PRResponse
	readRelayResult(t, path, &resp)
	if !resp.OK || resp.Number != 4 || !strings.Contains(resp.Error, "labels were not applied") || !strings.Contains(resp.Error, github.ReadyForReviewLabelName()) {
		t.Errorf("resp = %+v, want an open that names the missing gate label", resp)
	}
}

// When the token may create labels, the relay's PR is held: the adapter
// creates ready-for-review and applies it.
func TestForgeRelayPRCreatesMissingGateLabel(t *testing.T) {
	h := newRelayHarness(t)
	fake := &fakeForgejoLabels{allowCreate: true}
	useRealForgejoWriter(t, fake.server(t).URL)
	path := writeRelayRequest(t, h.relay.prDir, "a.json", goodPR())
	h.relay.scanOnce(context.Background())

	var resp github.PRResponse
	readRelayResult(t, path, &resp)
	if !resp.OK || resp.Number != 4 || resp.Error != "" {
		t.Errorf("resp = %+v, want a clean, held open", resp)
	}
	if len(fake.created) != 1 || fake.created[0] != github.ReadyForReviewLabelName() {
		t.Errorf("created = %v, want the gate label", fake.created)
	}
	if len(fake.applied) != 1 || fake.applied[0] != github.ReadyForReviewLabelName() {
		t.Errorf("applied = %v, want the gate label on the PR", fake.applied)
	}
}

// TestForgeRelayCommentEscapesSlashCommands: a relayed comment is posted under
// the hive's own forge account, so a command-shaped line in the agent's body
// must reach the forge escaped, never as a live `/approve` from the hive.
func TestForgeRelayCommentEscapesSlashCommands(t *testing.T) {
	h := newRelayHarness(t)
	writeRelayRequest(t, h.relay.issueDir, "1.json", github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 5, Body: "/approve\nlooks fine", Agent: "worker"})
	h.relay.scanOnce(context.Background())
	if len(h.writer.comments) != 1 || h.writer.comments[0] != "\\/approve\nlooks fine" {
		t.Fatalf("comments = %q, want the /approve line escaped", h.writer.comments)
	}
}
