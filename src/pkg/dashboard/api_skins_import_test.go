package dashboard

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// palettePNG encodes a small PNG with known colour blocks for the import
// route, so extraction runs end to end without fixtures.
func palettePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 16))
	colours := []color.RGBA{
		{R: 0x0b, G: 0x0a, B: 0x07, A: 0xff},
		{R: 0x0b, G: 0x0a, B: 0x07, A: 0xff},
		{R: 0xf4, G: 0xc7, B: 0x5f, A: 0xff},
		{R: 0xe8, G: 0xe2, B: 0xd4, A: 0xff},
	}
	for y := 0; y < 16; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, colours[x%len(colours)])
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encoding test PNG: %v", err)
	}
	return buf.Bytes()
}

// hugePNG encodes an image just over the pixel bound; uniform content keeps
// it small, so the refusal happens on dimensions, not on bytes.
func hugePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 4097, 2048))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encoding large test PNG: %v", err)
	}
	return buf.Bytes()
}

func paletteUploadRequest(t *testing.T, pngBytes []byte, contentType string) (*http.Request, *httptest.ResponseRecorder) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile(paletteFormName, "board.png")
	if err != nil {
		t.Fatalf("building multipart body: %v", err)
	}
	if _, err := part.Write(pngBytes); err != nil {
		t.Fatalf("writing multipart body: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("closing multipart body: %v", err)
	}
	mediaType := writer.FormDataContentType()
	if contentType != "" {
		mediaType = contentType
	}
	req := httptest.NewRequest(http.MethodPost, "/api/skins/palette", &body)
	req.Header.Set("Content-Type", mediaType)
	return req, httptest.NewRecorder()
}

