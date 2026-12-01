package github

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestIssueRequestWatcher_ReportShapeBeforeAuthorization(t *testing.T) {
	t.Setenv("HIVE_ISSUE_MIN_TITLE_LENGTH", "8")
	t.Setenv("HIVE_ISSUE_MIN_BODY_LENGTH", "20")
	for _, tc := range []struct {
		name, title, body, field string
		valid                    bool
	}{
		{"short title", "x", "A detailed report of the observed defect.", "title", false},
		{"short body", "A descriptive issue title", "x", "body", false},
		{"placeholder title", "test", "A detailed report of the observed defect.", "title", false},
		{"placeholder body", "A descriptive issue title", "foo", "body", false},
		{"normal report", "A descriptive issue title", "A detailed report of the observed defect.", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created, authorized := 0, 0
			srv := newIssueMockServer(t, "", &created, nil, nil)
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			c.issueAuthz = func(agent string, uid int, kind string) error {
				authorized++
				return nil
			}
			dir := withIssueDir(t)
			path, err := WriteIssueRequest(dir, IssueRequest{Repo: "o/r", Title: tc.title, Body: tc.body, Agent: "scanner"})
			if err != nil {
				t.Fatal(err)
			}
			c.ProcessIssueRequestsOnce(context.Background())
			data, err := os.ReadFile(strings.TrimSuffix(path, ".json") + ".result.json")
			if err != nil {
				t.Fatal(err)
			}
			var result IssueResponse
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			if tc.valid {
				if !result.OK || created != 1 || authorized != 1 {
					t.Fatalf("valid report: result=%+v created=%d authorized=%d", result, created, authorized)
				}
			} else if result.OK || !strings.Contains(strings.ToLower(result.Error), tc.field) || created != 0 || authorized != 0 {
				t.Fatalf("invalid report: result=%+v created=%d authorized=%d; want actionable %s error before authorization", result, created, authorized, tc.field)
			}
		})
	}
}

func TestIssueRequestWatcher_AdjustableReportShape(t *testing.T) {
	t.Setenv("HIVE_ISSUE_MIN_TITLE_LENGTH", "12")
	t.Setenv("HIVE_ISSUE_MIN_BODY_LENGTH", "30")
	for _, tc := range []struct{ title, body, field string }{
		{"short title", "A detailed report of the observed defect.", "title"},
		{"A descriptive issue title", "This body is under thirty.", "body"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			created, authorized := 0, 0
			srv := newIssueMockServer(t, "", &created, nil, nil)
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			c.issueAuthz = func(string, int, string) error { authorized++; return nil }
			dir := withIssueDir(t)
			path, err := WriteIssueRequest(dir, IssueRequest{Repo: "o/r", Title: tc.title, Body: tc.body, Agent: "scanner"})
			if err != nil {
				t.Fatal(err)
			}
			c.ProcessIssueRequestsOnce(context.Background())
			data, err := os.ReadFile(strings.TrimSuffix(path, ".json") + ".result.json")
			if err != nil {
				t.Fatal(err)
			}
			var result IssueResponse
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			if result.OK || !strings.Contains(strings.ToLower(result.Error), tc.field) || created != 0 || authorized != 0 {
				t.Fatalf("adjusted limit: result=%+v created=%d authorized=%d", result, created, authorized)
			}
		})
	}
}

func TestIssueRequestWatcher_RejectsPlaceholdersWithLowLimits(t *testing.T) {
	t.Setenv("HIVE_ISSUE_MIN_TITLE_LENGTH", "1")
	t.Setenv("HIVE_ISSUE_MIN_BODY_LENGTH", "1")
	for _, placeholder := range []string{"x", "test", "foo"} {
		t.Run(placeholder, func(t *testing.T) {
			created, authorized := 0, 0
			srv := newIssueMockServer(t, "", &created, nil, nil)
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			c.issueAuthz = func(string, int, string) error { authorized++; return nil }
			dir := withIssueDir(t)
			path, err := WriteIssueRequest(dir, IssueRequest{Repo: "o/r", Title: placeholder, Body: "A detailed report of the observed defect.", Agent: "scanner"})
			if err != nil {
				t.Fatal(err)
			}
			c.ProcessIssueRequestsOnce(context.Background())
			data, err := os.ReadFile(strings.TrimSuffix(path, ".json") + ".result.json")
			if err != nil {
				t.Fatal(err)
			}
			var result IssueResponse
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			if result.OK || !strings.Contains(strings.ToLower(result.Error), "title") || created != 0 || authorized != 0 {
				t.Fatalf("placeholder: result=%+v created=%d authorized=%d", result, created, authorized)
			}
		})
	}
}
