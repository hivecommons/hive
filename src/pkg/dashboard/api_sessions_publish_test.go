package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

// Session publish (hivecommons/hive#21727): the hive files a session's RFC
// and child issues with its own credential, only for the session's creator,
// only in the session's own repository, and only when the hive opted in.

type fakeStoredIssue struct {
	number int
	id     int64
	url    string
	title  string
	body   string
	labels []string
}

type fakeRFCEdit struct {
	number int
	title  string
	body   string
}

// fakePublishGH records the publish action's GitHub writes.
type fakePublishGH struct {
	mu            sync.Mutex
	creates       []github.CreateIssueRequest
	edits         []fakeRFCEdit
	links         [][2]int64
	blockedBy     [][2]int64
	failBlockedBy map[int64]error
	notes         []string
	stored        map[int]fakeStoredIssue
	// existing maps a title to an open issue number the dedupe reuses.
	existing map[string]int
	// failOn makes the create of this title fail.
	failOn string
	// repoLabels are the labels the repository has; labelsErr fails the
	// listing, and labelLists counts it.
	repoLabels []string
	labelsErr  error
	labelLists int
	// removed records RemoveLabel calls as {number, label}; calls records
	// creates, blocked-by link attempts and label removals in order.
	removed [][2]string
	calls   []string
	// files are the repository paths PathExistsAtRef finds at any ref;
	// pathChecks records each check as owner/name@ref:path.
	files      map[string]bool
	pathChecks []string
}

func (f *fakePublishGH) PathExistsAtRef(_ context.Context, owner, repo, path, ref string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pathChecks = append(f.pathChecks, owner+"/"+repo+"@"+ref+":"+path)
	return f.files[path], nil
}

func (f *fakePublishGH) RepoLabelNames(_ context.Context, repo string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labelLists++
	if repo != publishTestRepo {
		return nil, fmt.Errorf("labels of %s", repo)
	}
	if f.labelsErr != nil {
		return nil, f.labelsErr
	}
	return append([]string(nil), f.repoLabels...), nil
}

func (f *fakePublishGH) CreateIssue(_ context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, req)
	f.calls = append(f.calls, "create "+req.Title)
	if req.Title == f.failOn {
		return github.CreateIssueResult{}, errors.New("boom")
	}
	if n, ok := f.existing[req.Title]; ok {
		return github.CreateIssueResult{Number: n, URL: fmt.Sprintf("https://github.com/%s/issues/%d", req.Repo, n), ID: int64(9000 + n), AlreadyExisted: true}, nil
	}
	n := 100 + len(f.creates)
	url := fmt.Sprintf("https://github.com/%s/issues/%d", req.Repo, n)
	id := int64(9000 + n)
	if f.stored == nil {
		f.stored = map[int]fakeStoredIssue{}
	}
	f.stored[n] = fakeStoredIssue{number: n, id: id, url: url, title: req.Title, body: req.Body, labels: append([]string(nil), req.Labels...)}
	return github.CreateIssueResult{Number: n, URL: url, ID: id}, nil
}

func (f *fakePublishGH) AddSubIssue(_ context.Context, repo string, parent int, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if repo != publishTestRepo {
		return fmt.Errorf("linked in %s", repo)
	}
	f.links = append(f.links, [2]int64{int64(parent), id})
	return nil
}

func (f *fakePublishGH) AddBlockedBy(_ context.Context, repo string, issueNumber int, blockerID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if repo != publishTestRepo {
		return fmt.Errorf("blocked_by in %s", repo)
	}
	// The call records whether the issue wore a hold label while its edge
	// was being linked: what a dispatcher would have seen at that moment.
	f.calls = append(f.calls, fmt.Sprintf("blocked %d by %d held=%v", issueNumber, blockerID, github.HasHoldLabel(f.stored[issueNumber].labels)))
	if err := f.failBlockedBy[blockerID]; err != nil {
		return err
	}
	f.blockedBy = append(f.blockedBy, [2]int64{int64(issueNumber), blockerID})
	return nil
}

func (f *fakePublishGH) RemoveLabel(_ context.Context, _ string, number int, label string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, [2]string{fmt.Sprint(number), label})
	f.calls = append(f.calls, fmt.Sprintf("unlabel %d %s", number, label))
	if is, ok := f.stored[number]; ok {
		kept := is.labels[:0:0]
		for _, l := range is.labels {
			if !strings.EqualFold(l, label) {
				kept = append(kept, l)
			}
		}
		is.labels = kept
		f.stored[number] = is
	}
	return nil
}

func (f *fakePublishGH) IssueBlockedByNumbers(_ context.Context, _ string, number int) ([]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int
	for _, edge := range f.blockedBy {
		if edge[0] == int64(number) {
			out = append(out, int(edge[1]-9000))
		}
	}
	return out, nil
}

func (f *fakePublishGH) EditOperatorMarkerComment(_ context.Context, _ string, _ int, _ string, render func(string) string) (github.IssueMarkerCommentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, render(""))
	return github.IssueMarkerCommentResult{}, nil
}

