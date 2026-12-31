package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/hivenews"
)

const (
	hiveNewsRFCPath      = "/api/news/rfc"
	hiveNewsRFCDraftPath = "/api/news/rfc/draft"
	rfcPublicStory       = "2026-12-30|widgets-fix"
	rfcOlderStory        = "2026-12-29|widgets-docs"
	rfcPrivateStory      = "2026-12-29|secret-plan"
	rfcPrivateRepo       = "acme/secret"
)

// askCodeHostIfPrivate is the real check, which newsRFCServer replaces.
var askCodeHostIfPrivate = hiveNewsRepoIsPrivate

// newsRFCServer has two stored editions: a public repository in both and a
// private one in the older, with the publish switch on.
func newsRFCServer(t *testing.T) (*Server, *fakePublishGH) {
	t.Helper()
	t.Setenv("HIVE_PUBLIC_REPOS", publishTestRepo)
	old := hiveNewsDir
	hiveNewsDir = filepath.Join(t.TempDir(), "hive-news")
	t.Cleanup(func() { hiveNewsDir = old })
	oldPrivate := hiveNewsRepoIsPrivate
	hiveNewsRepoIsPrivate = func(context.Context, *Server, string) bool { return false }
	t.Cleanup(func() { hiveNewsRepoIsPrivate = oldPrivate })
	s := newTestServer()
	s.deps = testDeps(t)
	on := true
	s.deps.Config.Dashboard.Sessions.Publish = &on
	s.deps.Config.Project.Org, s.deps.Config.Project.Repos = "acme", []string{"widgets", "secret", "other"}
	gh := &fakePublishGH{repoLabels: []string{"Proposal"}}
	s.sessionPublishGH = gh
	story := func(id, repo string, n int, title string, private bool) hivenews.Story {
		return hivenews.Story{ID: id, Theme: "fix", Headline: title + " headline", Summary: title + " summary.", Why: "It helps.", Repos: []string{repo}, Private: private,
			Items: []hivenews.Item{{Repo: repo, Number: n, Title: title, URL: "https://forge.test/" + repo + "/" + title, State: hivenews.StateMerged}}}
	}
	store := hivenews.NewStore(hiveNewsDir)
	for _, e := range []hivenews.Edition{
		{Version: hivenews.SchemaVersion, Date: "2026-12-30", Stories: []hivenews.Story{story("widgets-fix", publishTestRepo, 1, "Footer", false)}},
		{Version: hivenews.SchemaVersion, Date: "2026-12-29", Stories: []hivenews.Story{story("widgets-docs", publishTestRepo, 2, "Guide", false), story("secret-plan", rfcPrivateRepo, 3, "Hush", true)}},
	} {
		if err := store.Publish(e); err != nil {
			t.Fatal(err)
		}
	}
	return s, gh
}

func callNewsRFC(t *testing.T, s *Server, method, path, role, user string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	s.mux = http.NewServeMux()
	registerHiveNewsRoutes(s)
	req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-Role", role)
	req.Header.Set("X-Hive-User", user)
	rr := httptest.NewRecorder()
	s.mux.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

func draftNewsRFC(t *testing.T, s *Server, repo string, stories ...string) hiveNewsRFCDraft {
	t.Helper()
	code, raw := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCDraftPath, config.RoleReadWrite, "alice", hiveNewsRFCBody{Stories: stories, Repo: repo})
	var d hiveNewsRFCDraft
	if err := json.Unmarshal(raw, &d); code != http.StatusOK || err != nil {
		t.Fatalf("draft = %d %v: %s", code, err, raw)
	}
	return d
}

