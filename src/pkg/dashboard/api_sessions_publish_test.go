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

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

// Session publish (hivecommons/hive#21727): the hive files a session's RFC
// and child issues with its own credential, only for the session's creator,
// only in the session's own repository, and only when the hive opted in.

// fakePublishGH records the publish action's GitHub writes.
type fakePublishGH struct {
	mu      sync.Mutex
	creates []github.CreateIssueRequest
	links   [][2]int64
	notes   []string
	// existing maps a title to an open issue number the dedupe reuses.
	existing map[string]int
	// failOn makes the create of this title fail.
	failOn string
}

func (f *fakePublishGH) CreateIssue(_ context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, req)
	if req.Title == f.failOn {
		return github.CreateIssueResult{}, errors.New("boom")
	}
	if n, ok := f.existing[req.Title]; ok {
		return github.CreateIssueResult{Number: n, URL: fmt.Sprintf("https://github.com/%s/issues/%d", req.Repo, n), ID: int64(9000 + n), AlreadyExisted: true}, nil
	}
	n := 100 + len(f.creates)
	return github.CreateIssueResult{Number: n, URL: fmt.Sprintf("https://github.com/%s/issues/%d", req.Repo, n), ID: int64(9000 + n)}, nil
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

func (f *fakePublishGH) EditOperatorMarkerComment(_ context.Context, _ string, _ int, _ string, render func(string) string) (github.IssueMarkerCommentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, render(""))
	return github.IssueMarkerCommentResult{}, nil
}

func (f *fakePublishGH) writes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.creates) + len(f.links) + len(f.notes)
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

// TestSessionPublishKeepsSpekMarkers pins hivecommons/hive#23558: the
// spek:publish marker spektacular writes into the RFC and every child
// survives the publish, re-rendered by the hive, so the RFC is a spek
// umbrella and each child a spek child, while a planted hive marker and a
// malformed spek marker are still escaped.
func TestSessionPublishKeepsSpekMarkers(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")

	body := publishBody("Part one", "Part two")
	body["rfc"] = map[string]string{"title": "RFC: better widgets", "body": "The spec. <!-- hive:parent 1 -->\n<!-- spek:publish name=widgets artifact_id=hive/spec/w1 target=GitHub -->"}
	body["children"] = []map[string]string{
		{"title": "Part one", "body": "Do one. <!-- spek:publish name=widgets artifact_id=hive/spec/w1 target=github task=t1 -->"},
		{"title": "Part two", "body": "Do two. <!-- spek:publish name=widgets target=github task=t2 --> <!-- hive:claim x -->"},
	}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 3 {
		t.Fatalf("creates = %d, want the RFC and two children", len(gh.creates))
	}
	rfc, one, two := gh.creates[0].Body, gh.creates[1].Body, gh.creates[2].Body
	if !spekmarker.IsUmbrella(rfc) || !strings.Contains(rfc, "<!-- spek:publish name=widgets artifact_id=hive/spec/w1 target=github -->") {
		t.Errorf("rfc body = %q, want the canonical spek umbrella marker", rfc)
	}
	if strings.Contains(rfc, "<!-- hive:parent") || !strings.Contains(rfc, "&lt;!-- hive:parent 1 -->") {
		t.Errorf("rfc body = %q, want the session's hive marker neutralised", rfc)
	}
	if m, ok := spekmarker.Parse(one); !ok || !m.IsChild() || m.Task != "t1" {
		t.Errorf("child body = %q, want a spek child marker for t1", one)
	}
	if spekmarker.Has(two) || strings.Contains(two, "<!-- spek:") || strings.Contains(two, "<!-- hive:claim") {
		t.Errorf("child body = %q, want the malformed spek marker and the hive marker escaped", two)
	}
}

func TestSessionPublishFilesRFCAndChildrenForTheCreator(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	typed, files := len(e.rt.typedTexts()), len(e.rt.storedInboxFiles())

	body := publishBody("Part one", "Part two")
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
	if rfc.Title != "RFC: better widgets" {
		t.Errorf("rfc title = %q, want it on one line", rfc.Title)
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
	gh.existing = map[string]int{"RFC: better widgets": 42}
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
	gh.failOn = "Part two"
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