func (f *fakePublishGH) FindSpekRFCByArtifactID(_ context.Context, _ string, artifactID string) (github.SpekRFCState, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rfc *fakeStoredIssue
	hasChildMarker := false
	for _, is := range f.stored {
		m, ok := spekmarker.Parse(is.body)
		if !ok || m.ArtifactID != artifactID {
			continue
		}
		if m.IsUmbrella() {
			copyIs := is
			rfc = &copyIs
		} else if m.IsChild() {
			hasChildMarker = true
		}
	}
	if rfc == nil {
		return github.SpekRFCState{}, false, nil
	}
	hasSubIssue := false
	for _, link := range f.links {
		if link[0] == int64(rfc.number) {
			hasSubIssue = true
			break
		}
	}
	return github.SpekRFCState{
		Number:           rfc.number,
		URL:              rfc.url,
		ID:               rfc.id,
		Title:            rfc.title,
		Body:             rfc.body,
		HasFiledChildren: hasChildMarker || hasSubIssue,
	}, true, nil
}

func (f *fakePublishGH) EditSessionPublishRFC(_ context.Context, _ string, number int, title, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, fakeRFCEdit{number: number, title: title, body: body})
	if cur, ok := f.stored[number]; ok {
		cur.title = title
		cur.body = body
		f.stored[number] = cur
	}
	return nil
}

func (f *fakePublishGH) ReadIssueSnapshot(_ context.Context, repo string, number int) (github.IssueSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, ok := f.stored[number]
	if !ok {
		return github.IssueSnapshot{}, fmt.Errorf("issue %s#%d not found", repo, number)
	}
	return github.IssueSnapshot{Repo: repo, Number: is.number, Title: is.title, URL: is.url, Body: is.body, State: "open", Labels: append([]string(nil), is.labels...)}, nil
}

func (f *fakePublishGH) writes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.creates) + len(f.edits) + len(f.links) + len(f.blockedBy) + len(f.notes) + len(f.removed)
}

// newPublishTestEnv is a sessions env whose sessions open in publishTestRepo,
// with dashboard.sessions.publish set to publish (nil leaves it unset) and a
// fake GitHub writer.
func newPublishTestEnv(t *testing.T, publish *bool) (*sessionTestEnv, *fakePublishGH) {
	t.Helper()
	publishTestEnv(t)
	e := newSessionTestEnv(t, true)
	e.s.deps.Config.Dashboard.Sessions.WorkspaceRepo = publishTestRepo
	e.s.deps.Config.Dashboard.Sessions.Publish = publish
	gh := &fakePublishGH{}
	e.s.sessionPublishGH = gh
	return e, gh
}

func publishOn() *bool { v := true; return &v }

// publishReq posts body to the publish route as c, declared JSON, with any
// extra headers.
func (e *sessionTestEnv) publishReq(t *testing.T, c sessionCaller, id string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	switch b := body.(type) {
	case []byte:
		raw = b
	default:
		var err error
		if raw, err = json.Marshal(b); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/publish", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-User", c.user)
	req.Header.Set("X-Hive-Role", c.role)
	if c.verified {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
			continue
		}
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.s.mux.ServeHTTP(rec, req)
	return rec
}

func publishBody(children ...string) map[string]any {
	kids := make([]map[string]string, 0, len(children))
	for _, c := range children {
		kids = append(kids, map[string]string{"title": c, "body": "Do " + c + "."})
	}
	return map[string]any{
		"rfc":      map[string]string{"title": "RFC: better widgets", "body": "The spec."},
		"children": kids,
	}
}

func TestSessionPublishRefusedWhenDisabled(t *testing.T) {
	off := false
	for name, publish := range map[string]*bool{"unset": nil, "false": &off} {
		t.Run(name, func(t *testing.T) {
			e, gh := newPublishTestEnv(t, publish)
			id := e.create(t, callerRW, "spec")
			rec := e.publishReq(t, callerRW, id, publishBody("one"), nil)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "dashboard.sessions.publish") {
				t.Fatalf("publish with the feature %s = %d %s, want 403 naming the key", name, rec.Code, rec.Body.String())
			}
			if gh.writes() != 0 {
				t.Fatalf("a disabled publish wrote to GitHub: %+v", gh.creates)
			}
		})
	}
}

func TestSessionPublishRefusesAnotherRepository(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	for _, repo := range []string{"acme/other", "evil/widgets", "acme/widgets-fork"} {
		body := publishBody("one")
		body["repo"] = repo
		rec := e.publishReq(t, callerRW, id, body, nil)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), publishTestRepo) {
			t.Errorf("publish naming %s = %d %s, want 403 naming the session's repo", repo, rec.Code, rec.Body.String())
		}
	}
	if gh.writes() != 0 {
		t.Fatalf("a publish naming another repository wrote to GitHub: %+v", gh.creates)
	}
	refused := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionPublish && strings.Contains(a.Detail, "requested_repo=acme/other") && strings.Contains(a.Detail, "outcome="+sessionPublishOutcomeRefused) {
			refused = true
		}
	}
	if !refused {
		t.Error("no session_publish audit entry for the refused repository")
	}
}

// TestSessionPublishRepositoryComesFromTheRecord: a later change of the
// configured workspace never redirects a publish. Naming the new repository is
// refused, and so is publishing to the recorded one, which is no longer the
// hive's workspace repository (authorizeSessionPublish).
func TestSessionPublishRepositoryComesFromTheRecord(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	e.s.deps.Config.Dashboard.Sessions.WorkspaceRepo = "acme/elsewhere"
	body := publishBody()
	body["repo"] = "acme/elsewhere"
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("publish naming the newly configured repo = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := e.publishReq(t, callerRW, id, publishBody(), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("publish from a session in a former workspace repo = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("wrote to GitHub: %+v", gh.creates)
	}
}