// One story: the draft files nothing, publishing files what the person sent,
// and a cancelled draft is simply never sent.
func TestHiveNewsRFCOneStory(t *testing.T) {
	s, gh := newsRFCServer(t)
	d := draftNewsRFC(t, s, "", rfcPublicStory)
	if d.Title != "RFC: Footer headline" || d.LeftOut != 0 || !strings.Contains(d.Body, "[acme/widgets#1](https://forge.test/acme/widgets/Footer)") || !strings.Contains(d.Body, "Edition of 2026-12-30") {
		t.Fatalf("draft = %+v", d)
	}
	if len(gh.creates) != 0 || gh.labelLists != 0 {
		t.Fatal("a draft that is never published reached the code host")
	}

	code, raw := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice",
		hiveNewsRFCBody{Stories: []string{rfcPublicStory}, Repo: "ACME/widgets", Title: "A better footer", Body: "My words <!-- hive:hidden -->"})
	var issue hiveNewsRFCIssue
	if err := json.Unmarshal(raw, &issue); code != http.StatusCreated || err != nil || issue.Number == 0 || issue.Repo != publishTestRepo || issue.Existed {
		t.Fatalf("publish = %d %v: %s", code, err, raw)
	}
	if len(gh.creates) != 1 {
		t.Fatalf("filed %d issues", len(gh.creates))
	}
	got := gh.creates[0]
	if got.Repo != publishTestRepo || got.Title != "RFC: A better footer" || !slices.Equal(got.Labels, []string{"Proposal"}) || got.Origin != config.OriginSourceDashboard {
		t.Errorf("filed %+v", got)
	}
	if !strings.HasPrefix(got.Body, "My words &lt;!-- hive:hidden -->") || !strings.Contains(got.Body, "RFC started in Hive News and filed from the Hive dashboard by") {
		t.Errorf("body = %q", got.Body)
	}

	gh.existing = map[string]int{"RFC: A better footer": 44}
	_, raw = callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice",
		hiveNewsRFCBody{Stories: []string{rfcPublicStory}, Repo: publishTestRepo, Title: "RFC: A better footer", Body: "x"})
	if err := json.Unmarshal(raw, &issue); err != nil || !issue.Existed || issue.Number != 44 {
		t.Errorf("an open issue with the same title = %+v: %s", issue, raw)
	}
}

// Stories of two days in one draft. The private one is left out until the
// target is a place its readers are the only ones who can read.
func TestHiveNewsRFCSeveralStoriesAndPrivate(t *testing.T) {
	s, gh := newsRFCServer(t)
	two := draftNewsRFC(t, s, publishTestRepo, rfcPublicStory, rfcOlderStory, rfcOlderStory)
	if two.LeftOut != 0 || two.Title != "RFC: Footer headline (and 1 more)" || !strings.Contains(two.Body, "Edition of 2026-12-30: Footer") || !strings.Contains(two.Body, "Edition of 2026-12-29: Guide") {
		t.Fatalf("two days = %+v", two)
	}
	all := []string{rfcPublicStory, rfcPrivateStory}
	for _, repo := range []string{"", publishTestRepo, "acme/other"} {
		if d := draftNewsRFC(t, s, repo, all...); d.LeftOut != 1 || strings.Contains(d.Title+d.Body, "Hush") || strings.Contains(d.Body, "secret") || !strings.Contains(d.Body, "Footer") {
			t.Errorf("draft for %q = %+v", repo, d)
		}
	}
	if d := draftNewsRFC(t, s, rfcPrivateRepo, all...); d.LeftOut != 0 || !strings.Contains(d.Body, "Hush") {
		t.Errorf("draft for the story's own repository = %+v", d)
	}

	leak := hiveNewsRFCBody{Stories: all, Repo: publishTestRepo, Title: "T", Body: "See acme/secret#3"}
	if code, raw := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice", leak); code != http.StatusConflict || len(gh.creates) != 0 {
		t.Errorf("text naming a left out item = %d: %s", code, raw)
	}
	leak.Body = "Only public words"
	if code, raw := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice", leak); code != http.StatusCreated {
		t.Errorf("text without it = %d: %s", code, raw)
	}

	var asked []string
	hiveNewsRepoIsPrivate = func(_ context.Context, _ *Server, repo string) bool { asked = append(asked, repo); return true }
	if d := draftNewsRFC(t, s, "acme/other", all...); d.LeftOut != 0 || !strings.Contains(d.Body, "Hush") || !slices.Equal(asked, []string{"acme/other"}) {
		t.Errorf("draft for a private repository = %+v, asked %v", d, asked)
	}

	// A repository that is no longer public closes its older stories too.
	t.Setenv("HIVE_PUBLIC_REPOS", "")
	if d := draftNewsRFC(t, s, "", rfcPublicStory); d.LeftOut != 1 || strings.Contains(d.Body, "Footer") {
		t.Errorf("a story of a repository that went private = %+v", d)
	}
}