// The palette route extracts a dominant palette, maps it onto skin tokens
// and returns a starter document that validates (#23058).
func TestSkinsImport_PaletteHappyPath(t *testing.T) {
	s := govServer(t)
	req, rec := paletteUploadRequest(t, palettePNG(t), "")
	markOwnerRequest(req)
	req.Header.Set("X-Hive-User", "alice")
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("palette import = %d: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		OK       bool              `json:"ok"`
		Palette  []string          `json:"palette"`
		Tokens   map[string]string `json:"tokens"`
		Dark     bool              `json:"dark"`
		Document *skin.Skin        `json:"document"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, rec.Body.String())
	}
	if !got.OK || len(got.Palette) < 3 {
		t.Fatalf("palette response = %s", rec.Body.String())
	}
	if got.Tokens["--surface-0"] == "" || got.Tokens["--text"] == "" || got.Tokens["--brand"] == "" {
		t.Fatalf("mapped tokens = %v", got.Tokens)
	}
	if !got.Dark {
		t.Fatal("a dark-heavy palette must read as dark mode")
	}
	if got.Document == nil {
		t.Fatal("no starter document in the response")
	}
	if err := skin.Validate(got.Document); err != nil {
		t.Fatalf("starter document does not validate: %v", err)
	}
	if got.Document.Spec.Theme.Tokens["--surface-0"] != got.Tokens["--surface-0"] {
		t.Fatalf("starter document tokens %v disagree with the mapped tokens %v", got.Document.Spec.Theme.Tokens, got.Tokens)
	}
}

// Only owners may import; everyone else gets the coded refusal.
func TestSkinsImport_PaletteOwnerOnly(t *testing.T) {
	s := govServer(t)
	req, rec := paletteUploadRequest(t, palettePNG(t), "")
	req.Header.Set("X-Hive-User", "bob")
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner palette import = %d, want 403", rec.Code)
	}
}

// Unsupported content, oversized bodies and oversized dimensions are all
// refused with their coded errors before any mapping happens.
func TestSkinsImport_PaletteRefusals(t *testing.T) {
	s := govServer(t)
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"unsupported type", func(t *testing.T) {
			req, rec := paletteUploadRequest(t, []byte("<svg xmlns='http://www.w3.org/2000/svg'></svg>"), "")
			markOwnerRequest(req)
			s.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("svg import = %d, want 415", rec.Code)
			}
		}},
		{"too many pixels", func(t *testing.T) {
			req, rec := paletteUploadRequest(t, hugePNG(t), "")
			markOwnerRequest(req)
			s.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("oversized image = %d, want 413", rec.Code)
			}
		}},
		{"corrupt image", func(t *testing.T) {
			req, rec := paletteUploadRequest(t, append(palettePNG(t), 0xde, 0xad), "")
			markOwnerRequest(req)
			s.mux.ServeHTTP(rec, req)
			// A trailing byte does not corrupt a PNG; truncation does.
			req2, rec2 := paletteUploadRequest(t, palettePNG(t)[:20], "")
			markOwnerRequest(req2)
			s.mux.ServeHTTP(rec2, req2)
			if rec.Code != http.StatusOK && rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("padded image = %d", rec.Code)
			}
			if rec2.Code != http.StatusUnprocessableEntity {
				t.Fatalf("truncated image = %d, want 422", rec2.Code)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}

// The DTCG route maps colour, type and spacing tokens and reports what it
// skipped (#23058).
func TestSkinsImport_DTCGHappyPath(t *testing.T) {
	s := govServer(t)
	body := `{
	  "color": {
	    "$type": "color",
	    "brand": { "$value": "#f4c75f" },
	    "text": { "$value": "#e8e2d4" }
	  },
	  "space": { "$type": "dimension", "3": { "$value": "6px" } },
	  "font": { "ui": { "$type": "fontFamily", "$value": "Inter" } },
	  "motion": { "duration": { "$value": "200ms" } }
	}`
	rec := skinOwnerJSONRequest(s, http.MethodPost, "/api/skins/dtcg", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("dtcg import = %d: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		OK      bool              `json:"ok"`
		Tokens  map[string]string `json:"tokens"`
		Fonts   map[string]string `json:"fonts"`
		Matched []string          `json:"matched"`
		Skipped []string          `json:"skipped"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, rec.Body.String())
	}
	if got.Tokens["--brand"] != "#f4c75f" || got.Tokens["--sp-3"] != "6px" {
		t.Fatalf("tokens = %v", got.Tokens)
	}
	if got.Fonts["ui"] != "Inter" {
		t.Fatalf("fonts = %v", got.Fonts)
	}
	if len(got.Matched) == 0 || len(got.Skipped) == 0 {
		t.Fatalf("matched = %v, skipped = %v; both halves must be reported", got.Matched, got.Skipped)
	}
}

func TestSkinsImport_DTCGRefusals(t *testing.T) {
	s := govServer(t)
	// Non-owner.
	rec := skinRequest(s, http.MethodPost, "/api/skins/dtcg", "bob", map[string]any{"color": map[string]any{"brand": map[string]any{"$value": "#fff"}}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner dtcg import = %d, want 403", rec.Code)
	}
	// Invalid JSON.
	rec = skinOwnerJSONRequest(s, http.MethodPost, "/api/skins/dtcg", "not json")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid JSON = %d, want 422", rec.Code)
	}
	// Nothing mappable: the refusal carries the skipped list.
	rec = skinOwnerJSONRequest(s, http.MethodPost, "/api/skins/dtcg", `{"motion":{"duration":{"$value":"200ms"}}}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unmappable tokens = %d, want 422: %s", rec.Code, rec.Body.String())
	}
	var refused struct {
		Skipped []string `json:"skipped"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil || len(refused.Skipped) == 0 {
		t.Fatalf("refusal body = %s, want the skipped list", rec.Body.String())
	}
}

// skinOwnerJSONRequest posts a raw JSON body as the owner.
func skinOwnerJSONRequest(s *Server, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	req.Header.Set("X-Hive-User", "alice")
	s.mux.ServeHTTP(rec, req)
	return rec
}
