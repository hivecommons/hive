package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"

	// Stdlib decoders for the formats the palette route accepts; registered
	// here so image.DecodeConfig and image.Decode can dispatch to them.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// Skin import routes (RFC #22969 S-56, issue #23058): palette extraction
// from an uploaded screenshot or mood board, and W3C Design Tokens (DTCG)
// import. Both are owner-only, size-bounded, pure Go with no external
// service, and fail closed: anything that cannot be decoded or mapped is
// refused with a coded message rather than half-applied. Both feed Skin
// Studio as starting points; the documents they return are validated again
// through POST /api/skins/preview before anything is saved.

const (
	skinCodeImportNoFile   = "SKIN-IMPORT-001"
	skinCodeImportType     = "SKIN-IMPORT-002"
	skinCodeImportTooLarge = "SKIN-IMPORT-003"
	skinCodeImportDecode   = "SKIN-IMPORT-004"
	skinCodeImportNoMap    = "SKIN-IMPORT-005"
)

const (
	// paletteFormName is the multipart field the image travels in.
	paletteFormName = "image"

	// maxPaletteUploadBytes bounds the multipart body of a palette import.
	// Screenshots and mood boards are well under this; larger files are
	// refused before any byte is decoded.
	maxPaletteUploadBytes = 8 << 20

	// maxPalettePixels bounds the decoded image a palette import will read,
	// so a small compressed file cannot expand into an unbounded decode.
	// A phone screenshot is around three megapixels.
	maxPalettePixels = 1 << 23

	// dtcgUploadOverheadBytes is the JSON framing allowed on top of the
	// tokens themselves.
	dtcgUploadOverheadBytes = 64 << 10
)

// supportedPaletteTypes are the stdlib-decodable image forms; the content
// is sniffed, never trusted from the file name or the part header.
var supportedPaletteTypes = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/gif":  true,
}

func (s *Server) handleSkinPaletteImport(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPaletteUploadBytes)
	part, err := paletteImagePart(r)
	if err != nil {
		jsonCodedError(w, http.StatusBadRequest, skinCodeImportNoFile, err.Error())
		return
	}
	defer part.Close()
	raw, err := io.ReadAll(io.LimitReader(part, maxPaletteUploadBytes+1))
	if err != nil || len(raw) > maxPaletteUploadBytes {
		jsonCodedError(w, http.StatusRequestEntityTooLarge, skinCodeImportTooLarge,
			"the image is larger than the palette import accepts")
		return
	}
	contentType := http.DetectContentType(raw)
	if !supportedPaletteTypes[contentType] {
		jsonCodedError(w, http.StatusUnsupportedMediaType, skinCodeImportType,
			"palette import reads PNG, JPEG and GIF images; "+contentType+" is not one of them")
		return
	}
	reader := bytes.NewReader(raw)
	cfg, _, err := image.DecodeConfig(reader)
	if err != nil {
		jsonCodedError(w, http.StatusUnprocessableEntity, skinCodeImportDecode,
			"the image could not be read: "+err.Error())
		return
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPalettePixels {
		jsonCodedError(w, http.StatusRequestEntityTooLarge, skinCodeImportTooLarge,
			"the image is too large to read colours from")
		return
	}
	if _, err := reader.Seek(0, io.SeekStart); err != nil {
		jsonCodedError(w, http.StatusInternalServerError, skinCodeImportDecode, "could not rewind the image")
		return
	}
	img, _, err := image.Decode(reader)
	if err != nil {
		jsonCodedError(w, http.StatusUnprocessableEntity, skinCodeImportDecode,
			"the image could not be decoded: "+err.Error())
		return
	}
	palette, err := skin.Palette(img)
	if err != nil {
		jsonCodedError(w, http.StatusUnprocessableEntity, skinCodeImportDecode, err.Error())
		return
	}
	tokens, dark, err := skin.PaletteTokens(palette)
	if err != nil {
		jsonCodedError(w, http.StatusUnprocessableEntity, skinCodeImportNoMap, err.Error())
		return
	}
	document, err := skin.PaletteDocument(palette, requestUser(r))
	if err != nil {
		jsonCodedError(w, http.StatusUnprocessableEntity, skinCodeImportNoMap, err.Error())
		return
	}
	s.auditFromRequest(r, "skin_palette_imported", auditDetail("colours", strconv.Itoa(len(palette))), "")
	jsonResponse(w, map[string]any{
		"ok":       true,
		"palette":  palette,
		"tokens":   tokens,
		"dark":     dark,
		"document": document,
	})
}

// paletteImagePart returns the multipart part carrying the image, refusing
// the request when the body is not a multipart upload with one.
func paletteImagePart(r *http.Request) (*multipart.Part, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, errors.New("expected a multipart upload with an \"image\" field")
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			return nil, errors.New("no image in the upload: send one multipart \"image\" field")
		}
		if part.FormName() == paletteFormName {
			return part, nil
		}
		part.Close()
	}
}

func (s *Server) handleSkinDTCGImport(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	limit := int64(skin.MaxDTCGBytes) + dtcgUploadOverheadBytes
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		jsonCodedError(w, http.StatusRequestEntityTooLarge, skinCodeImportTooLarge,
			"the tokens file is larger than the import accepts")
		return
	}
	imported, err := skin.ImportDTCG(raw)
	if err != nil {
		jsonCodedError(w, http.StatusUnprocessableEntity, skinCodeImportDecode, err.Error())
		return
	}
	if len(imported.Tokens) == 0 && len(imported.Fonts) == 0 {
		// Refuse with the skipped list in the body, so the Studio can show
		// which source tokens were tried rather than a bare refusal.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      false,
			"error":   "no token in the file maps onto a skin token",
			"code":    skinCodeImportNoMap,
			"skipped": imported.Skipped,
		})
		return
	}
	s.auditFromRequest(r, "skin_dtcg_imported", auditDetail("matched", strconv.Itoa(len(imported.Matched))), "")
	jsonResponse(w, map[string]any{
		"ok":      true,
		"tokens":  imported.Tokens,
		"fonts":   imported.Fonts,
		"matched": imported.Matched,
		"skipped": imported.Skipped,
	})
}