func TestHiveNewsRFCWhoMay(t *testing.T) {
	s, gh := newsRFCServer(t)
	access := func(role, user string) hiveNewsRFCAccess {
		t.Helper()
		var a hiveNewsRFCAccess
		if code, raw := callNewsRFC(t, s, http.MethodGet, hiveNewsRFCPath, role, user, nil); code != http.StatusOK || json.Unmarshal(raw, &a) != nil {
			t.Fatalf("access = %d: %s", code, raw)
		}
		return a
	}
	if a := access(config.RoleReadWrite, "alice"); !a.Allowed || !slices.Equal(a.Repos, []string{publishTestRepo, rfcPrivateRepo, "acme/other"}) {
		t.Errorf("read-write = %+v", a)
	}
	body := hiveNewsRFCBody{Stories: []string{rfcPublicStory}, Repo: publishTestRepo, Title: "T", Body: "B"}
	refused := func(name, role, user string, want int) {
		t.Helper()
		if a := access(role, user); a.Allowed || len(a.Repos) != 0 {
			t.Errorf("%s sees the buttons: %+v", name, a)
		}
		for _, path := range []string{hiveNewsRFCDraftPath, hiveNewsRFCPath} {
			if code, _ := callNewsRFC(t, s, http.MethodPost, path, role, user, body); code != want {
				t.Errorf("%s on %s = %d, want %d", name, path, code, want)
			}
		}
	}
	refused("a reader", config.RoleRead, "bob", http.StatusForbidden)
	refused("nobody", config.RoleReadWrite, "", http.StatusUnauthorized)
	off := false
	s.deps.Config.Dashboard.Sessions.Publish = &off
	refused("switched off", config.RoleReadWrite, "alice", http.StatusForbidden)
	on := true
	s.deps.Config.Dashboard.Sessions.Publish, s.deps.Config.Dashboard.News.Enabled = &on, &off
	refused("news off", config.RoleReadWrite, "alice", http.StatusNotFound)
	s.deps.Config.Dashboard.News.Enabled = nil

	for name, tc := range map[string]struct {
		body hiveNewsRFCBody
		want int
	}{
		"no story":      {hiveNewsRFCBody{Repo: publishTestRepo, Title: "T", Body: "B"}, http.StatusBadRequest},
		"a bad story":   {hiveNewsRFCBody{Stories: []string{"x"}, Repo: publishTestRepo, Title: "T", Body: "B"}, http.StatusBadRequest},
		"a gone story":  {hiveNewsRFCBody{Stories: []string{"2026-12-30|gone"}, Repo: publishTestRepo, Title: "T", Body: "B"}, http.StatusNotFound},
		"a gone day":    {hiveNewsRFCBody{Stories: []string{"2020-01-01|a"}, Repo: publishTestRepo, Title: "T", Body: "B"}, http.StatusNotFound},
		"too many":      {hiveNewsRFCBody{Stories: make([]string, hiveNewsRFCMaxStories+1), Repo: publishTestRepo, Title: "T", Body: "B"}, http.StatusBadRequest},
		"no repository": {hiveNewsRFCBody{Stories: []string{rfcPublicStory}, Title: "T", Body: "B"}, http.StatusBadRequest},
		"not ours":      {hiveNewsRFCBody{Stories: []string{rfcPublicStory}, Repo: "evil/repo", Title: "T", Body: "B"}, http.StatusBadRequest},
		"no title":      {hiveNewsRFCBody{Stories: []string{rfcPublicStory}, Repo: publishTestRepo, Body: "B"}, http.StatusBadRequest},
	} {
		if code, raw := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice", tc.body); code != tc.want {
			t.Errorf("%s = %d, want %d: %s", name, code, tc.want, raw)
		}
	}
	gh.failOn = "RFC: T"
	if code, _ := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice", body); code != http.StatusBadGateway {
		t.Errorf("a failed create = %d", code)
	}
}

// A story of an edition the reader picked is made again from its window.
func TestHiveNewsRFCOnDemandStory(t *testing.T) {
	end := time.Now()
	s := hiveNewsFixture(t, end)
	on := true
	s.deps.Config.Dashboard.Sessions.Publish = &on
	code, raw := callNewsRFC(t, s, http.MethodGet, "/api/news/on-demand?hours=24", config.RoleReadWrite, "alice", nil)
	var page hiveNewsOnDemandResponse
	if err := json.Unmarshal(raw, &page); code != http.StatusOK || err != nil || len(page.Edition.Stories) == 0 {
		t.Fatalf("on demand = %d %v: %s", code, err, raw)
	}
	e := page.Edition
	i := slices.IndexFunc(e.Stories, func(st hivenews.Story) bool { return !st.Private })
	if i < 0 {
		t.Fatal("no public story")
	}
	ref := e.Start.Format(time.RFC3339Nano) + "|" + e.End.Format(time.RFC3339Nano) + "|" + e.GeneratedAt.Format(time.RFC3339Nano) + "|" + e.Stories[i].ID
	if d := draftNewsRFC(t, s, "", ref); !strings.Contains(d.Body, "Edition made for ") || !strings.Contains(d.Body, "myorg/repo1#") {
		t.Errorf("draft = %+v", d)
	}
}

