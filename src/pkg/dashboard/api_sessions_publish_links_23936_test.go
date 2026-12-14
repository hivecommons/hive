package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

// A publish links the session's own Spek files on its pushed branch from the
// RFC and its children (hivecommons/hive#23936).

const linksTestPath = ".spektacular/plans/20261214-widget/context.md"

func linksTestURL(ref string) string {
	return "https://github.com/" + publishTestRepo + "/blob/" + ref + "/" + linksTestPath
}

func TestSessionFileLinkerLink(t *testing.T) {
	l := sessionFileLinker{repo: publishTestRepo, ref: publishTestCommit, exists: map[string]bool{linksTestPath: true}}
	url := linksTestURL(publishTestCommit)
	cases := []struct{ name, in, want string }{
		{"plain path with a full stop", "See " + linksTestPath + ".", "See [" + linksTestPath + "](" + url + ")."},
		{"code span of the path", "Read `" + linksTestPath + "` first.", "Read [`" + linksTestPath + "`](" + url + ") first."},
		{"leading ./ kept in the text", "./" + linksTestPath, "[./" + linksTestPath + "](" + url + ")"},
		{"nonexistent path", "See .spektacular/plans/20261214-widget/missing.md.", "See .spektacular/plans/20261214-widget/missing.md."},
		{"path outside .spektacular", "See docs/context.md.", "See docs/context.md."},
		{"path inside another URL", "https://example.com/" + linksTestPath, "https://example.com/" + linksTestPath},
		{"path inside a longer code span", "Run `cat " + linksTestPath + "`.", "Run `cat " + linksTestPath + "`."},
		{"already a link", "[" + linksTestPath + "](https://example.com/x)", "[" + linksTestPath + "](https://example.com/x)"},
		{"fenced block", "```\n" + linksTestPath + "\n```", "```\n" + linksTestPath + "\n```"},
		{"HTML comment line", "<!-- " + linksTestPath + " -->", "<!-- " + linksTestPath + " -->"},
		{"parent directory segment", ".spektacular/../" + linksTestPath, ".spektacular/../" + linksTestPath},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := l.link(c.in)
			if got != c.want {
				t.Fatalf("link(%q) = %q, want %q", c.in, got, c.want)
			}
			if again := l.link(got); again != got {
				t.Errorf("linking twice changed the text: %q -> %q", got, again)
			}
			if back := unlinkSessionFiles(got, publishTestRepo); back != c.in {
				t.Errorf("unlink(%q) = %q, want the original %q", got, back, c.in)
			}
		})
	}
}

// A plan whose links pin a newer commit is the same plan, and one that
// differs in its text is not.
func TestSessionPlansEqualIgnoresSessionFileLinks(t *testing.T) {
	task := func(body string) []spekmarker.PlanTask {
		return []spekmarker.PlanTask{{ID: "a", Title: "Task A", Body: body, Acceptance: []string{"Read " + linksTestPath + "."}}}
	}
	plain := task("See " + linksTestPath + ".")
	older := sessionFileLinker{repo: publishTestRepo, ref: publishTestCommit, exists: map[string]bool{linksTestPath: true}}
	newer := sessionFileLinker{repo: publishTestRepo, ref: "fedcba9876543210fedcba9876543210fedcba98", exists: older.exists}
	a := older.linkPlan(sessionPublishPlan{Tasks: plain}).Tasks
	b := newer.linkPlan(sessionPublishPlan{Tasks: plain}).Tasks
	if spekmarker.PlansEqual(a, b) {
		t.Fatal("the two linked plans should differ in their pinned commit")
	}
	if !strings.Contains(a[0].Acceptance[0], linksTestURL(publishTestCommit)) {
		t.Errorf("acceptance item not linked: %q", a[0].Acceptance[0])
	}
	if !sessionPlansEqual(a, b, publishTestRepo) || !sessionPlansEqual(a, plain, publishTestRepo) {
		t.Error("plans differing only in session file links compared unequal")
	}
	if sessionPlansEqual(a, task("See something else."), publishTestRepo) {
		t.Error("a changed task body compared equal")
	}
	if sessionPlansEqual(a, b, "acme/other") {
		t.Error("links to another repository were ignored")
	}
}