// A session opened in a managed repository other than the configured
// default publishes in its own repository (#23446): the configured
// default stays refused for it, and removing the repository from
// project.repos revokes the publish.
func TestSessionPublishToManagedRepoSessionOpenedIn(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	e.s.deps.Config.Project.Org = "acme"
	e.s.deps.Config.Project.Repos = []string{"widgets", "other"}
	rec := e.do(t, callerRW, "POST", "/api/sessions", map[string]any{"name": "arch", "vendor": "claude", "repo": "acme/other"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create in a managed repo = %d: %s", rec.Code, rec.Body.String())
	}
	sess, _ := decodeSessionJSON(t, rec)["session"].(map[string]any)
	id, _ := sess["id"].(string)
	if got := e.waitSettled(t, id); got.Status != sessionStatusRunning || got.WorkspaceRepo != "acme/other" {
		t.Fatalf("settled record = %+v, want running in acme/other", got)
	}

	body := publishBody()
	body["repo"] = publishTestRepo
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("publish naming the configured default = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := e.publishReq(t, callerRW, id, publishBody(), nil); rec.Code != http.StatusCreated {
		t.Fatalf("publish in the session's managed repo = %d: %s", rec.Code, rec.Body.String())
	}
	gh.mu.Lock()
	repos := make([]string, 0, len(gh.creates))
	for _, c := range gh.creates {
		repos = append(repos, c.Repo)
	}
	gh.mu.Unlock()
	if len(repos) != 1 || repos[0] != "acme/other" {
		t.Fatalf("published repos = %v, want [acme/other]", repos)
	}

	e.s.deps.Config.Project.Repos = []string{"widgets"}
	if rec := e.publishReq(t, callerRW, id, publishBody(), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("publish after the repo left project.repos = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if gh.writes() != 1 {
		t.Fatalf("writes after revocation = %d, want only the first publish", gh.writes())
	}
}

func TestSessionPublishRefusesCallerWhoDoesNotOwnTheSession(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	shared := e.createShared(t, callerRW, "jam")
	private := e.create(t, callerRW, "mine")
	cases := []struct {
		name   string
		caller sessionCaller
		id     string
		want   int
	}{
		{"hive owner on someone else's session", callerOwner, private, http.StatusForbidden},
		{"another writer on a shared session", callerRW2, shared, http.StatusForbidden},
		{"another writer on a private session", callerRW2, private, http.StatusNotFound},
		{"read role on a shared session", callerRead, shared, http.StatusForbidden},
		{"unverified owner claim", callerForgedOwn, shared, http.StatusForbidden},
		{"unknown session", callerRW, "nope", http.StatusNotFound},
	}
	for _, tc := range cases {
		if rec := e.publishReq(t, tc.caller, tc.id, publishBody("one"), nil); rec.Code != tc.want {
			t.Errorf("%s: publish = %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
	if gh.writes() != 0 {
		t.Fatalf("a publish by someone other than the creator wrote to GitHub: %+v", gh.creates)
	}
}

func TestSessionPublishFailsClosedWithoutIdentity(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	for _, user := range []string{"", "  ", "local", "unknown", "system"} {
		c := sessionCaller{user, config.RoleOwner, true}
		if rec := e.publishReq(t, c, id, publishBody(), nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("publish as %q = %d %s, want 401", user, rec.Code, rec.Body.String())
		}
	}
	if gh.writes() != 0 {
		t.Fatalf("a publish without an identity wrote to GitHub: %+v", gh.creates)
	}
}

func TestSessionPublishRefusesCrossSiteAndNonJSON(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	if rec := e.publishReq(t, callerRW, id, publishBody(), map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site publish = %d, want 403", rec.Code)
	}
	if rec := e.publishReq(t, callerRW, id, publishBody(), map[string]string{"Content-Type": "text/plain"}); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain publish = %d, want 415", rec.Code)
	}
	if rec := e.publishReq(t, callerRW, id, publishBody(), map[string]string{"Content-Type": ""}); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("publish without a content type = %d, want 415", rec.Code)
	}
	if gh.writes() != 0 {
		t.Fatalf("a refused publish wrote to GitHub: %+v", gh.creates)
	}
}

func TestSessionPublishBoundsTheRequest(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	many := make([]string, sessionPublishMaxChildren+1)
	for i := range many {
		many[i] = fmt.Sprintf("child %d", i)
	}
	huge := []byte(`{"rfc":{"title":"t","body":"` + strings.Repeat("a", sessionPublishMaxRequestBytes) + `"}}`)
	longBody := publishBody()
	longBody["rfc"] = map[string]string{"title": "t", "body": strings.Repeat("b", sessionPublishMaxBodyBytes+1)}
	longTitle := publishBody()
	longTitle["rfc"] = map[string]string{"title": strings.Repeat("t", sessionPublishMaxTitleRunes+1), "body": "b"}
	dup := publishBody("same", "Same")
	cases := []struct {
		name string
		body any
		want int
	}{
		{"too many children", publishBody(many...), http.StatusBadRequest},
		{"request over the cap", huge, http.StatusRequestEntityTooLarge},
		{"body over the cap", longBody, http.StatusBadRequest},
		{"title over the cap", longTitle, http.StatusBadRequest},
		{"no rfc title", map[string]any{"rfc": map[string]string{"body": "b"}}, http.StatusBadRequest},
		{"duplicate child titles", dup, http.StatusBadRequest},
		{"unknown field", map[string]any{"rfc": map[string]string{"title": "t", "body": "b"}, "token": "x"}, http.StatusBadRequest},
		{"malformed", []byte(`{"rfc":`), http.StatusBadRequest},
	}
	for _, tc := range cases {
		if rec := e.publishReq(t, callerRW, id, tc.body, nil); rec.Code != tc.want {
			t.Errorf("%s: publish = %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
	if gh.writes() != 0 {
		t.Fatalf("an out-of-bounds publish wrote to GitHub: %+v", gh.creates)
	}
}

func TestSessionPublishWithoutWorkspaceRepoIsRefused(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	e.s.deps.Config.Dashboard.Sessions.WorkspaceRepo = ""
	id := e.create(t, callerRW, "empty dir")
	if rec := e.publishReq(t, callerRW, id, publishBody(), nil); rec.Code != http.StatusConflict {
		t.Fatalf("publish from a session without a workspace = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("wrote to GitHub: %+v", gh.creates)
	}
}

func TestSessionPublishFilesRFCAndChildrenForTheCreator(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	typed, files := len(e.rt.typedTexts()), len(e.rt.storedInboxFiles())

	body := publishBody("Part one", "[13124450-c0f5-45f3-bfec-7582763f58da] Part two")
	body["repo"] = "ACME/Widgets"
	body["rfc"] = map[string]string{"title": "RFC:\n better\twidgets", "body": "The spec. <!-- hive:parent 1 -->"}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 3 {
		t.Fatalf("creates = %d, want the RFC and two children", len(gh.creates))
	}
	marker := dashboardActorNoteMarker(dashboardActorKindPublish)
	for i, c := range gh.creates {
		if c.Repo != publishTestRepo || c.Origin != config.OriginSourceDashboard {
			t.Errorf("create %d = repo %q origin %q, want %s from the dashboard", i, c.Repo, c.Origin, publishTestRepo)
		}
		if !c.SkipSharedPathFold {
			t.Errorf("create %d allows a shared-stem or shared-path fold; siblings would be dropped", i)
		}
		if !strings.Contains(c.Body, marker) || !strings.Contains(c.Body, "from the Hive dashboard by @rita") || !strings.Contains(c.Body, "session `"+id+"`") {
			t.Errorf("create %d body = %q, want the publish note naming the creator and the session", i, c.Body)
		}
	}
	rfc := gh.creates[0]
	if rfc.Title != "[spektacular] RFC: better widgets" {
		t.Errorf("rfc title = %q, want it on one line with the [spektacular] tag", rfc.Title)
	}
	// A Spek task UUID never reaches a title: it read as the issue's author
	// (hivecommons/hive#23635).
	if got := gh.creates[2].Title; got != "[spektacular] Part two" {
		t.Errorf("child title = %q, want the task UUID replaced by the [spektacular] tag", got)
	}
	if strings.Contains(rfc.Body, "<!-- hive:parent") || !strings.Contains(rfc.Body, "&lt;!-- hive:parent 1 -->") {
		t.Errorf("rfc body = %q, want the session's hive marker neutralised", rfc.Body)
	}
	for _, c := range gh.creates[1:] {
		if !strings.Contains(c.Body, "Part of #101.") {
			t.Errorf("child body = %q, want it to name the RFC", c.Body)
		}
	}
	if len(gh.links) != 2 || gh.links[0] != [2]int64{101, 9102} || gh.links[1] != [2]int64{101, 9103} {
		t.Errorf("sub-issue links = %v, want both children under #101", gh.links)
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	kids, _ := out["children"].([]any)
	if out["repo"] != publishTestRepo || len(kids) != 2 {
		t.Fatalf("response publish = %v", out)
	}
	if k, _ := kids[0].(map[string]any); k["linked"] != true || k["number"] != float64(102) {
		t.Errorf("first child = %v, want #102 linked", k)
	}
	// The publish never touches the session: nothing typed, nothing written
	// into its workspace, no credential handed over.
	if len(e.rt.typedTexts()) != typed || len(e.rt.storedInboxFiles()) != files {
		t.Error("the publish wrote into the session")
	}
	found := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionPublish && a.User == "rita" && strings.Contains(a.Detail, "rfc=101") &&
			strings.Contains(a.Detail, "children=102 103") && strings.Contains(a.Detail, "outcome="+sessionPublishOutcomePublished) {
			found = true
		}
	}
	if !found {
		t.Errorf("no session_publish audit entry: %+v", e.auditActions())
	}
	if !auditSensitiveActions[auditSessionPublish] {
		t.Error("session_publish missing from the sensitive allowlist")
	}
}

func TestSessionPublishReusedIssueGetsTheNoteAsAComment(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.existing = map[string]int{"[spektacular] RFC: better widgets": 42}
	id := e.create(t, callerRW, "spec")
	rec := e.publishReq(t, callerRW, id, publishBody("Part one"), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body.String())
	}
	if len(gh.notes) != 1 || !strings.Contains(gh.notes[0], dashboardActorNoteMarker(dashboardActorKindPublish)) || !strings.Contains(gh.notes[0], dashboardActorPublishHeader) {
		t.Fatalf("notes = %q, want one publish note on the reused RFC", gh.notes)
	}
	if len(gh.links) != 1 || gh.links[0][0] != 42 {
		t.Fatalf("links = %v, want the new child under the reused #42", gh.links)
	}
}

func TestSessionPublishPartialFailureReportsWhatWasFiled(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.failOn = "[spektacular] Part two"
	id := e.create(t, callerRW, "spec")
	rec := e.publishReq(t, callerRW, id, publishBody("Part one", "Part two", "Part three"), nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("publish = %d %s, want 502", rec.Code, rec.Body.String())
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	if kids, _ := out["children"].([]any); out["rfc"] == nil || len(kids) != 1 {
		t.Fatalf("publish = %v, want the RFC and the first child reported", out)
	}
	if len(gh.creates) != 3 {
		t.Errorf("creates = %d, want the publish to stop at the failing child", len(gh.creates))
	}
	partial := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionPublish && strings.Contains(a.Detail, "outcome="+sessionPublishOutcomePartial) {
			partial = true
		}
	}
	if !partial {
		t.Error("no partial session_publish audit entry")
	}
}

func TestSessionPublishNoGitHubClientIs503(t *testing.T) {
	e, _ := newPublishTestEnv(t, publishOn())
	e.s.sessionPublishGH = nil
	id := e.create(t, callerRW, "spec")
	if rec := e.publishReq(t, callerRW, id, publishBody(), nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("publish without a GitHub client = %d %s, want 503", rec.Code, rec.Body.String())
	}
}

// TestSessionsListReportsPublish: GET /api/sessions carries
// dashboard.sessions.publish as "publish", so the dashboard offers its
// Publish action only when the hive would accept it (#22045).
func TestSessionsListReportsPublish(t *testing.T) {
	for _, tc := range []struct {
		name    string
		publish *bool
		want    bool
	}{
		{"unset", nil, false},
		{"off", publishTestBool(false), false},
		{"on", publishOn(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := newPublishTestEnv(t, tc.publish)
			rec := e.do(t, callerRead, "GET", "/api/sessions", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("list = %d", rec.Code)
			}
			if got := decodeSessionJSON(t, rec)["publish"]; got != tc.want {
				t.Errorf("publish = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSessionPublishBlockedByDependencies(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := map[string]any{
		"rfc": map[string]any{"title": "RFC: better widgets", "body": "The spec."},
		"children": []map[string]any{
			{"title": "Step 1", "body": "Do one."},
			{"title": "Step 2", "body": "Do two.", "blocked_by": []int{0}},
			{"title": "Step 3", "body": "Do three.", "blocked_by": []int{0, 1, 0}},
		},
	}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	// RFC is #101 (9101); children are #102 (9102), #103 (9103), #104 (9104).
	wantEdges := [][2]int64{{103, 9102}, {104, 9102}, {104, 9103}}
	if len(gh.blockedBy) != len(wantEdges) {
		t.Fatalf("blockedBy edges = %v, want %v", gh.blockedBy, wantEdges)
	}
	for i, want := range wantEdges {
		if gh.blockedBy[i] != want {
			t.Errorf("blockedBy[%d] = %v, want %v", i, gh.blockedBy[i], want)
		}
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	kids, _ := out["children"].([]any)
	if len(kids) != 3 {
		t.Fatalf("children = %v", kids)
	}
	k0, _ := kids[0].(map[string]any)
	if k0["blocked_by_linked"] != nil || k0["blocked_by_errors"] != nil {
		t.Errorf("child 0 = %v, want no blocked_by fields", k0)
	}
	k1, _ := kids[1].(map[string]any)
	if got, _ := k1["blocked_by_linked"].([]any); len(got) != 1 || got[0] != float64(102) {
		t.Errorf("child 1 blocked_by_linked = %v, want [102]", k1["blocked_by_linked"])
	}
	k2, _ := kids[2].(map[string]any)
	if got, _ := k2["blocked_by_linked"].([]any); len(got) != 2 || got[0] != float64(102) || got[1] != float64(103) {
		t.Errorf("child 2 blocked_by_linked = %v, want [102 103]", k2["blocked_by_linked"])
	}
}

func TestSessionPublishBlockedByFailureDoesNotFailPublish(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.failBlockedBy = map[int64]error{9102: errors.New("boom ghp_secret1234567890")}
	id := e.create(t, callerRW, "spec")
	body := map[string]any{
		"rfc": map[string]any{"title": "RFC: better widgets", "body": "The spec."},
		"children": []map[string]any{
			{"title": "Step 1", "body": "Do one."},
			{"title": "Step 2", "body": "Do two.", "blocked_by": []int{0}},
			{"title": "Step 3", "body": "Do three.", "blocked_by": []int{0, 1}},
		},
	}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish with failed blocked_by link = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.blockedBy) != 1 || gh.blockedBy[0] != [2]int64{104, 9103} {
		t.Fatalf("blockedBy = %v, want only edge {104, 9103}", gh.blockedBy)
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	kids, _ := out["children"].([]any)
	k1, _ := kids[1].(map[string]any)
	errs1, _ := k1["blocked_by_errors"].([]any)
	if len(errs1) != 1 || !strings.HasPrefix(fmt.Sprint(errs1[0]), "#102:") || strings.Contains(fmt.Sprint(errs1[0]), "secret1234567890") {
		t.Errorf("child 1 blocked_by_errors = %v, want #102 error with token redacted", errs1)
	}
	if k1["blocked_by_linked"] != nil {
		t.Errorf("child 1 blocked_by_linked = %v, want none", k1["blocked_by_linked"])
	}
	k2, _ := kids[2].(map[string]any)
	if linked2, _ := k2["blocked_by_linked"].([]any); len(linked2) != 1 || linked2[0] != float64(103) {
		t.Errorf("child 2 blocked_by_linked = %v, want [103]", k2["blocked_by_linked"])
	}
	if errs2, _ := k2["blocked_by_errors"].([]any); len(errs2) != 1 || !strings.HasPrefix(fmt.Sprint(errs2[0]), "#102:") {
		t.Errorf("child 2 blocked_by_errors = %v, want [#102: ...]", errs2)
	}
}

func TestSessionPublishBlockedByValidation(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	tooMany := make([]int, crux.UserSessionPublishMaxBlockedBy+1)
	cases := []struct {
		name string
		body map[string]any
	}{
		{
			"rfc blocked_by",
			map[string]any{
				"rfc":      map[string]any{"title": "RFC", "body": "B", "blocked_by": []int{0}},
				"children": []map[string]any{{"title": "c0", "body": "b0"}},
			},
		},
		{
			"negative index",
			map[string]any{
				"rfc":      map[string]any{"title": "RFC", "body": "B"},
				"children": []map[string]any{{"title": "c0", "body": "b0", "blocked_by": []int{-1}}},
			},
		},
		{
			"out of range index",
			map[string]any{
				"rfc":      map[string]any{"title": "RFC", "body": "B"},
				"children": []map[string]any{{"title": "c0", "body": "b0", "blocked_by": []int{1}}},
			},
		},
		{
			"self reference",
			map[string]any{
				"rfc":      map[string]any{"title": "RFC", "body": "B"},
				"children": []map[string]any{{"title": "c0", "body": "b0", "blocked_by": []int{0}}},
			},
		},
		{
			"cycle",
			map[string]any{
				"rfc": map[string]any{"title": "RFC", "body": "B"},
				"children": []map[string]any{
					{"title": "c0", "body": "b0", "blocked_by": []int{1}},
					{"title": "c1", "body": "b1", "blocked_by": []int{0}},
				},
			},
		},
		{
			"over cap",
			map[string]any{
				"rfc": map[string]any{"title": "RFC", "body": "B"},
				"children": []map[string]any{
					{"title": "c0", "body": "b0"},
					{"title": "c1", "body": "b1", "blocked_by": tooMany},
				},
			},
		},
	}
	for _, tc := range cases {
		if rec := e.publishReq(t, callerRW, id, tc.body, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: publish = %d %s, want 400", tc.name, rec.Code, rec.Body.String())
		}
	}
	if gh.writes() != 0 {
		t.Fatalf("invalid blocked_by wrote to GitHub: %+v", gh.creates)
	}
}

func publishPlanBody(umbrella string, tasks ...map[string]any) map[string]any {
	rfcBody := "The spec."
	if umbrella != "" {
		rfcBody += "\n\n" + umbrella
	}
	return map[string]any{
		"rfc":  map[string]string{"title": "RFC: structured plan", "body": rfcBody},
		"plan": tasks,
	}
}

func TestSessionPublishPlanFilesOnlyRFCWithRoundTripPlanAndMarker(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	const umbrella = `<!-- spek:publish name=widget-plan artifact_id=spk_01HX target=github -->`
	body := publishPlanBody(umbrella,
		map[string]any{
			"id":         "t1",
			"title":      "Add schema",
			"body":       "Define types.\n<!-- hive:claim who=evil -->",
			"acceptance": []string{"compiles", "passes tests"},
		},
		map[string]any{
			"id":         "t2",
			"title":      "Wire handler",
			"body":       "Use t1.",
			"depends_on": []string{"t1"},
		},
	)

	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || len(gh.links) != 0 {
		t.Fatalf("creates = %d, links = %d, want 1 RFC issue and 0 children", len(gh.creates), len(gh.links))
	}
	rfcBody := gh.creates[0].Body
	if !spekmarker.IsUmbrella(rfcBody) {
		t.Errorf("rfc body missing umbrella marker: %q", rfcBody)
	}
	if strings.Contains(rfcBody, "<!-- hive:claim") {
		t.Errorf("rfc body must neutralise hive markers in plan tasks: %q", rfcBody)
	}
	gotPlan, found, err := spekmarker.ParsePlan(rfcBody)
	if !found || err != nil {
		t.Fatalf("ParsePlan = found:%v err:%v", found, err)
	}
	wantPlan := []spekmarker.PlanTask{
		{ID: "t1", Title: "Add schema", Body: "Define types.\n&lt;!-- hive:claim who=evil -->", Acceptance: []string{"compiles", "passes tests"}},
		{ID: "t2", Title: "Wire handler", Body: "Use t1.", DependsOn: []string{"t1"}},
	}
	if !spekmarker.PlansEqual(gotPlan, wantPlan) {
		t.Errorf("round-tripped plan = %+v, want %+v", gotPlan, wantPlan)
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	kids, _ := out["children"].([]any)
	if out["rfc"] == nil || len(kids) != 0 {
		t.Errorf("response publish = %v, want rfc and empty children", out)
	}
}

func TestSessionPublishPlanRePublishIdempotentAndLockedAfterChildren(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	const umbrella = `<!-- spek:publish name=widget-plan artifact_id=spk_01HX target=github -->`
	planV1 := []map[string]any{
		{"id": "t1", "title": "Task one", "body": "Do one.", "acceptance": []string{"done"}},
	}

	// First publish files the RFC.
	rec := e.publishReq(t, callerRW, id, publishPlanBody(umbrella, planV1...), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("first publish = %d %s", rec.Code, rec.Body.String())
	}

	// Re-publishing the exact same plan is idempotent (no new create, no edit).
	rec = e.publishReq(t, callerRW, id, publishPlanBody(umbrella, planV1...), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("idempotent republish = %d %s", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || len(gh.edits) != 0 || len(gh.notes) != 1 {
		t.Fatalf("after idempotent republish: creates=%d edits=%d notes=%d, want 1/0/1", len(gh.creates), len(gh.edits), len(gh.notes))
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	rfcOut, _ := out["rfc"].(map[string]any)
	if rfcOut["existed"] != true || rfcOut["number"] != float64(101) {
		t.Errorf("republished rfc = %v, want existed=true number=101", rfcOut)
	}

	// Changing the plan before any children are filed updates the existing RFC in place.
	planV2 := []map[string]any{
		{"id": "t1", "title": "Task one", "body": "Do one revised."},
		{"id": "t2", "title": "Task two", "body": "Do two.", "depends_on": []string{"t1"}},
	}
	rec = e.publishReq(t, callerRW, id, publishPlanBody(umbrella, planV2...), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("republish changed plan before children = %d %s", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || len(gh.edits) != 1 {
		t.Fatalf("after pre-release edit: creates=%d edits=%d, want 1/1", len(gh.creates), len(gh.edits))
	}
	editedPlan, found, err := spekmarker.ParsePlan(gh.edits[0].body)
	if !found || err != nil || len(editedPlan) != 2 {
		t.Fatalf("edited RFC plan = %+v found:%v err:%v", editedPlan, found, err)
	}

	// Simulate children filed under RFC #101 (native sub-issue link).
	gh.mu.Lock()
	gh.links = append(gh.links, [2]int64{101, 9501})
	gh.mu.Unlock()

	// Re-publishing the unchanged v2 plan after children were filed is still idempotent.
	rec = e.publishReq(t, callerRW, id, publishPlanBody(umbrella, planV2...), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("idempotent republish after children = %d %s", rec.Code, rec.Body.String())
	}

	// Re-publishing a changed plan after children were filed is refused with 409 and no writes.
	writesBefore := gh.writes()
	planV3 := []map[string]any{
		{"id": "t1", "title": "Task one", "body": "Silent rewrite attempt."},
	}
	rec = e.publishReq(t, callerRW, id, publishPlanBody(umbrella, planV3...), nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("changed plan after children = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if gh.writes() != writesBefore {
		t.Fatalf("refused republish wrote to GitHub: before=%d after=%d", writesBefore, gh.writes())
	}
}

func TestSessionPublishPlanRefusesInvalidAndBothChildrenAndPlan(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")

	tooMany := make([]map[string]any, sessionPublishMaxChildren+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{"id": fmt.Sprintf("t%d", i), "title": fmt.Sprintf("Task %d", i), "body": "B"}
	}

	cases := map[string]map[string]any{
		"both children and plan": {
			"rfc":      map[string]string{"title": "RFC: both", "body": "Spec"},
			"children": []map[string]string{{"title": "Child", "body": "B"}},
			"plan":     []map[string]any{{"id": "t1", "title": "Task", "body": "B"}},
		},
		"dangling dependency": publishPlanBody("", map[string]any{"id": "t1", "title": "Task 1", "body": "B", "depends_on": []string{"missing"}}),
		"self cycle":          publishPlanBody("", map[string]any{"id": "t1", "title": "Task 1", "body": "B", "depends_on": []string{"t1"}}),
		"cycle": publishPlanBody("",
			map[string]any{"id": "t1", "title": "Task 1", "body": "B", "depends_on": []string{"t2"}},
			map[string]any{"id": "t2", "title": "Task 2", "body": "B", "depends_on": []string{"t1"}},
		),
		"duplicate id": publishPlanBody("",
			map[string]any{"id": "t1", "title": "Task 1", "body": "B"},
			map[string]any{"id": "t1", "title": "Task 2", "body": "B"},
		),
		"duplicate title": publishPlanBody("",
			map[string]any{"id": "t1", "title": "Same title", "body": "B"},
			map[string]any{"id": "t2", "title": "same title", "body": "B"},
		),
		"too many tasks": publishPlanBody("", tooMany...),
		"oversized rfc plus plan": {
			"rfc": map[string]string{"title": "RFC: big", "body": strings.Repeat("a", sessionPublishMaxBodyBytes)},
			"plan": []map[string]any{
				{"id": "t1", "title": "Task 1", "body": strings.Repeat("b", 16<<10)},
			},
		},
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := e.publishReq(t, callerRW, id, body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d %s, want 400", name, rec.Code, rec.Body.String())
			}
		})
	}
	if gh.writes() != 0 {
		t.Fatalf("invalid plans wrote to GitHub: %d", gh.writes())
	}
}

func publishTestHasString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// A feature publish files one claimable issue with no RFC title prefix and no
// dashboard filer tag, labelled kind/feature and triage/accepted
// (hivecommons/hive#23578).
func TestSessionPublishFeatureFilesOneClaimableIssue(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := map[string]any{
		"kind": "feature",
		"rfc": map[string]string{
			"title": "📝 RFC: Add the widget",
			"body":  "The spec.\n\n<!-- spek:publish name=widget artifact_id=spk_feature target=github -->",
		},
		"plan": []map[string]any{{"id": "t1", "title": "Add the widget", "body": "Do it.", "acceptance": []string{"works"}}},
	}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("feature publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || len(gh.links) != 0 {
		t.Fatalf("creates = %d links = %d, want one issue and no children", len(gh.creates), len(gh.links))
	}
	issue := gh.creates[0]
	if issue.Title != "[spektacular] Add the widget" {
		t.Errorf("feature title = %q, want the work title tagged [spektacular] with no RFC prefix", issue.Title)
	}
	for _, want := range []string{"kind/feature", "triage/accepted"} {
		if !publishTestHasString(issue.Labels, want) {
			t.Errorf("feature labels = %v, missing %q", issue.Labels, want)
		}
	}
	m, ok := spekmarker.Parse(issue.Body)
	if !ok || !m.IsChild() {
		t.Errorf("one-task feature issue must carry a child spek marker so it is claimable, body:\n%s", issue.Body)
	}
	if !strings.Contains(rec.Body.String(), `"kind":"feature"`) {
		t.Errorf("publish result does not name the feature kind: %s", rec.Body.String())
	}
}

// A feature plan with more than one task is decomposed at publish time into
// ordered children with native blocked-by links (hivecommons/hive#23581).
func TestSessionPublishFeatureFilesOrderedChildren(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := map[string]any{
		"kind": "feature",
		"rfc": map[string]string{
			"title": "Add the widget",
			"body":  "The spec.\n\n<!-- spek:publish name=widget artifact_id=spk_dag target=github -->",
		},
		"plan": []map[string]any{
			{"id": "t4", "title": "Join", "body": "Combine.", "depends_on": []string{"t2", "t3"}},
			{"id": "t2", "title": "Left", "body": "Left.", "depends_on": []string{"t1"}},
			{"id": "t1", "title": "Setup", "body": "Setup."},
			{"id": "t3", "title": "Right", "body": "Right.", "depends_on": []string{"t1"}},
		},
	}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("feature plan publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 5 {
		t.Fatalf("creates = %d, want the feature issue and four children", len(gh.creates))
	}
	if len(gh.links) != 4 {
		t.Fatalf("sub-issue links = %d, want 4", len(gh.links))
	}
	titles := []string{gh.creates[1].Title, gh.creates[2].Title, gh.creates[3].Title, gh.creates[4].Title}
	want := []string{"[spektacular] Setup", "[spektacular] Left", "[spektacular] Right", "[spektacular] Join"}
	for i := range want {
		if titles[i] != want[i] {
			t.Fatalf("child order = %v, want %v", titles, want)
		}
	}
	edges := map[int64]map[int64]bool{}
	for _, edge := range gh.blockedBy {
		if edges[edge[0]] == nil {
			edges[edge[0]] = map[int64]bool{}
		}
		edges[edge[0]][edge[1]] = true
	}
	// The parent is #101, then Setup #102, Left #103, Right #104, Join #105.
	// Left and Right are blocked by Setup; Join is blocked by both.
	for child, blockers := range map[int64][]int64{
		103: {102},
		104: {102},
		105: {103, 104},
	} {
		for _, blocker := range blockers {
			if !edges[child][9000+blocker] {
				t.Errorf("child %d missing blocked_by #%d (edges %v)", child, blocker, gh.blockedBy)
			}
		}
	}
	if !strings.Contains(gh.creates[1].Body, "<!-- hive:bundle separate -->") {
		t.Error("feature children must be separate bundles")
	}
	if m, ok := spekmarker.Parse(gh.creates[1].Body); !ok || m.Task != "t1" {
		t.Errorf("child marker = %+v, want task=t1", m)
	}
}

// An unknown kind and a reserved configured label are refused before any
// GitHub write.
func TestSessionPublishRefusesUnknownKindAndReservedLabels(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	for name, body := range map[string]map[string]any{
		"unknown kind":          {"kind": "proposal", "rfc": map[string]string{"title": "Thing", "body": "Spec."}},
		"epic label":            {"kind": "feature", "rfc": map[string]string{"title": "Thing", "body": "Spec."}, "labels": []string{"epic"}},
		"stage label":           {"kind": "feature", "rfc": map[string]string{"title": "Thing", "body": "Spec."}, "labels": []string{"stage/010-actionable"}},
		"feature with children": {"kind": "feature", "rfc": map[string]string{"title": "Thing", "body": "Spec."}, "children": []map[string]string{{"title": "Kid", "body": "Do it."}}},
	} {
		rec := e.publishReq(t, callerRW, id, body, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
	if gh.writes() != 0 {
		t.Fatalf("refused publishes wrote to GitHub: %d", gh.writes())
	}
}

// Configured labels are applied only when the repository already has them.
func TestSessionPublishAppliesExistingConfiguredLabels(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.repoLabels = []string{"v6", "kind/feature"}
	id := e.create(t, callerRW, "spec")
	body := map[string]any{
		"kind":   "feature",
		"rfc":    map[string]string{"title": "Add the widget", "body": "Spec."},
		"labels": []string{"v6", "nope"},
	}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if !publishTestHasString(gh.creates[0].Labels, "v6") {
		t.Errorf("applied labels = %v, want v6", gh.creates[0].Labels)
	}
	if publishTestHasString(gh.creates[0].Labels, "nope") {
		t.Errorf("a missing repo label must not be applied: %v", gh.creates[0].Labels)
	}
	if !strings.Contains(rec.Body.String(), `"labels_missing":["nope"]`) {
		t.Errorf("result does not report the missing label: %s", rec.Body.String())
	}
}

// A plan that meets every per-field limit but not the combined cap is
// refused with the sizes named (#23884).
func TestNormaliseSessionPublishPlanOverCombinedCapNamesSizes(t *testing.T) {
	_, err := normaliseSessionPublishPlan(strings.Repeat("a", sessionPublishMaxBodyBytes), []crux.UserSessionPublishPlanTask{
		{ID: "t1", Title: "Task 1", Body: strings.Repeat("b", 16<<10)},
	}, map[string]bool{})
	if err == nil {
		t.Fatal("want an error for an RFC body plus plan over the combined cap")
	}
	for _, want := range []string{"rfc.body (48.0 KiB)", "plan (16.", "over the 60 KiB limit", "shorten by"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