// An on-demand story is read again as the edition the reader saw, however
// late the request comes: the ref carries the clock of the page it was ticked
// on. Without it the live clock decides, and a window older than the
// publisher's lateAfter counts as late, so its open work is left out and the
// story is lost behind a gone-story answer.
func TestHiveNewsRFCOnDemandStoryKeepsThePagesClock(t *testing.T) {
	viewed := time.Now().Add(-13 * time.Hour)
	s := hiveNewsFixture(t, viewed)
	on := true
	s.deps.Config.Dashboard.Sessions.Publish = &on
	p := hiveNewsPublisher(s)
	p.Collect = func(ctx context.Context, start, end time.Time, withOpen bool) (hivenews.Collected, bool) {
		return collectHiveNews(ctx, s, start, end, withOpen, true, false)
	}
	p.Now = func() time.Time { return viewed }
	e, ok := p.OnDemand(context.Background(), viewed.Add(-24*time.Hour), viewed)
	if !ok {
		t.Fatal("the page's edition was not made")
	}
	i := slices.IndexFunc(e.Stories, func(st hivenews.Story) bool { return !st.Private && st.Counts.Open > 0 && st.Counts.Merged == 0 })
	if i < 0 {
		t.Fatal("no story of open work only")
	}
	window := e.Start.Format(time.RFC3339Nano) + "|" + e.End.Format(time.RFC3339Nano)
	if code, raw := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCDraftPath, config.RoleReadWrite, "alice", hiveNewsRFCBody{Stories: []string{window + "|" + e.Stories[i].ID}}); code != http.StatusNotFound {
		t.Errorf("a ref without the page's clock = %d: %s", code, raw)
	}
	withClock := window + "|" + e.GeneratedAt.Format(time.RFC3339Nano) + "|" + e.Stories[i].ID
	if d := draftNewsRFC(t, s, "", withClock); !strings.Contains(d.Body, "Edition made for ") || !strings.Contains(d.Body, "myorg/repo1#") {
		t.Errorf("draft = %+v", d)
	}
}

type fakeRFCForge struct {
	forge.Forge
	repo, title, body string
	labels            []string
	err               error
	visibility        string
	open              []forge.Issue
	listErr           error
	listed            int
	comments          []string
}

func (f *fakeRFCForge) Kind() forge.Kind { return forge.KindForgejo }
func (f *fakeRFCForge) GetRepo(context.Context, string) (*forge.Repo, error) {
	return &forge.Repo{Visibility: f.visibility}, nil
}
func (f *fakeRFCForge) ListOpenIssues(context.Context, string) ([]forge.Issue, error) {
	f.listed++
	return f.open, f.listErr
}
func (f *fakeRFCForge) CreateIssueComment(_ context.Context, repo string, number int, body string) error {
	f.comments = append(f.comments, fmt.Sprintf("%s#%d: %s", repo, number, body))
	return nil
}
func (f *fakeRFCForge) CreateIssue(_ context.Context, repo, title, body string, labels []string) (forge.IssueRef, error) {
	f.repo, f.title, f.body, f.labels = repo, title, body, labels
	return forge.IssueRef{Number: 9, URL: "https://git.test/9"}, f.err
}

