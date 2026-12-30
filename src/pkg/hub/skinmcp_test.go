package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/spoke"
)

// skinMCPTestHub returns a hub whose mux carries the skins MCP beside stub
// marketplace catalogue routes shaped like skinmarket.go's answers, so the
// MCP tests do not depend on the marketplace handlers themselves.
func skinMCPTestHub(t *testing.T) *HubServer {
	t.Helper()
	s := newHandlerHub()
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /api/marketplace/skins", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"skins": []map[string]any{{
				"id": "clubanderson/honey-amp", "version": "1.0.0", "owner": "clubanderson",
				"slug": "honey-amp", "digest": "sha256:aa", "tier": "community",
				"channels": []string{"edge"}, "rating": 4.5,
			}},
			"page": 0, "pages": 1, "total": 1,
			"sort": q.Get("sort"), "q": q.Get("q"), "page_param": q.Get("page"),
		})
	})
	s.mux.HandleFunc("GET /api/marketplace/skins/{owner}/{slug}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"versions": []map[string]any{{
				"id": r.PathValue("owner") + "/" + r.PathValue("slug"), "version": "1.0.0",
				"digest": "sha256:aa", "channels": []string{"edge", "candidate"}, "signature": "sig",
			}},
			"rating": 4.5, "tier": "community",
		})
	})
	s.mux.HandleFunc("GET /api/marketplace/skins/{owner}/{slug}/reviews", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"reviews": []map[string]any{{"stars": 5, "review": "lovely", "at": "2026-12-11T00:00:00Z"}},
		})
	})
	s.mux.HandleFunc("GET /api/marketplace/skins/{owner}/{slug}/{version}/bundle", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(spoke.SkinSigHeader, "sig")
		w.Header().Set(spoke.SkinDigestHeader, "sha256:bb")
		w.Header().Set(spoke.SkinChannelHeader, "edge")
		w.Header().Set(spoke.SkinTierHeader, "community")
		_, _ = w.Write([]byte(`{"apiVersion":"skins.hivecommons.dev/v1","kind":"Skin","metadata":{"id":"` + r.PathValue("owner") + `/` + r.PathValue("slug") + `","version":"` + r.PathValue("version") + `"}}`))
	})
	s.registerSkinMCPRoutes()
	return s
}

func skinMCPDo(t *testing.T, s *HubServer, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, skinMCPPath, nil)
	} else {
		req = httptest.NewRequest(method, skinMCPPath, strings.NewReader(body))
	}
	s.mux.ServeHTTP(rec, req)
	return rec
}

func skinMCPPost(t *testing.T, s *HubServer, body string) *httptest.ResponseRecorder {
	t.Helper()
	return skinMCPDo(t, s, http.MethodPost, body)
}

// skinMCPResult decodes a successful tools/call answer's data envelope.
func skinMCPResult(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var resp struct {
		Result *struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %s: %v", rec.Body.String(), err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	if resp.Result == nil || len(resp.Result.Content) != 1 {
		t.Fatalf("result = %#v", resp.Result)
	}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(resp.Result.Content[0].Text), &envelope); err != nil {
		t.Fatalf("decode content %s: %v", resp.Result.Content[0].Text, err)
	}
	return envelope.Data
}

// skinMCPError decodes a JSON-RPC error answer.
func skinMCPError(t *testing.T, rec *httptest.ResponseRecorder) (int, string) {
	t.Helper()
	var resp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Error == nil {
		t.Fatalf("expected an error, got %s", rec.Body.String())
	}
	return resp.Error.Code, resp.Error.Message
}

