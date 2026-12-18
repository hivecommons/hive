package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// Decompose-time bundle stamping (#22364): the issue relay stamps the
// consolidator's directive on the root when it files a decomposition child,
// an explicit separate/parallel instruction selects the separate marker, a
// root that already carries a ruling is left alone, and a non-decomposed
// create is untouched.

// bundleStampServer is the issue mock extended with the root-issue
// endpoints the stamp reads and writes: GET /issues/{parent} serves
// rootBody, PATCH /issues/{parent} records the edited body. The create,
// dedupe, label and sub-issue link endpoints behave like
// newIssueMockServerWithSubIssues.
func bundleStampServer(t *testing.T, rootBody string) (*httptest.Server, *int, *[]string, *sync.Map) {
	t.Helper()
	created := 0
	var linked []string
	var patched sync.Map // parent number -> edited body
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sub_issues"):
			// POST links the created child; GET is the breakdown guard's
			// sub-issue list, empty so a first child is never blocked.
			if r.Method == "POST" {
				linked = append(linked, r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":1}`)
			} else {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `[]`)
			}
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":990099,"number":99,"html_url":"https://github.example/o/r/issues/99"}`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/issues/"):
			w.Header().Set("Content-Type", "application/json")
			b, _ := json.Marshal(map[string]any{
				"number": 100, "title": "root", "state": "open", "body": rootBody,
				"html_url": "https://github.example/o/r/issues/100",
			})
			_, _ = w.Write(b)
		case r.Method == "PATCH" && strings.Contains(r.URL.Path, "/issues/"):
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			patched.Store(strings.TrimPrefix(r.URL.Path, "/repos/o/r/issues/"), payload.Body)
			w.Header().Set("Content-Type", "application/json")
			b, _ := json.Marshal(map[string]any{"number": 100, "body": payload.Body})
			_, _ = w.Write(b)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &created, &linked, &patched
}

func stampResult(t *testing.T, reqPath string) IssueResponse {
	t.Helper()
	resultData, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("reading result file: %v", err)
	}
	var resp IssueResponse
	if err := json.Unmarshal(resultData, &resp); err != nil {
		t.Fatalf("unmarshaling result: %v", err)
	}
	return resp
}

// A decomposition child filed with no instruction stamps the consolidator's
// marker on the root, so the family defaults to one work package.
func TestIssueRequestWatcher_StampsConsolidateOnDecomposedRoot(t *testing.T) {
	srv, created, _, patched := bundleStampServer(t, "RFC: three parts of one feature.")
	c := issueTestClient(t, srv.URL)
	c.SetIssueClaimLedger(claimedByAgent("scanner"))
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] split child", Body: "Part of #100 - additional report details", Agent: "scanner", Parent: 100,
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if *created != 1 {
		t.Fatalf("expected 1 issue created, got %d", *created)
	}
	body, ok := patched.Load("100")
	if !ok {
		t.Fatalf("expected the root's body to be edited with the bundle directive")
	}
	got := body.(string)
	want := "RFC: three parts of one feature.\n\n<!-- hive:bundle consolidate -->"
	if got != want {
		t.Fatalf("root body = %q, want %q", got, want)
	}
	if d := ParseBundleDirective(got); d != BundleDirectiveConsolidate {
		t.Fatalf("stamped body parses as %q, want consolidate", d)
	}
	resp := stampResult(t, reqPath)
	if !resp.OK || resp.RootBundleDirective != BundleDirectiveConsolidate {
		t.Fatalf("expected OK result naming the consolidate stamp, got %+v", resp)
	}
	if resp.RootBundleDirectiveError != "" {
		t.Fatalf("unexpected stamp error: %s", resp.RootBundleDirectiveError)
	}
}