// A repository that is not on GitHub gets the RFC through its forge adapter.
func TestHiveNewsRFCOnAnotherForge(t *testing.T) {
	s, gh := newsRFCServer(t)
	s.deps.Config.Project.Forge = config.ForgeForgejo
	f := &fakeRFCForge{err: forge.ErrLabelsNotApplied}
	s.deps.ForgeForRepo = func(string) (forge.Forge, error) { return f, nil }
	body := hiveNewsRFCBody{Stories: []string{rfcPublicStory}, Repo: publishTestRepo, Title: "T", Body: "Words\n/lgtm"}
	code, raw := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice", body)
	var issue hiveNewsRFCIssue
	if err := json.Unmarshal(raw, &issue); code != http.StatusCreated || err != nil || issue.Number != 9 || issue.URL != "https://git.test/9" {
		t.Fatalf("publish = %d %v: %s", code, err, raw)
	}
	if f.repo != publishTestRepo || f.title != "RFC: T" || !strings.HasPrefix(f.body, "Words\n") || strings.Contains(f.body, "\n/lgtm") || !slices.Contains(f.labels, hiveNewsRFCLabel) || len(gh.creates) != 0 {
		t.Errorf("filed %+v, GitHub creates %d", f, len(gh.creates))
	}

	// An open issue with the same title is reused, as the GitHub seam does,
	// so a repeat submit or a lost answer files nothing new.
	f.open = []forge.Issue{{Repo: publishTestRepo, Number: 44, Title: "RFC: T", URL: "https://git.test/44"}}
	f.repo, f.title = "", ""
	code, raw = callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice", body)
	var reused hiveNewsRFCIssue
	if err := json.Unmarshal(raw, &reused); code != http.StatusCreated || err != nil || !reused.Existed || reused.Number != 44 || reused.URL != "https://git.test/44" {
		t.Fatalf("an open issue with the same title = %d %v: %s", code, err, raw)
	}
	if f.repo != "" || f.title != "" {
		t.Errorf("filed %+v where an open issue was there already", f)
	}
	if len(f.comments) != 1 || !strings.Contains(f.comments[0], publishTestRepo+"#44") || !strings.Contains(f.comments[0], "RFC started in Hive News and filed") {
		t.Errorf("notes on the reused issue = %v", f.comments)
	}

	// A list that cannot be read fails the filing rather than risk a twin.
	f.listErr = errors.New("the host did not answer")
	if code, _ := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice", body); code != http.StatusBadGateway {
		t.Errorf("without the open issues = %d", code)
	}

	for visibility, want := range map[string]bool{forge.VisibilityPrivate: true, forge.VisibilityInternal: false, forge.VisibilityPublic: false, "": false} {
		if f.visibility = visibility; askCodeHostIfPrivate(context.Background(), s, publishTestRepo) != want {
			t.Errorf("visibility %q: private is not %v", visibility, want)
		}
	}
	s.deps.ForgeForRepo = nil
	if code, _ := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCPath, config.RoleReadWrite, "alice", body); code != http.StatusBadGateway {
		t.Errorf("without an adapter = %d", code)
	}
}