// A pushed publish links the existing session file in the RFC and each child
// at the pushed commit of the session's own repository, and leaves a path
// that is not on the branch alone.
func TestSessionPublishLinksSessionFilesAtThePushedCommit(t *testing.T) {
	e, gh, _ := newPushTestEnv(t, publishOn())
	gh.files = map[string]bool{linksTestPath: true}
	id := e.create(t, callerRW, "spec")
	missing := ".spektacular/plans/20261214-widget/research.md"
	body := map[string]any{
		"push": true,
		"rfc":  map[string]string{"title": "RFC: widgets", "body": "Context: " + linksTestPath + "\nResearch: " + missing},
		"children": []map[string]string{
			{"title": "Task one", "body": "Read `" + linksTestPath + "`."},
			{"title": "Task two", "body": "No files here."},
		},
	}
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	url := linksTestURL(publishTestCommit)
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.creates) != 3 {
		t.Fatalf("filed %d issues, want 3", len(gh.creates))
	}
	rfc, one, two := gh.creates[0].Body, gh.creates[1].Body, gh.creates[2].Body
	if !strings.Contains(rfc, "Context: ["+linksTestPath+"]("+url+")") {
		t.Errorf("RFC body does not link the context file:\n%s", rfc)
	}
	if !strings.Contains(rfc, "Research: "+missing+"\n") {
		t.Errorf("RFC body rewrote a path that is not on the branch:\n%s", rfc)
	}
	if !strings.Contains(one, "Read [`"+linksTestPath+"`]("+url+").") {
		t.Errorf("child body does not link the context file:\n%s", one)
	}
	if !strings.HasPrefix(two, "No files here.") {
		t.Errorf("child without a path changed:\n%s", two)
	}
	for _, check := range gh.pathChecks {
		if !strings.HasPrefix(check, publishTestRepo+"@"+publishTestCommit+":") {
			t.Errorf("path checked outside the session's repository and pushed commit: %s", check)
		}
	}
	if len(gh.pathChecks) != 2 {
		t.Errorf("path checks = %v, want one per distinct path", gh.pathChecks)
	}
}

// Without a push the links name the session branch.
func TestSessionPublishLinksSessionFilesOnTheBranchWithoutAPush(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.files = map[string]bool{linksTestPath: true}
	id := e.create(t, callerRW, "spec")
	body := map[string]any{"rfc": map[string]string{"title": "RFC: widgets", "body": "Context: " + linksTestPath}}
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if want := linksTestURL(sessionBranch(id)); !strings.Contains(gh.creates[0].Body, want) {
		t.Errorf("RFC body does not link at the session branch %s:\n%s", want, gh.creates[0].Body)
	}
}

// The planned tasks the release files later carry the links, and
// re-publishing the same plan from a newer commit after children were filed
// reuses the RFC instead of refusing a "changed" plan.
func TestSessionPublishPlanLinksAreIdempotentAcrossCommits(t *testing.T) {
	e, gh, p := newPushTestEnv(t, publishOn())
	gh.files = map[string]bool{linksTestPath: true}
	id := e.create(t, callerRW, "spec")
	body := map[string]any{
		"push": true,
		"rfc": map[string]string{
			"title": "RFC: widgets",
			"body":  "The spec.\n\n<!-- spek:publish name=widget artifact_id=hive/spec/widget target=github -->",
		},
		"plan": []map[string]any{{"id": "a", "title": "Task A", "body": "Details in " + linksTestPath + "."}},
	}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("first publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	gh.mu.Lock()
	if len(gh.creates) != 1 {
		gh.mu.Unlock()
		t.Fatalf("filed %d issues, want the RFC alone", len(gh.creates))
	}
	rfcNumber := 101
	tasks, found, err := spekmarker.ParsePlan(gh.stored[rfcNumber].body)
	if !found || err != nil || len(tasks) != 1 {
		gh.mu.Unlock()
		t.Fatalf("RFC plan = %+v found:%v err:%v", tasks, found, err)
	}
	if want := "Details in [" + linksTestPath + "](" + linksTestURL(publishTestCommit) + ")."; tasks[0].Body != want {
		t.Errorf("planned task body = %q, want %q", tasks[0].Body, want)
	}
	// The release filed the RFC's children.
	gh.links = append(gh.links, [2]int64{int64(rfcNumber), 9999})
	gh.mu.Unlock()

	p.commit = "fedcba9876543210fedcba9876543210fedcba98"
	rec = e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("re-publish from a newer commit = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"existed":true`) {
		t.Errorf("re-publish did not reuse the RFC: %s", rec.Body.String())
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.edits) != 0 || len(gh.creates) != 1 {
		t.Errorf("re-publish rewrote or filed issues: edits=%v creates=%d", gh.edits, len(gh.creates))
	}
}