func TestSkinMCPProtocol(t *testing.T) {
	s := skinMCPTestHub(t)

	// GET is refused with 405 and Allow, as the admin MCP does.
	rec := skinMCPDo(t, s, http.MethodGet, "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET = %d, Allow = %q", rec.Code, rec.Header().Get("Allow"))
	}

	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("initialize = %d", rec.Code)
	}
	var init struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &init); err != nil {
		t.Fatal(err)
	}
	if init.Result.ProtocolVersion != skinMCPProtocolVersion || init.Result.ServerInfo.Name != skinMCPServerName {
		t.Fatalf("initialize = %s", rec.Body.String())
	}

	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if !strings.Contains(rec.Body.String(), `"result":{}`) {
		t.Fatalf("ping = %s", rec.Body.String())
	}

	// Notifications are acknowledged, never an error.
	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"result":{}`) {
		t.Fatalf("notification = %d %s", rec.Code, rec.Body.String())
	}

	// Unknown methods are method-not-found; unknown tools are invalid params.
	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":3,"method":"no/such"}`)
	if code, _ := skinMCPError(t, rec); code != -32601 {
		t.Fatalf("unknown method code = %d", code)
	}
	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"write_preview","arguments":{}}}`)
	if code, _ := skinMCPError(t, rec); code != -32602 {
		t.Fatalf("write_preview code = %d", code)
	}
}

func TestSkinMCPToolsListReadOnly(t *testing.T) {
	s := skinMCPTestHub(t)
	rec := skinMCPPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var resp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{skinMCPToolCatalogue: false, skinMCPToolDetail: false, skinMCPToolReviews: false, skinMCPToolGet: false}
	for _, tool := range resp.Result.Tools {
		name, _ := tool["name"].(string)
		if _, ok := want[name]; !ok {
			t.Errorf("unexpected tool %q", name)
			continue
		}
		want[name] = true
		annotations, _ := tool["annotations"].(map[string]any)
		if annotations["readOnlyHint"] != true {
			t.Errorf("%s annotations = %#v, want read-only", name, annotations)
		}
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("tool %q missing from tools/list", name)
		}
	}
	if len(resp.Result.Tools) != len(want) {
		t.Fatalf("tools/list holds %d tools, want exactly the %d read-only skins tools", len(resp.Result.Tools), len(want))
	}
}

func TestSkinMCPCatalogue(t *testing.T) {
	s := skinMCPTestHub(t)
	rec := skinMCPPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"skins_catalogue","arguments":{"sort":"trending","q":"honey","page":2}}}`)
	data := skinMCPResult(t, rec)
	if data["sort"] != "trending" || data["q"] != "honey" || data["page_param"] != "2" {
		t.Fatalf("filters not forwarded: %#v", data)
	}
	rows, _ := data["skins"].([]any)
	if len(rows) != 1 {
		t.Fatalf("skins = %#v", data["skins"])
	}
	if data["untrusted_content"] != true {
		t.Fatalf("catalogue is not marked untrusted: %#v", data)
	}

	// A bad sort is refused before the catalogue is read.
	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"skins_catalogue","arguments":{"sort":"best"}}}`)
	if _, msg := skinMCPError(t, rec); !strings.Contains(msg, "unknown sort") {
		t.Fatalf("bad sort message = %q", msg)
	}
	// A bad page is refused too.
	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"skins_catalogue","arguments":{"page":0}}}`)
	if _, msg := skinMCPError(t, rec); !strings.Contains(msg, "page") {
		t.Fatalf("bad page message = %q", msg)
	}
}

func TestSkinMCPDetailAndReviews(t *testing.T) {
	s := skinMCPTestHub(t)

	rec := skinMCPPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"skins_detail","arguments":{"owner":"clubanderson","slug":"honey-amp"}}}`)
	data := skinMCPResult(t, rec)
	versions, _ := data["versions"].([]any)
	if len(versions) != 1 {
		t.Fatalf("versions = %#v", data)
	}
	version, _ := versions[0].(map[string]any)
	if version["id"] != "clubanderson/honey-amp" || version["signature"] != "sig" {
		t.Fatalf("version = %#v", version)
	}
	channels, _ := version["channels"].([]any)
	if len(channels) != 2 {
		t.Fatalf("channels = %#v", channels)
	}

	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"skins_reviews","arguments":{"owner":"clubanderson","slug":"honey-amp"}}}`)
	data = skinMCPResult(t, rec)
	reviews, _ := data["reviews"].([]any)
	if len(reviews) != 1 {
		t.Fatalf("reviews = %#v", data)
	}

	// Bad owner and slug shapes are refused before any catalogue read.
	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"skins_detail","arguments":{"owner":"Not-A-Login","slug":"honey-amp"}}}`)
	if _, msg := skinMCPError(t, rec); !strings.Contains(msg, "lowercase") {
		t.Fatalf("bad owner message = %q", msg)
	}
	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"skins_reviews","arguments":{"slug":"honey-amp"}}}`)
	if _, msg := skinMCPError(t, rec); !strings.Contains(msg, "owner and slug are required") {
		t.Fatalf("missing owner message = %q", msg)
	}
}

