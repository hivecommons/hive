package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

// The filed-for-help close-release sweep (#24307) is tested against a fake
// that serves one repository's closed-issue listing and the per-issue
// comment, body-edit and comment-post endpoints the release uses. The
// parked-issue fakes the park re-check uses serve an OPEN issue listing
// filtered on the park label, so this fake stands alone.

// ffhNow pins the clock the fakes' timestamps hang off.
var ffhNow = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)

func ffhTS(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// ffhFake is the closed-issue repository: a listing of closed issues, their
// live bodies (the strip edits them), their comments, and a record of every
// write the sweep made.
type ffhFake struct {
	mu     sync.Mutex
	issues []map[string]any // the closed listing
	bodies map[int]string   // live issue bodies, keyed by number
	// notes is the set of issue numbers that already carry the sweep's
	// release note comment.
	notes map[int]bool
	// edits, posts and listings record the writes and reads the sweep made.
	edits    []int
	posts    []int
	listings int
}

func newFFHFake(issues ...map[string]any) *ffhFake {
	f := &ffhFake{bodies: map[int]string{}, notes: map[int]bool{}}
	for _, is := range issues {
		f.issues = append(f.issues, is)
		f.bodies[is["number"].(int)] = is["body"].(string)
	}
	return f
}

// ffhClosedIssue is one closed issue in the listing, with opt-in extras.
func ffhClosedIssue(number int, body string) map[string]any {
	return map[string]any{
		"number":       number,
		"state":        "closed",
		"title":        "t",
		"body":         body,
		"user":         map[string]any{"login": "hive[bot]"},
		"created_at":   ffhTS(ffhNow.Add(-30 * 24 * time.Hour)),
		"labels":       []any{map[string]any{"name": "kind/bug"}},
		"pull_request": nil,
	}
}

func newFFHServer(t *testing.T, f *ffhFake) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/repos/org/repo/")
		switch {
		case r.Method == http.MethodGet && path == "issues":
			if got := r.URL.Query().Get("state"); got != "closed" {
				t.Errorf("listing filtered on state=%q, want closed", got)
			}
			f.listings++
			// Serve the LIVE bodies: a strip a previous pass made must be
			// visible to the next pass's listing, as it is on GitHub.
			out := make([]map[string]any, 0, len(f.issues))
			for _, is := range f.issues {
				live := map[string]any{}
				for k, v := range is {
					live[k] = v
				}
				live["body"] = f.bodies[is["number"].(int)]
				out = append(out, live)
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "issues/") && strings.HasSuffix(path, "/comments"):
			num, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "issues/"), "/comments"))
			out := []any{}
			if f.notes[num] {
				out = append(out, map[string]any{"id": int64(7000 + num), "body": filedForHelpCloseMarker + "\nreleased", "user": map[string]any{"login": "hive[bot]"}})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && strings.HasPrefix(path, "issues/") && strings.HasSuffix(path, "/comments"):
			num, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "issues/"), "/comments"))
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !strings.Contains(body["body"], filedForHelpCloseMarker) {
				t.Errorf("posted comment lacks the release marker:\n%s", body["body"])
			}
			f.posts = append(f.posts, num)
			f.notes[num] = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9001})
		case r.Method == http.MethodPatch && strings.HasPrefix(path, "issues/"):
			num, _ := strconv.Atoi(strings.TrimPrefix(path, "issues/"))
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.bodies[num] = body["body"]
			f.edits = append(f.edits, num)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": num})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func ffhClient(t *testing.T, f *ffhFake) *Client {
	t.Helper()
	c := newTestClient(t, newFFHServer(t, f), "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")
	return c
}

// ffhSweep runs one pass over f with the audit sink wired, returning the
// client, the captured audit records and the result.
func ffhSweep(t *testing.T, f *ffhFake) (*Client, *[]AuditRecord, *FiledForHelpCloseSweepResult) {
	t.Helper()
	c := ffhClient(t, f)
	recs := captureAudit(c)
	res, err := c.SweepFiledForHelpOnClosedIssues(context.Background(), FiledForHelpCloseSweepConfig{Repos: []string{"org/repo"}})
	if err != nil {
		t.Fatal(err)
	}
	return c, recs, res
}

// A closed issue carrying the marker gets it stripped and the one release
// note posted, and the release is audited naming the filer.
func TestFiledForHelpCloseSweepReleasesMarker(t *testing.T) {
	f := newFFHFake(ffhClosedIssue(500, "The mirror is down.\n\n<!-- hive:filed-for-help telemetry-agent -->"))
	_, recs, res := ffhSweep(t, f)
	if res.Released != 1 || res.Skipped != 0 || res.Held != 0 || len(f.edits) != 1 || f.edits[0] != 500 || len(f.posts) != 1 || f.posts[0] != 500 {
		t.Fatalf("result %+v edits=%v posts=%v", res, f.edits, f.posts)
	}
	if body := f.bodies[500]; strings.Contains(body, "hive:filed-for-help") {
		t.Fatalf("marker survived the strip:\n%s", body)
	}
	if !strings.Contains(f.bodies[500], "The mirror is down.") {
		t.Fatalf("strip lost the issue's own text:\n%s", f.bodies[500])
	}
	rec := assertTypedWrite(t, *recs, AuditActionFiledForHelpCloseReleased, "org/repo", 500, 1)
	if !strings.Contains(rec.Detail, "filer=telemetry-agent") {
		t.Fatalf("audit detail %q must name the filer", rec.Detail)
	}
}

