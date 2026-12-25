package github

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

// neverMergePRJSON is prJSON for hivecommons/hive#2565 by alice, plus the
// draft flag and the labels the never-merge rule reads.
func neverMergePRJSON(draft bool, labels ...string) string {
	var m map[string]any
	_ = json.Unmarshal([]byte(prJSON("hivecommons/hive", "alice", 2565)), &m)
	m["draft"] = draft
	ls := []map[string]any{}
	for _, name := range labels {
		ls = append(ls, map[string]any{"name": name})
	}
	m["labels"] = ls
	b, _ := json.Marshal(m)
	return string(b)
}

// A verified pull request must say whether it can merge as it stands, so the
// completion path can record a draft as a never-merge claim.
func TestVerifyReportedPR_ReportsNeverMerges(t *testing.T) {
	cases := []struct {
		name   string
		draft  bool
		labels []string
		want   bool
	}{
		{"ready", false, nil, false},
		{"other label", false, []string{"size/M"}, false},
		{"draft", true, nil, true},
		{"do-not-merge label", false, []string{"do-not-merge/work-in-progress"}, true},
	}
	for _, tc := range cases {
		ts := verifyMux(t, http.StatusOK, neverMergePRJSON(tc.draft, tc.labels...))
		c := NewClientForTest(ts.URL, "hivecommons", []string{"hive"}, verifyTestLogger())
		res := c.VerifyReportedPR(context.Background(), "hive", "https://github.com/hivecommons/hive/pull/2565", "alice")
		if !res.Verified {
			t.Fatalf("%s: expected verified, got reason=%q err=%v", tc.name, res.Reason, res.Err)
		}
		if res.NeverMerges != tc.want {
			t.Errorf("%s: REST NeverMerges = %v, want %v", tc.name, res.NeverMerges, tc.want)
		}
	}
}

// The GraphQL fallback must report the same fact as the REST read.
func TestPRVerificationFromGraphQL_ReportsNeverMerges(t *testing.T) {
	cases := []struct {
		name  string
		extra string
		want  bool
	}{
		{"ready", `"isDraft":false,"labels":{"nodes":[]}`, false},
		{"other label", `"isDraft":false,"labels":{"nodes":[{"name":"size/M"}]}`, false},
		{"draft", `"isDraft":true,"labels":{"nodes":[]}`, true},
		{"do-not-merge label", `"isDraft":false,"labels":{"nodes":[{"name":"do-not-merge/work-in-progress"}]}`, true},
	}
	for _, tc := range cases {
		body := `{"repository":{"pullRequest":{"state":"OPEN","merged":false,"mergedAt":null,"title":"Fix the widget",` +
			`"createdAt":"2026-12-01T00:00:00Z","body":"Fixes #9","headRefName":"fix-9",` +
			`"author":{"__typename":"User","login":"alice"},` +
			`"baseRepository":{"nameWithOwner":"acme/widgets"},` + tc.extra + `}}}`
		var out prVerifyGraphQLResponse
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("%s: decoding the test response: %v", tc.name, err)
		}
		v, err := prVerificationFromGraphQL(out)
		if err != nil {
			t.Fatalf("%s: prVerificationFromGraphQL: %v", tc.name, err)
		}
		if v.NeverMerges != tc.want {
			t.Errorf("%s: GraphQL NeverMerges = %v, want %v", tc.name, v.NeverMerges, tc.want)
		}
	}
}
