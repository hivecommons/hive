package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/knowledge"
)

// #23961: an owner can retire an entry held by the bead synthesizer's
// reserved vault through the state endpoint, and a change the endpoint cannot
// make answers 404 naming the layer that holds the entry.
func TestKnowledgeEntryStateRetiresNonWritableEntry(t *testing.T) {
	s := knowledgeTOCServer(t)
	knowledge.SetBaseDirForTest(t, t.TempDir())
	knowledge.IsolateRetirementsForTest(t)
	synth := filepath.Join(t.TempDir(), "bead-synth-wiki")
	if err := os.MkdirAll(synth, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(synth, "stale-synth.md"), []byte("---\ntitle: Stale Synth\ntype: gotcha\nlayer: project\nsource: bead:x\n---\nNo docs index exists.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.deps.Knowledge.ConnectVault(synth, "bead-synth-wiki"); err != nil {
		t.Fatal(err)
	}

	rec := doKnowledgeStatePut(s, "stale-synth", "alice", true, `{"state":"draft"}`)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `\"bead-synth-wiki\"`) {
		t.Fatalf("draft on a reserved-vault entry = %d %s, want 404 naming bead-synth-wiki", rec.Code, rec.Body.String())
	}

	rec = doKnowledgeStatePut(s, "stale-synth", "alice", true, `{"state":"deprecated","reason":"docs index exists"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("retire status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["retired"] != true || resp["state"] != "deprecated" || resp["previous_state"] != "approved" {
		t.Fatalf("response = %v", resp)
	}
	entries := knowledgeStateAudit(s, "knowledge_retire")
	if len(entries) != 1 || entries[0].User != "alice" || !strings.Contains(entries[0].Detail, "reason=docs index exists") {
		t.Fatalf("knowledge_retire audit = %+v", s.audit.Recent(0))
	}
	if _, toc := tocGet(t, s, "/api/knowledge/toc"); strings.Contains(tocIDs(t, toc), "stale-synth") {
		t.Fatal("retired entry still in the default TOC")
	}
	if code, entry := tocGet(t, s, "/api/knowledge/entry/stale-synth?include_states=deprecated"); code != http.StatusOK || entry == nil {
		t.Fatalf("retired entry is not readable with include_states=deprecated: %d", code)
	}

	rec = doKnowledgeStatePut(s, "stale-synth", "alice", true, `{"state":"approved","reason":"still true"}`)
	if rec.Code != http.StatusOK || len(knowledgeStateAudit(s, "knowledge_restore")) != 1 {
		t.Fatalf("restore = %d %s audit=%+v", rec.Code, rec.Body.String(), s.audit.Recent(0))
	}
	if _, toc := tocGet(t, s, "/api/knowledge/toc"); !strings.Contains(tocIDs(t, toc), "stale-synth") {
		t.Fatal("restored entry missing from the TOC")
	}
}