// A stored edition that cannot be read is answered like a gone story, and
// the cause is logged for the operator.
func TestHiveNewsRFCUnreadableEdition(t *testing.T) {
	s, _ := newsRFCServer(t)
	var logs strings.Builder
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))
	if err := os.WriteFile(filepath.Join(hiveNewsDir, "2026", "12", "30.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := hiveNewsRFCBody{Stories: []string{rfcPublicStory}, Repo: publishTestRepo, Title: "T", Body: "B"}
	if code, _ := callNewsRFC(t, s, http.MethodPost, hiveNewsRFCDraftPath, config.RoleReadWrite, "alice", body); code != http.StatusNotFound {
		t.Errorf("an unreadable edition = %d", code)
	}
	if !strings.Contains(logs.String(), "edition not read for an RFC") || !strings.Contains(logs.String(), "2026-12-30") {
		t.Errorf("logs = %q", logs.String())
	}
}

// The buttons are there only for a reader who may use them, the bar keeps its
// place, and a cancelled draft sends nothing.
func TestHiveNewsRFCPage(t *testing.T) {
	html := indexHTML(t)
	block := indexSliceBetween(t, html, "    // ---- Hive News: start an RFC (hivecommons/hive#28900)", "    // ---- end Hive News: start an RFC")
	runNodeScript(t, `
const assert = require('node:assert/strict');
`+jsFunc(t, html, "esc")+jsFunc(t, html, "hiveNewsPlural")+jsFunc(t, html, "hiveNewsHref")+`
const el = over => Object.assign({ value: '', textContent: '', innerHTML: '', disabled: false, hidden: false, on: {}, focus() {}, addEventListener(k, f) { this.on[k] = f; } }, over);
const status = el(), toggled = [], boxes = [{ checked: false, getAttribute: () => '2026-12-30|a' }];
let bar = null, barHTML = '', dialog = null, wired = null, toasts = [];
const feed = { insertAdjacentHTML(where, h) { assert.equal(where, 'afterend'); barHTML = h; bar = { classList: { toggle: (c, on) => toggled.push(on) }, querySelector: () => status }; } };
global.document = {
  getElementById: id => id === 'hive-news-feed' ? feed : id === 'hive-news-rfc-bar' ? bar : id === 'news-rfc' ? dialog : null,
  querySelectorAll: () => boxes, body: { appendChild(o) { dialog = o; } },
  createElement: () => { const parts = {}; return el({ parts, querySelector(q) { return parts[q] || (parts[q] = el()); } }); },
};
global.hiveRememberModalOpen = () => {}; global.showToast = m => toasts.push(m);
global.hiveWireDialog = (o, resolve, cancel, ok, no, submit) => { wired = submit; };
let access = { allowed: false, repos: [] }; const sent = [];
global.hiveNewsFetch = async (path, options) => {
  if (!options) return access;
  const body = JSON.parse(options.body); sent.push([path, body]);
  if (path.endsWith('/draft')) return { repo: body.repo || '', title: 'RFC: A', body: body.repo === 'o/private' ? 'with private' : 'public only', left_out: body.repo === 'o/private' ? 0 : 1 };
  return { repo: body.repo, number: 5, url: 'https://forge.test/5', existed: false };
};
`+block+`
(async () => {
  await hiveNewsRFCReady();
  assert.equal(hiveNewsRFCControls('2026-12-30|a', 'A'), '', 'a reader without the right sees no button');
  assert.equal(barHTML, '', 'and no bar');
  _hiveNewsRFC.asked = null; access = { allowed: true, repos: ['o/public', 'o/private'] };
  await hiveNewsRFCReady();
  assert.ok(barHTML.includes('Start an RFC from them') && toggled.at(-1) === false, 'the bar has its place before anything is ticked');
  const out = hiveNewsRFCControls('2026-12-30|a', 'A <b>');
  assert.ok(out.includes('data-action="hiveNewsRFCStart"') && out.includes('type="checkbox"') && !out.includes('<b>'));

  assert.equal(hiveNewsStoryRef({ date: '2026-12-30' }, 'a'), '2026-12-30|a');
  assert.equal(hiveNewsStoryRef({ date: 'x', on_demand: true, start: 's', end: 'e', generated_at: 'm' }, 'a'), 's|e|m|a');
  assert.equal(hiveNewsStoryRef({ date: 'x', on_demand: true, start: 's', end: 'e' }, 'a'), 's|e|a');
  assert.equal(hiveNewsCardRef('story:2026-12-30:a-b'), '2026-12-30|a-b');
  assert.equal(hiveNewsCardRef('pr:o/r#1:merged'), '', 'a card about one item is not a story');

  await hiveNewsRFCStart();
  assert.equal(sent.length, 0, 'nothing ticked, nothing asked');
  hiveNewsRFCPick('2026-12-30|a'); hiveNewsRFCPick('2026-12-29|b');
  assert.ok(boxes[0].checked && status.textContent === '2 stories selected' && toggled.at(-1) === true);
  hiveNewsRFCPick('2026-12-29|b'); hiveNewsRFCPick('2026-12-29|b');

  await hiveNewsRFCStart();
  assert.deepEqual(sent[0], ['/api/news/rfc/draft', { stories: ['2026-12-30|a', '2026-12-29|b'] }]);
  const p = dialog.parts, repo = p['#news-rfc-repo'], text = p['#news-rfc-text'], publish = p['.primary'];
  assert.equal(text.value, 'public only');
  assert.ok(p['.news-status'].textContent.includes('1 story from a private project is left out'));
  await wired();
  assert.ok(publish.disabled && sent.length === 1, 'without a repository nothing is filed');
  // Closing the dialog here is a cancelled draft: only the draft was asked for.

  repo.value = 'o/private'; await repo.on.change();
  assert.equal(text.value, 'with private', 'an unchanged draft follows the repository');
  assert.equal(publish.disabled, false);
  text.value = 'with private and mine';
  repo.value = 'o/public'; await repo.on.change();
  assert.equal(text.value, 'public only', 'private words do not follow to a public repository');
  assert.ok(p['.news-status'].textContent.includes('Your changes were replaced'));
  text.value = 'mine';
  repo.value = 'o/private'; await repo.on.change();
  assert.equal(text.value, 'mine', 'a person\'s own words stay');
  await wired();
  assert.deepEqual(sent.at(-1), ['/api/news/rfc', { stories: ['2026-12-30|a', '2026-12-29|b'], repo: 'o/private', title: 'RFC: A', body: 'mine' }]);
  assert.ok(p['.news-rfc-form'].innerHTML.includes('href="https://forge.test/5"') && publish.hidden);
  assert.equal(_hiveNewsRFC.picked.size, 0, 'the ticks are cleared once it is filed');
  const n = sent.length; await wired();
  assert.equal(sent.length, n, 'it is filed once');
  assert.deepEqual(toasts, []);
})().catch(err => { console.error(err); process.exit(1); });
`)
}