// The second child of the same root finds the marker already there and
// stamps nothing: one stamp per family, not one per child.
func TestIssueRequestWatcher_SecondChildDoesNotRestamp(t *testing.T) {
	rootBody := "RFC: three parts of one feature.\n\n<!-- hive:bundle consolidate -->"
	srv, created, _, patched := bundleStampServer(t, rootBody)
	c := issueTestClient(t, srv.URL)
	c.SetIssueClaimLedger(claimedByAgent("scanner"))
	dir := withIssueDir(t)

	_, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] split child two", Body: "Part of #100 - additional report details", Agent: "scanner", Parent: 100,
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if *created != 1 {
		t.Fatalf("expected 1 issue created, got %d", *created)
	}
	patched.Range(func(_, _ any) bool {
		t.Fatalf("expected no root edit when the directive is already stamped")
		return false
	})
}

// An explicit separate (or parallel) instruction from the decomposer
// selects the separate marker instead: deliberately parallel children stay
// one PR each.
func TestIssueRequestWatcher_SeparateInstructionStampsSeparate(t *testing.T) {
	for _, instruction := range []string{"separate", "parallel", "SEPARATE"} {
		t.Run(instruction, func(t *testing.T) {
			srv, created, _, patched := bundleStampServer(t, "RFC: deliberately parallel concerns.")
			c := issueTestClient(t, srv.URL)
			c.SetIssueClaimLedger(claimedByAgent("scanner"))
			dir := withIssueDir(t)

			reqPath, err := WriteIssueRequest(dir, IssueRequest{
				Repo: "o/r", Title: "[scanner] split child", Body: "Part of #100 - additional report details",
				Agent: "scanner", Parent: 100, BundleDirective: instruction,
			})
			if err != nil {
				t.Fatal(err)
			}

			c.ProcessIssueRequestsOnce(context.Background())

			if *created != 1 {
				t.Fatalf("expected 1 issue created, got %d", *created)
			}
			body, ok := patched.Load("100")
			if !ok {
				t.Fatalf("expected the root's body to be edited with the separate directive")
			}
			if d := ParseBundleDirective(body.(string)); d != BundleDirectiveSeparate {
				t.Fatalf("stamped body parses as %q, want separate", d)
			}
			resp := stampResult(t, reqPath)
			if !resp.OK || resp.RootBundleDirective != BundleDirectiveSeparate {
				t.Fatalf("expected OK result naming the separate stamp, got %+v", resp)
			}
		})
	}
}

// An explicit separate instruction flips an earlier consolidate stamp:
// last-wins is the documented marker precedence, and the decomposer is the
// authority while the breakdown is being filed.
func TestIssueRequestWatcher_ExplicitSeparateFlipsEarlierStamp(t *testing.T) {
	rootBody := "RFC: three parts.\n\n<!-- hive:bundle consolidate -->"
	srv, created, _, patched := bundleStampServer(t, rootBody)
	c := issueTestClient(t, srv.URL)
	c.SetIssueClaimLedger(claimedByAgent("scanner"))
	dir := withIssueDir(t)

	_, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] split child", Body: "Part of #100 - additional report details",
		Agent: "scanner", Parent: 100, BundleDirective: "separate",
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if *created != 1 {
		t.Fatalf("expected 1 issue created, got %d", *created)
	}
	body, ok := patched.Load("100")
	if !ok {
		t.Fatalf("expected the root's body to be edited with the separate directive")
	}
	got := body.(string)
	if !strings.HasSuffix(got, "<!-- hive:bundle consolidate -->\n\n<!-- hive:bundle separate -->") {
		t.Fatalf("root body = %q, want the separate marker appended after the earlier one", got)
	}
	if d := ParseBundleDirective(got); d != BundleDirectiveSeparate {
		t.Fatalf("stamped body parses as %q, want separate (last wins)", d)
	}
}

