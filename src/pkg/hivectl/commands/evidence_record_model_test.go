package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func TestEvidenceRecordModelCommand(t *testing.T) {
	var got map[string]any
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"number":7}`)
	}))
	defer server.Close()
	for _, ref := range []string{"o/r#7", "https://github.com/o/r/pull/7"} {
		if _, _, err := execute(t, server, "", "evidence", "record-model", ref, "--backend", "claude", "--model", "claude-opus-5"); err != nil {
			t.Fatal(err)
		}
		if path != "POST /api/evidence/pr-author/o/r/7" || got["model"] != "claude-opus-5" || got["backend"] != "claude" {
			t.Fatalf("%s: request = %s %v", ref, path, got)
		}
	}
	if _, _, err := execute(t, server, "", "evidence", "record-model", "o/r#7"); ExitCode(err) != ExitUsage {
		t.Fatalf("missing flags: %v", err)
	}
}

func TestBackfillAuthorFromAuditLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	lines := `{"ts":"2026-12-29T13:00:00Z","user":"alice","action":"relay_task_completed","detail":"model=claude-sonnet-5.6, duration_s=600, pr_url=https://github.com/o/r/pull/5, task=ct-1, verdict=shipped","repo":"o/r","target":4}
{"ts":"2026-12-29T13:00:01Z","user":"system","action":"pr_attribution_reconciled","detail":"repo=o/r, number=5, reconciled=true, backend=copilot, model=claude-sonnet-5.6","repo":"o/r","target":5}
`
	if err := os.WriteFile(log, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	records := ghpkg.OpenPRAuthorLookup(log)
	pr := func(number int, login string) backfillPR {
		p := backfillPR{Number: number, CreatedAt: time.Date(2026, 12, 29, 12, 55, 0, 0, time.UTC)}
		p.User.Login = login
		return p
	}
	tests := []struct {
		name string
		pr   backfillPR
		want evidence.Author
		rule string
	}{
		{"recorded relay run", pr(5, "alice"), evidence.Author{Login: "alice", Kind: evidence.AuthorAgent, Agent: "contributor", Backend: "copilot", Model: "claude-sonnet-5.6"}, authorRuleAuditLog},
		{"a worker's PR without a record", pr(6, "alice"), evidence.Author{Login: "alice", Kind: evidence.AuthorHuman, Model: "unknown"}, authorRuleNoRecord},
		{"a person who never worked for the hive", pr(6, "bob"), evidence.Author{Login: "bob", Kind: evidence.AuthorHuman}, authorRuleHuman},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, rule := backfillAuthor("o/r", tt.pr, nil, &records); got != tt.want || rule != tt.rule {
				t.Fatalf("author = %+v (%s), want %+v (%s)", got, rule, tt.want, tt.rule)
			}
		})
	}
	old := &evidence.Bundle{Repo: "o/r", Number: 5, Backfilled: true, Backfill: &evidence.Backfill{AuthorKindRule: authorRuleHuman},
		Author: evidence.Author{Login: "alice", Kind: evidence.AuthorHuman}}
	opts := &evidenceBackfillOptions{refreshFields: []string{refreshFieldAuthor}, records: &records}
	if !refreshBackfilled(old, pr(5, "alice"), opts) || old.Author != tests[0].want || refreshBackfilled(old, pr(5, "alice"), opts) {
		t.Fatalf("refresh left %+v", old.Author)
	}
}