func TestSkinMCPBundle(t *testing.T) {
	s := skinMCPTestHub(t)
	rec := skinMCPPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"skins_get","arguments":{"owner":"clubanderson","slug":"honey-amp","version":"1.0.0"}}}`)
	data := skinMCPResult(t, rec)
	if data["digest"] != "sha256:bb" || data["signature"] != "sig" || data["channel"] != "edge" || data["tier"] != "community" {
		t.Fatalf("headers not surfaced: %#v", data)
	}
	document, _ := data["document"].(map[string]any)
	if document == nil || document["kind"] != "Skin" {
		t.Fatalf("document = %#v", data["document"])
	}
	if data["untrusted_content"] != true {
		t.Fatalf("bundle is not marked untrusted: %#v", data)
	}

	// A missing version is refused.
	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"skins_get","arguments":{"owner":"clubanderson","slug":"honey-amp"}}}`)
	if _, msg := skinMCPError(t, rec); !strings.Contains(msg, "version is required") {
		t.Fatalf("missing version message = %q", msg)
	}
}

// A bundle over the MCP text cap is refused with the direct URL, never
// truncated: a cut document cannot be verified or installed.
func TestSkinMCPBundleOverTextCap(t *testing.T) {
	s := newHandlerHub()
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /api/marketplace/skins/{owner}/{slug}/{version}/bundle", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"pad":"` + strings.Repeat("x", 300*1024) + `"}`))
	})
	s.registerSkinMCPRoutes()

	rec := skinMCPPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"skins_get","arguments":{"owner":"clubanderson","slug":"honey-amp","version":"1.0.0"}}}`)
	if _, msg := skinMCPError(t, rec); !strings.Contains(msg, "text cap") || !strings.Contains(msg, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/bundle") {
		t.Fatalf("oversized bundle message = %q", msg)
	}
}

// With the marketplace routes merged (#23084), the MCP serves the real
// catalogue end to end: a published skin lists, details and round-trips
// through its signed bundle.
func TestSkinMCPServesTheMarketplaceCatalogue(t *testing.T) {
	s := skinTestHub(t)
	st := s.skinMarketplace()
	entry, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", time.Now().UTC(), "")
	if err != nil {
		t.Fatal(err)
	}
	s.mux = http.NewServeMux()
	s.registerSkinMarketplaceRoutes()
	s.registerSkinMCPRoutes()

	rec := skinMCPPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"skins_catalogue","arguments":{"q":"honey"}}}`)
	data := skinMCPResult(t, rec)
	rows, _ := data["skins"].([]any)
	if len(rows) != 1 {
		t.Fatalf("skins = %#v", data)
	}
	row, _ := rows[0].(map[string]any)
	if row["id"] != "clubanderson/honey-amp" || row["tier"] != skinTierCommunity {
		t.Fatalf("row = %#v", row)
	}
	if data["untrusted_content"] != true {
		t.Fatalf("catalogue is not marked untrusted: %#v", data)
	}

	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"skins_get","arguments":{"owner":"clubanderson","slug":"honey-amp","version":"1.0.0"}}}`)
	data = skinMCPResult(t, rec)
	if data["digest"] != entry.Digest || data["channel"] != skinChannelEdge || data["tier"] != skinTierCommunity {
		t.Fatalf("bundle = %#v", data)
	}
	if data["signature"] == "" {
		t.Fatalf("bundle carries no signature: %#v", data)
	}
	document, _ := data["document"].(map[string]any)
	if document == nil || document["kind"] != "Skin" {
		t.Fatalf("document = %#v", data["document"])
	}

	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"skins_detail","arguments":{"owner":"clubanderson","slug":"honey-amp"}}}`)
	data = skinMCPResult(t, rec)
	versions, _ := data["versions"].([]any)
	if len(versions) != 1 {
		t.Fatalf("versions = %#v", data)
	}
	version, _ := versions[0].(map[string]any)
	if version["digest"] != entry.Digest {
		t.Fatalf("version = %#v", version)
	}

	// Reviews start empty but answer through the MCP.
	rec = skinMCPPost(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"skins_reviews","arguments":{"owner":"clubanderson","slug":"honey-amp"}}}`)
	data = skinMCPResult(t, rec)
	if reviews, _ := data["reviews"].([]any); reviews == nil {
		t.Fatalf("reviews = %#v", data)
	}
}
