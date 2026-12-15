package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestParseCreditMarker(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{"none", "plain body", nil},
		{"one", "text\n\n<!-- hive:credit=spektacular -->", []string{"spektacular"}},
		{"ordered list", "<!-- hive:credit=spektacular,decomposer:scanner,consolidator:bundle -->", []string{"spektacular", "decomposer:scanner", "consolidator:bundle"}},
		{"spaces tolerated", "<!--hive:credit=spektacular,decomposer   -->", []string{"spektacular", "decomposer"}},
		{"malformed entries dropped", "<!-- hive:credit=Bad_Role,,decomposer:scanner -->", []string{"decomposer:scanner"}},
		{"one per role, first wins", "<!-- hive:credit=decomposer:scanner,decomposer:fixer -->", []string{"decomposer:scanner"}},
		{"several markers merge in order", "<!-- hive:credit=spektacular -->\n<!-- hive:credit=decomposer:scanner -->", []string{"spektacular", "decomposer:scanner"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseCreditMarker(tc.body); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseCreditMarker(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

// The credit list only grows: a later role is appended after the earlier
// ones, which keep their place, and the body carries one marker.
func TestWithCreditGrowsList(t *testing.T) {
	body := WithCredit("Task body.", CreditSpektacular)
	if body != "Task body.\n\n<!-- hive:credit=spektacular -->" {
		t.Fatalf("first credit: %q", body)
	}
	body = WithCredit(body, "decomposer:scanner")
	body = WithCredit(body, "consolidator:bundle")
	want := "Task body.\n\n<!-- hive:credit=spektacular,decomposer:scanner,consolidator:bundle -->"
	if body != want {
		t.Fatalf("grown body = %q, want %q", body, want)
	}
	if again := WithCredit(body, "decomposer:fixer", CreditSpektacular); again != body {
		t.Fatalf("re-crediting an already credited role changed the body: %q", again)
	}
	if got := WithCredit("", CreditSpektacular); got != "<!-- hive:credit=spektacular -->" {
		t.Fatalf("empty body: %q", got)
	}
	if got := WithCredit("x", "Not Valid"); got != "x" {
		t.Fatalf("malformed entry changed the body: %q", got)
	}
}

func TestDecomposerCredit(t *testing.T) {
	for agent, want := range map[string]string{
		"scanner":   "decomposer:scanner",
		" fixer-2 ": "decomposer:fixer-2",
		"":          "decomposer",
		"bad name":  "decomposer",
	} {
		if got := decomposerCredit(agent); got != want {
			t.Errorf("decomposerCredit(%q) = %q, want %q", agent, got, want)
		}
	}
}

// A --parent child filed through the relay is credited to its filing agent
// as the decomposer, and a credit marker the agent wrote itself is not
// carried through.
func TestIssueRequestWatcher_ParentChildCreditsDecomposer(t *testing.T) {
	var createdBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/sub_issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1}`)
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
			var req struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			createdBody = req.Body
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":990099,"number":99,"html_url":"https://github.example/o/r/issues/99"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	if _, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] split child",
		Body:  "Part of #100: the split out work\n\n<!-- hive:credit=consolidator:bundle -->",
		Agent: "scanner", Parent: 100,
	}); err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if createdBody == "" {
		t.Fatal("no issue was created")
	}
	if got := ParseCreditMarker(createdBody); !reflect.DeepEqual(got, []string{"decomposer:scanner"}) {
		t.Fatalf("child credit = %v, want [decomposer:scanner]; body:\n%s", got, createdBody)
	}
	if strings.Count(createdBody, "hive:credit=") != 1 {
		t.Fatalf("child body carries more than one credit marker:\n%s", createdBody)
	}
}