// The release is one comment and one strip: a second pass finds no marker
// and writes nothing.
func TestFiledForHelpCloseSweepIdempotent(t *testing.T) {
	f := newFFHFake(ffhClosedIssue(500, "Body.\n\n<!-- hive:filed-for-help scanner -->"))
	c, _, res := ffhSweep(t, f)
	if res.Released != 1 {
		t.Fatalf("first pass: %+v", res)
	}
	res, err := c.SweepFiledForHelpOnClosedIssues(context.Background(), FiledForHelpCloseSweepConfig{Repos: []string{"org/repo"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Released != 0 || res.Held != 0 || res.Skipped != 1 || len(f.edits) != 1 || len(f.posts) != 1 {
		t.Fatalf("second pass wrote: %+v edits=%v posts=%v", res, f.edits, f.posts)
	}
}

// Everything that is not a closed issue carrying a live marker is skipped:
// the sweep must not widen into a general closed-issue editor.
func TestFiledForHelpCloseSweepSkips(t *testing.T) {
	open := ffhClosedIssue(501, "Still open.\n\n<!-- hive:filed-for-help scanner -->")
	open["state"] = "open"
	pr := ffhClosedIssue(502, "A pull request.\n\n<!-- hive:filed-for-help scanner -->")
	pr["pull_request"] = map[string]any{"url": "https://api.github.com/repos/org/repo/pulls/502"}
	plain := ffhClosedIssue(503, "No marker at all.")
	f := newFFHFake(open, pr, plain)
	_, recs, res := ffhSweep(t, f)
	if res.Released != 0 || res.Held != 0 || res.Skipped != 3 || len(f.edits)+len(f.posts) != 0 {
		t.Fatalf("result %+v edits=%v posts=%v", res, f.edits, f.posts)
	}
	assertTypedWrite(t, *recs, AuditActionFiledForHelpCloseReleased, "org/repo", 0, 0)
}

// A note the sweep already posted (a previous pass whose body edit failed)
// is not posted twice; the strip still happens.
func TestFiledForHelpCloseSweepNoteNotDuplicated(t *testing.T) {
	f := newFFHFake(ffhClosedIssue(500, "Body.\n\n<!-- hive:filed-for-help architect -->"))
	f.notes[500] = true
	_, _, res := ffhSweep(t, f)
	if res.Released != 1 || len(f.edits) != 1 || len(f.posts) != 0 {
		t.Fatalf("result %+v edits=%v posts=%v", res, f.edits, f.posts)
	}
	if strings.Contains(f.bodies[500], "hive:filed-for-help") {
		t.Fatalf("marker survived the strip:\n%s", f.bodies[500])
	}
}

// When the write-back gate refuses the release, nothing reaches GitHub, the
// refusal is counted for the dashboard drill-down, and no audit entry is
// written for a write that did not land.
func TestFiledForHelpCloseSweepHeldByGate(t *testing.T) {
	// The gate's own-item path never holds a hive-filed issue, so the held
	// case is a stranger's issue carrying the marker (hand-crafted, or a
	// marker left by an account the hive no longer claims).
	issue := ffhClosedIssue(500, "Body.\n\n<!-- hive:filed-for-help scanner -->")
	issue["user"] = map[string]any{"login": "somebody"}
	f := newFFHFake(issue)
	c := ffhClient(t, f)
	recs := captureAudit(c)
	gate := writeback.New(writeback.Config{}, writeback.Deps{LevelFor: func(string) int { return 1 }}, "")
	c.SetWritebackGate(gate)
	res, err := c.SweepFiledForHelpOnClosedIssues(context.Background(), FiledForHelpCloseSweepConfig{Repos: []string{"org/repo"}})
	if err != nil || res.Released != 0 || res.Held != 1 || res.Skipped != 0 || len(f.edits)+len(f.posts) != 0 {
		t.Fatalf("result=%+v err=%v edits=%v posts=%v", res, err, f.edits, f.posts)
	}
	if !strings.Contains(f.bodies[500], "hive:filed-for-help") {
		t.Fatal("a held release must leave the marker in place")
	}
	if suppressed := gate.Recent(); len(suppressed) != 1 || suppressed[0].Kind != writeback.KindGateComment || suppressed[0].Number != 500 {
		t.Fatalf("suppressed=%+v", suppressed)
	}
	assertTypedWrite(t, *recs, AuditActionFiledForHelpCloseReleased, "org/repo", 500, 0)
}

// The note names the filer and says why the marker is moot, in words a
// person reading the closed issue can check.
func TestFiledForHelpCloseNote(t *testing.T) {
	note := filedForHelpCloseNote("telemetry-agent")
	if !strings.HasPrefix(note, filedForHelpCloseMarker) {
		t.Fatalf("note lacks marker:\n%s", note)
	}
	for _, want := range []string{
		"`<!-- hive:filed-for-help telemetry-agent -->`",
		"filed without `--claim`",
		"This issue is closed",
		"stage/085",
		"not put back if the issue is reopened",
	} {
		if !strings.Contains(note, want) {
			t.Fatalf("note missing %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "—") {
		t.Fatalf("note must use plain dashes:\n%s", note)
	}
}