// A root that already carries a ruling - typed marker or the prose form a
// maintainer writes - is not overridden by a default stamp: a decomposition
// that arrives with no instruction leaves the ruling in force.
func TestIssueRequestWatcher_DefaultStampSkipsRuledRoot(t *testing.T) {
	rulings := []string{
		"Family tracker.\n\n<!-- hive:bundle separate -->",
		"Dispatch directive for this family: SEPARATE. Implement them one PR per child.",
	}
	for _, rootBody := range rulings {
		t.Run(rootBody, func(t *testing.T) {
			srv, created, _, patched := bundleStampServer(t, rootBody)
			c := issueTestClient(t, srv.URL)
			c.SetIssueClaimLedger(claimedByAgent("scanner"))
			dir := withIssueDir(t)

			reqPath, err := WriteIssueRequest(dir, IssueRequest{
				Repo: "o/r", Title: "[scanner] split child", Body: "Part of #100 - additional report details", Agent: "scanner", Parent: 100,
			})
			if err != nil {
				t.Fatal(err)
			}

			c.ProcessIssueRequestsOnce(context.Background())

			if *created != 1 {
				t.Fatalf("expected 1 issue created, got %d", *created)
			}
			patched.Range(func(_, _ any) bool {
				t.Fatalf("expected no root edit for an already-ruled root")
				return false
			})
			resp := stampResult(t, reqPath)
			if !resp.OK || resp.RootBundleDirective != "" || resp.RootBundleDirectiveError != "" {
				t.Fatalf("expected OK result with no stamp, got %+v", resp)
			}
		})
	}
}

// A create with no parent is not a decomposition: nothing is stamped
// anywhere, and the created issue's own body carries no marker.
func TestIssueRequestWatcher_NoParentNoBundleStamp(t *testing.T) {
	srv, created, _, patched := bundleStampServer(t, "root body")
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	_, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] standalone", Body: "no parent here - additional report details", Agent: "scanner",
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if *created != 1 {
		t.Fatalf("expected 1 issue created, got %d", *created)
	}
	patched.Range(func(_, _ any) bool {
		t.Fatalf("expected no issue-body edit for a non-decomposed create")
		return false
	})
}

// A bundle directive on anything but a decomposition child, or an
// unrecognized value, is quarantined before any GitHub call: it can never
// succeed, so it must never retry.
func TestIssueRequestWatcher_BundleDirectiveShapeRefused(t *testing.T) {
	srv, created, _, _ := bundleStampServer(t, "root body")
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	noParent, _ := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] standalone", Body: "standalone work - additional report details", Agent: "scanner", BundleDirective: "separate",
	})
	badValue, _ := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] split child", Body: "Part of #100 - additional report details", Agent: "scanner", Parent: 100, BundleDirective: "sideways",
	})
	onComment, _ := WriteIssueRequest(dir, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 5, Body: "a comment body", Agent: "scanner", BundleDirective: "separate",
	})

	c.ProcessIssueRequestsOnce(context.Background())

	for _, p := range []string{noParent, badValue, onComment} {
		if _, err := os.Stat(p + ".bad"); err != nil {
			t.Errorf("expected %s.bad quarantine: %v", p, err)
		}
	}
	if *created != 0 {
		t.Fatalf("expected no issue created for refused requests, got %d", *created)
	}
}

// A stamp failure (the root unreadable) never fails the child's create: the
// result reports the error, the issue is still filed and consumed.
func TestIssueRequestWatcher_BundleStampFailureDoesNotFailCreate(t *testing.T) {
	created := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":990099,"number":99,"html_url":"https://github.example/o/r/issues/99"}`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/issues/"):
			// The root cannot be read (moved, permissions, transient 5xx).
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] split child", Body: "Part of #100 - additional report details", Agent: "scanner", Parent: 100,
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if created != 1 {
		t.Fatalf("expected the child created despite the stamp failure, got %d", created)
	}
	resp := stampResult(t, reqPath)
	if !resp.OK {
		t.Fatalf("expected OK=true even though the stamp failed, got %+v", resp)
	}
	if resp.RootBundleDirectiveError == "" {
		t.Fatalf("expected RootBundleDirectiveError to be populated on stamp failure")
	}
}
