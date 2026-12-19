package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/knowledge"
)

// newInboxPrivacyKnowledgeServer wires the Inbox item of the privacy test
// server to a Knowledge fact every read route can serve: a wiki layer lists
// and reads the same slug, and the item's own vault holds the fact.
func newInboxPrivacyKnowledgeServer(t *testing.T) (s *Server, slug, sourceLayer, vaultName string) {
	t.Helper()
	s = newInboxPrivacyTestServer(t)
	items, err := s.deps.Inbox.Items(context.Background())
	if err != nil || len(items) != 1 || items[0].FactPath == "" || items[0].FactSlug == "" {
		t.Fatalf("inbox items = %+v, err = %v", items, err)
	}
	slug = items[0].FactSlug

	wiki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/pages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"slug": slug, "title": "Private item"}},
				"total":   1,
			})
		case "/api/pages/" + slug:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"slug": slug, "title": "Private item", "body": "private transcript", "type": "reference",
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"total_pages": 1})
		}
	}))
	t.Cleanup(wiki.Close)

	vaultName = "My recordings"
	api := knowledge.NewKnowledgeAPI(
		[]knowledge.LayerConfig{{Type: knowledge.LayerProject, URL: wiki.URL}},
		knowledge.KnowledgeConfig{Enabled: true, Engine: "llm-wiki"}, s.logger)
	root := filepath.Dir(items[0].FactPath) + string(filepath.Separator)
	if err := api.ConnectVault(root, vaultName); err != nil {
		t.Fatalf("connect vault: %v", err)
	}
	s.deps.Knowledge = api
	sourceLayer = string(api.VaultSourceLayerForFile(items[0].FactPath))
	return s, slug, sourceLayer, vaultName
}

// hideInboxItemFromReadWrite makes the item private to the owner, so a
// read-writer who is not listed must not see it anywhere.
func hideInboxItemFromReadWrite(t *testing.T, s *Server) {
	t.Helper()
	rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"ana"},
	}, config.RoleOwner, "ana")
	if rec.Code != http.StatusOK {
		t.Fatalf("set item private = %d: %s", rec.Code, rec.Body.String())
	}
}

// listedFactSlugs decodes a {facts: [...]} knowledge response.
func listedFactSlugs(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("knowledge list = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct{ Facts []knowledge.Fact }
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	slugs := make([]string, len(resp.Facts))
	for i, f := range resp.Facts {
		slugs[i] = f.Slug
	}
	return slugs
}

// vaultFactSlugs decodes the bare fact array of the vault facts route.
func vaultFactSlugs(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("vault facts = %d: %s", rec.Code, rec.Body.String())
	}
	var facts []knowledge.Fact
	if err := json.Unmarshal(rec.Body.Bytes(), &facts); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	slugs := make([]string, len(facts))
	for i, f := range facts {
		slugs[i] = f.Slug
	}
	return slugs
}

// GET /api/knowledge/{layer} must drop a private inbox item's fact.
func TestInboxPrivacyKnowledgeLayerHidesPrivateItem(t *testing.T) {
	s, slug, _, _ := newInboxPrivacyKnowledgeServer(t)
	const path = "/api/knowledge/project"

	if got := listedFactSlugs(t, inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole")); !slices.Contains(got, slug) {
		t.Fatalf("facts before privacy = %v, want %q", got, slug)
	}
	hideInboxItemFromReadWrite(t, s)
	if got := listedFactSlugs(t, inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole")); slices.Contains(got, slug) {
		t.Fatalf("private item's fact still listed to an unlisted read-writer: %v", got)
	}
	if got := listedFactSlugs(t, inboxReq(s, http.MethodGet, path, nil, config.RoleOwner, "ana")); !slices.Contains(got, slug) {
		t.Fatalf("listed owner no longer sees the fact: %v", got)
	}
}

// GET /api/knowledge/{layer}/{slug} must not serve a private item's fact by
// guessing its slug.
func TestInboxPrivacyKnowledgeFactHidesPrivateItem(t *testing.T) {
	s, slug, sourceLayer, _ := newInboxPrivacyKnowledgeServer(t)
	path := "/api/knowledge/" + url.PathEscape(sourceLayer) + "/" + url.PathEscape(slug)

	if rec := inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole"); rec.Code != http.StatusOK {
		t.Fatalf("fact before privacy = %d: %s", rec.Code, rec.Body.String())
	}
	hideInboxItemFromReadWrite(t, s)
	if rec := inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole"); rec.Code != http.StatusNotFound {
		t.Fatalf("private item's fact = %d to an unlisted read-writer, want 404: %s", rec.Code, rec.Body.String())
	}
	if rec := inboxReq(s, http.MethodGet, path, nil, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("listed owner fact = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// GET /api/knowledge/entry/{id} must not serve a private item's entry by
// guessing its id.
func TestInboxPrivacyKnowledgeEntryHidesPrivateItem(t *testing.T) {
	s, slug, _, _ := newInboxPrivacyKnowledgeServer(t)
	path := "/api/knowledge/entry/" + url.PathEscape(slug)

	if rec := inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole"); rec.Code != http.StatusOK {
		t.Fatalf("entry before privacy = %d: %s", rec.Code, rec.Body.String())
	}
	hideInboxItemFromReadWrite(t, s)
	if rec := inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole"); rec.Code != http.StatusNotFound {
		t.Fatalf("private item's entry = %d to an unlisted read-writer, want 404: %s", rec.Code, rec.Body.String())
	}
	if rec := inboxReq(s, http.MethodGet, path, nil, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("listed owner entry = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// GET /api/knowledge/vaults/{name}/facts must drop a private item's fact.
func TestInboxPrivacyVaultFactsHidesPrivateItem(t *testing.T) {
	s, slug, _, vaultName := newInboxPrivacyKnowledgeServer(t)
	path := "/api/knowledge/vaults/" + url.PathEscape(vaultName) + "/facts"

	if got := vaultFactSlugs(t, inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole")); !slices.Contains(got, slug) {
		t.Fatalf("vault facts before privacy = %v, want %q", got, slug)
	}
	hideInboxItemFromReadWrite(t, s)
	if got := vaultFactSlugs(t, inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole")); slices.Contains(got, slug) {
		t.Fatalf("private item's fact still in vault facts for an unlisted read-writer: %v", got)
	}
	if got := vaultFactSlugs(t, inboxReq(s, http.MethodGet, path, nil, config.RoleOwner, "ana")); !slices.Contains(got, slug) {
		t.Fatalf("listed owner no longer sees the vault fact: %v", got)
	}
}
