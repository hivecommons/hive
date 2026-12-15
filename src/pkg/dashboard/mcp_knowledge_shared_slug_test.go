package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/knowledge"
)

// sharedSlugServer builds the anonymous public-knowledge surface over two
// vaults, each holding a fact under the SAME slug. A body read back by slug
// resolves to the first connected store, so the pair is ordered: whatever the
// first vault holds is what an unchecked re-read would serve.
func sharedSlugServer(t *testing.T, first, second map[string]string) *Server {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	s := NewServerWithAuth(0, "dashboard-secret", logger)
	s.RegisterAPI(testDeps(t))
	api := knowledge.NewKnowledgeAPI(nil, knowledge.KnowledgeConfig{Enabled: true, Engine: "file"}, logger)
	connectSharedSlugVault(t, api, "first", first)
	connectSharedSlugVault(t, api, "second", second)
	s.deps.Knowledge = api
	return s
}

// connectSharedSlugVault connects a vault whose files all carry the same
// modification time, so two stores' copies of one slug cannot be told apart
// by it: only the public filter can tell them apart.
func connectSharedSlugVault(t *testing.T, api *knowledge.KnowledgeAPI, name string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for fname, content := range files {
		path := filepath.Join(dir, fname)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	if err := api.ConnectVault(dir, name); err != nil {
		t.Fatalf("ConnectVault %s: %v", name, err)
	}
}

func sharedSlugToolText(t *testing.T, s *Server, tool, args string) string {
	t.Helper()
	rec := mcpCall(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: HTTP %d body=%q", tool, rec.Code, rec.Body.String())
	}
	text, _ := rpcToolText(t, decodeRPC(t, rec))
	return text
}

// The first vault holds a copy the tag allow-list refuses; the second holds a
// public fact under the same slug. The bodies are the same length and the
// files carry the same modification time, so only the public filter tells the
// copies apart. Nothing from the refused copy may be served.
func TestPublicKnowledgeSharedSlugNeverServesCopyOutsideTagAllowList(t *testing.T) {
	t.Setenv(publicKnowledgeEnabledEnv, "1")
	t.Setenv(publicKnowledgeTagsEnv, "public")
	private := "INTERNAL-ONLY rotation runbook for the staging database."
	public := "Public note: cache the hot path in Redis, expire hourly."
	if len(private) != len(public) {
		t.Fatalf("test bodies must be the same length: %d vs %d", len(private), len(public))
	}
	s := sharedSlugServer(t,
		map[string]string{
			"notes.md": "---\ntitle: Internal Notes\ntype: pattern\ntags: [internal]\n---\n" + private + "\n",
		},
		map[string]string{
			"notes.md": "---\ntitle: Shared Notes\ntype: pattern\ntags: [public]\n---\n" + public + "\n",
		})

	// knowledge_get by slug.
	text := sharedSlugToolText(t, s, "knowledge_get", `{"slug":"notes"}`)
	if strings.Contains(strings.ToLower(text), "internal") {
		t.Errorf("knowledge_get served the copy the tag allow-list refuses:\n%s", text)
	}
	for _, want := range []string{"Shared Notes", public} {
		if !strings.Contains(text, want) {
			t.Errorf("knowledge_get missing %q:\n%s", want, text)
		}
	}

	// The whole export.
	md := sharedSlugToolText(t, s, "knowledge_export", `{}`)
	if strings.Contains(strings.ToLower(md), "internal") {
		t.Errorf("knowledge_export served the copy the tag allow-list refuses:\n%s", md)
	}
	if !strings.Contains(md, "Shared Notes") || !strings.Contains(md, public) {
		t.Errorf("knowledge_export missing the public fact:\n%s", md)
	}

	// Search that finds the slug.
	text = sharedSlugToolText(t, s, "knowledge_search", `{"query":"notes cache","limit":50}`)
	if strings.Contains(strings.ToLower(text), "internal") {
		t.Errorf("knowledge_search served the copy the tag allow-list refuses:\n%s", text)
	}
	if !strings.Contains(text, "Shared Notes") {
		t.Errorf("knowledge_search missing the public fact:\n%s", text)
	}
}

// As above for the approved-only rule: the copy a read by slug resolves to is
// a draft.
func TestPublicKnowledgeSharedSlugNeverServesUnapprovedCopy(t *testing.T) {
	t.Setenv(publicKnowledgeEnabledEnv, "1")
	t.Setenv(publicKnowledgeTagsEnv, "")
	private := "UNREVIEWED-DRAFT guidance which nobody has approved."
	public := "Approved guidance: retry three times, then back off."
	if len(private) != len(public) {
		t.Fatalf("test bodies must be the same length: %d vs %d", len(private), len(public))
	}
	s := sharedSlugServer(t,
		map[string]string{
			"retry-policy.md": "---\ntitle: Retry policy (draft)\ntype: gotcha\nstate: draft\n---\n" + private + "\n",
		},
		map[string]string{
			"retry-policy.md": "---\ntitle: Retry policy\ntype: gotcha\nstate: approved\n---\n" + public + "\n",
		})

	for tool, out := range map[string]string{
		"knowledge_get":    sharedSlugToolText(t, s, "knowledge_get", `{"slug":"retry-policy"}`),
		"knowledge_export": sharedSlugToolText(t, s, "knowledge_export", `{}`),
		"knowledge_search": sharedSlugToolText(t, s, "knowledge_search", `{"query":"retry policy","limit":50}`),
	} {
		if strings.Contains(strings.ToLower(out), "draft") {
			t.Errorf("%s served the draft copy:\n%s", tool, out)
		}
		for _, want := range []string{"Retry policy", public} {
			if !strings.Contains(out, want) {
				t.Errorf("%s missing %q:\n%s", tool, want, out)
			}
		}
	}
}

// Two public facts under one slug: each entry keeps its own text, not the
// copy a read by slug resolves to.
func TestPublicKnowledgeSharedSlugEntriesKeepTheirOwnText(t *testing.T) {
	t.Setenv(publicKnowledgeEnabledEnv, "1")
	t.Setenv(publicKnowledgeTagsEnv, "")
	own := map[string]string{
		"Setup A": "Team A installs with make.",
		"Setup B": "Team B installs from a container image.",
	}
	s := sharedSlugServer(t,
		map[string]string{"setup.md": "---\ntitle: Setup A\ntype: pattern\n---\n" + own["Setup A"] + "\n"},
		map[string]string{"setup.md": "---\ntitle: Setup B\ntype: pattern\n---\n" + own["Setup B"] + "\n"},
	)

	export := sharedSlugToolText(t, s, "knowledge_export", `{}`)
	for title, body := range own {
		if want := "### " + title + "\n\n" + body + "\n"; !strings.Contains(export, want) {
			t.Errorf("knowledge_export: missing %q:\n%s", want, export)
		}
	}

	text := sharedSlugToolText(t, s, "knowledge_search", `{"query":"setup container image","limit":50}`)
	var found struct {
		Results []publicFact `json:"results"`
	}
	if err := json.Unmarshal([]byte(text), &found); err != nil {
		t.Fatalf("decode search: %v\n%s", err, text)
	}
	seen := map[string]bool{}
	for _, r := range found.Results {
		if r.Slug != "setup" {
			continue
		}
		seen[r.Title] = true
		if r.Body != own[r.Title] {
			t.Errorf("knowledge_search: %q carries another copy's text %q", r.Title, r.Body)
		}
	}
	if !seen["Setup A"] || !seen["Setup B"] {
		t.Errorf("knowledge_search: want both facts under slug setup, got %v:\n%s", seen, text)
	}
}

// A lone public fact is still served whole by every body-serving tool.
func TestPublicKnowledgeFactIsServedWholeFromItsOwnStore(t *testing.T) {
	t.Setenv(publicKnowledgeEnabledEnv, "1")
	t.Setenv(publicKnowledgeTagsEnv, "public")
	whole := strings.Repeat("Redis caching detail sentence. ", 20) + "END-MARKER"
	s := sharedSlugServer(t,
		map[string]string{},
		map[string]string{
			"long-caching-notes.md": "---\ntitle: Long Caching Notes\ntype: pattern\ntags: [public]\n---\n" + whole + "\n",
		})
	for tool, out := range map[string]string{
		"knowledge_get":    sharedSlugToolText(t, s, "knowledge_get", `{"slug":"long-caching-notes"}`),
		"knowledge_export": sharedSlugToolText(t, s, "knowledge_export", `{}`),
		"knowledge_search": sharedSlugToolText(t, s, "knowledge_search", `{"query":"long caching notes","limit":50}`),
	} {
		if !strings.Contains(out, whole) {
			t.Errorf("%s: body is cut, want all %d bytes ending in END-MARKER:\n%s", tool, len(whole), out)
		}
	}
}
