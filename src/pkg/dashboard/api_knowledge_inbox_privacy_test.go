package dashboard

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/inbox"
)

// Every Knowledge read route applies the per-item Inbox privacy filter: the
// fact backing a private Inbox item is not returned to a user outside its
// access list, while a listed user still reads it.

// newKnowledgeInboxPrivacyServer wires a wiki fact ("fact-1", layer project)
// and a connected vault fact of the same slug to an Inbox item that is private
// to "ana".
func newKnowledgeInboxPrivacyServer(t *testing.T) *Server {
	t.Helper()
	s, deps, wiki := apiServerWithKnowledge(t)
	t.Cleanup(wiki.Close)
	deps.Config.Dashboard.AuthorizedUsers = []string{"ana:owner", "bole:read-write"}

	dir := t.TempDir()
	writeVaultFact(t, dir, "fact-1", "Fact One")
	if err := deps.Knowledge.ConnectVault(dir, "privacy-vault"); err != nil {
		t.Fatal(err)
	}

	src := &inboxAudioSource{items: []inbox.Item{{Source: "plaud", ID: "rec-1", FactSlug: "fact-1"}}}
	deps.Inbox = inbox.NewService(config.InboxConfig{Sources: []string{"plaud"}}, inbox.NewStore(""), []inbox.Source{src}, nil, nil)
	deps.Inbox.EnableFolders(inbox.NewFolderStore(filepath.Join(t.TempDir(), "folders.json")))

	rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"ana"},
	}, config.RoleOwner, "ana")
	if rec.Code != http.StatusOK {
		t.Fatalf("set private = %d: %s", rec.Code, rec.Body.String())
	}
	return s
}

func assertKnowledgeRouteHidden(t *testing.T, path string) {
	t.Helper()
	s := newKnowledgeInboxPrivacyServer(t)

	owner := inboxReq(s, http.MethodGet, path, nil, config.RoleOwner, "ana")
	if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), "fact-1") {
		t.Fatalf("listed owner %s = %d %s, want the private fact", path, owner.Code, owner.Body.String())
	}
	bole := inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole")
	if strings.Contains(bole.Body.String(), "fact-1") {
		t.Fatalf("unlisted user %s = %d %s, leaked the private item's fact", path, bole.Code, bole.Body.String())
	}
}

func TestKnowledgeLayerHidesPrivateInboxFact(t *testing.T) {
	assertKnowledgeRouteHidden(t, "/api/knowledge/project")
}

func TestKnowledgeFactHidesPrivateInboxFact(t *testing.T) {
	assertKnowledgeRouteHidden(t, "/api/knowledge/project/fact-1")
}

func TestKnowledgeEntryHidesPrivateInboxFact(t *testing.T) {
	assertKnowledgeRouteHidden(t, "/api/knowledge/entry/fact-1")
}

func TestVaultFactsHidesPrivateInboxFact(t *testing.T) {
	assertKnowledgeRouteHidden(t, "/api/knowledge/vaults/privacy-vault/facts")
}

func TestKnowledgeTOCHidesPrivateInboxFact(t *testing.T) {
	assertKnowledgeRouteHidden(t, "/api/knowledge/toc")
}
