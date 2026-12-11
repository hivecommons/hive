package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// skin_library.go — the spoke's local skin library (RFC #22969 S-07,
// ADR-0102): skin documents the owner imports, stored immutable per version
// under <state dir>/skins/<owner>/<slug>/<version>.hiveskin.json with an
// index.json that is rebuilt from the directory, mirroring the /data stores
// of factcheck and review-feedback. Import and delete are owner-only and
// audited exactly like the owner-only config APIs.

const (
	// skinLibraryDirEnv overrides the library directory (test seam).
	skinLibraryDirEnv = "HIVE_SKINS_DIR"
	// skinLibraryDefaultDir sits on the /data volume so imported skins
	// survive pod rolls.
	skinLibraryDefaultDir = "/data/skins"
	// skinIndexFile lists the library contents next to the skin documents.
	skinIndexFile = "index.json"
	// skinFileSuffix terminates every stored skin document name.
	skinFileSuffix = ".hiveskin.json"

	skinLibraryDirPerm  = 0o755
	skinLibraryFilePerm = 0o644
)

// skinLibraryDir is the library state directory.
func skinLibraryDir() string {
	if d := strings.TrimSpace(os.Getenv(skinLibraryDirEnv)); d != "" {
		return d
	}
	return skinLibraryDefaultDir
}

// Errors the handlers map onto HTTP statuses.
var (
	// errSkinVersionConflict refuses a different skin under an id and
	// version that are already stored (versions are immutable).
	errSkinVersionConflict = errors.New("skin version already imported with different contents")
	// errSkinNotFound names a ref the library does not hold.
	errSkinNotFound = errors.New("skin not found in the library")
)

// skinRefSegmentPattern bounds every path segment the library writes, so a
// crafted metadata.id or version can never escape its directory. A validated
// semver may carry prerelease dashes and build-metadata pluses.
var skinRefSegmentPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]{0,62}$`)

// skinLibraryEntry is one row of the library index.
type skinLibraryEntry struct {
	ID         string    `json:"id"`
	Version    string    `json:"version"`
	Digest     string    `json:"digest"`
	Name       string    `json:"name,omitempty"`
	ImportedAt time.Time `json:"imported_at"`
	ImportedBy string    `json:"imported_by,omitempty"`
}

// skinLibrary reads and writes the on-disk skin library rooted at dir. It
// holds no state between calls, so a request always sees the current
// directory (and tests can point HIVE_SKINS_DIR anywhere).
type skinLibrary struct {
	dir string
}

func openSkinLibrary(dir string) *skinLibrary {
	return &skinLibrary{dir: dir}
}

// skinPath is the immutable document path of one id and version.
func (l *skinLibrary) skinPath(owner, slug, version string) (string, error) {
	for _, seg := range []string{owner, slug, version} {
		if !skinRefSegmentPattern.MatchString(seg) {
			return "", fmt.Errorf("invalid skin path segment %q", seg)
		}
	}
	return filepath.Join(l.dir, owner, slug, version+skinFileSuffix), nil
}

// List returns every library entry sorted by id then version and refreshes
// index.json from the directory. A hive that never imported a skin (no
// library directory yet) lists empty; an unreadable or partially written
// skin document is skipped, not fatal — the index is a cache of the
// directory, and the directory is the truth.
func (l *skinLibrary) List() ([]skinLibraryEntry, error) {
	entries, err := l.scan()
	if err != nil {
		return nil, err
	}
	l.writeIndex(entries)
	return entries, nil
}

// writeIndex refreshes index.json best-effort and only when it changed: a
// read-only state directory must not break reads, and an unchanged catalogue
// must not turn every GET /api/skins into a write.
func (l *skinLibrary) writeIndex(entries []skinLibraryEntry) {
	b, err := json.MarshalIndent(map[string]any{"skins": entries}, "", "  ")
	if err != nil {
		return
	}
	b = append(b, '\n')
	path := filepath.Join(l.dir, skinIndexFile)
	if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, b) {
		return
	}
	_ = atomicfile.WriteFile(path, b, skinLibraryFilePerm)
}

// scan walks the library directory and returns the valid entries, keeping
// the import metadata (who, when) the previous index recorded.
func (l *skinLibrary) scan() ([]skinLibraryEntry, error) {
	previous := l.readIndex()
	var out []skinLibraryEntry
	err := filepath.WalkDir(l.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, skinFileSuffix) {
			return nil
		}
		_, meta, err := readSkinFile(path)
		if err != nil {
			// A document that no longer validates (an upgrade tightened a
			// rule) stays on disk but leaves the catalogue until it is
			// re-imported under a new version.
			return nil
		}
		if prev, ok := previous[meta.ID+"@"+meta.Version]; ok {
			meta.ImportedBy = prev.ImportedBy
			meta.ImportedAt = prev.ImportedAt
		}
		out = append(out, meta)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b skinLibraryEntry) int {
		if c := strings.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return strings.Compare(a.Version, b.Version)
	})
	return out, nil
}

// readIndex loads the recorded entries keyed by id@version, if any.
func (l *skinLibrary) readIndex() map[string]skinLibraryEntry {
	out := map[string]skinLibraryEntry{}
	b, err := os.ReadFile(filepath.Join(l.dir, skinIndexFile))
	if err != nil {
		return out
	}
	var index struct {
		Skins []skinLibraryEntry `json:"skins"`
	}
	if err := json.Unmarshal(b, &index); err != nil {
		return out
	}
	for _, e := range index.Skins {
		out[e.ID+"@"+e.Version] = e
	}
	return out
}

// readSkinFile loads and validates one stored document and derives its index
// entry.
func readSkinFile(path string) (skin.Skin, skinLibraryEntry, error) {
	var sk skin.Skin
	b, err := os.ReadFile(path)
	if err != nil {
		return sk, skinLibraryEntry{}, err
	}
	if err := json.Unmarshal(b, &sk); err != nil {
		return sk, skinLibraryEntry{}, err
	}
	if err := skin.Validate(&sk); err != nil {
		return sk, skinLibraryEntry{}, err
	}
	digest, err := skin.Digest(&sk)
	if err != nil {
		return sk, skinLibraryEntry{}, err
	}
	if sk.Digest == "" {
		sk.Digest = digest
	}
	entry := skinLibraryEntry{
		ID:      sk.Metadata.ID,
		Version: sk.Metadata.Version,
		Digest:  digest,
		Name:    sk.Metadata.Name,
	}
	if info, err := os.Stat(path); err == nil {
		entry.ImportedAt = info.ModTime().UTC()
	}
	return sk, entry, nil
}

// Get resolves ref ("owner/slug" or "owner/slug@version") against the
// library. Without a version pin the highest stored version wins.
func (l *skinLibrary) Get(ref string) (skin.Skin, bool, error) {
	id, version, _ := strings.Cut(strings.TrimSpace(ref), "@")
	owner, slug, hasOwner := strings.Cut(id, "/")
	if !hasOwner {
		return skin.Skin{}, false, nil
	}
	if version != "" {
		path, err := l.skinPath(owner, slug, version)
		if err != nil {
			return skin.Skin{}, false, nil
		}
		sk, _, err := readSkinFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return skin.Skin{}, false, nil
		}
		if err != nil {
			return skin.Skin{}, false, err
		}
		if sk.Metadata.ID != id {
			return skin.Skin{}, false, nil
		}
		return sk, true, nil
	}
	entries, err := l.scan()
	if err != nil {
		return skin.Skin{}, false, err
	}
	best := ""
	for _, e := range entries {
		if e.ID == id && (best == "" || versionLess(best, e.Version)) {
			best = e.Version
		}
	}
	if best == "" {
		return skin.Skin{}, false, nil
	}
	return l.Get(id + "@" + best)
}

// versionLess compares two semver strings by major.minor.patch; a
// non-semver value sorts lowest. Stored versions are validated semver, so
// this only orders what Validate already admitted.
func versionLess(a, b string) bool {
	pa := strings.SplitN(a, ".", 3)
	pb := strings.SplitN(b, ".", 3)
	for i := 0; i < 3; i++ {
		var na, nb int
		if i < len(pa) {
			fmt.Sscanf(pa[i], "%d", &na)
		}
		if i < len(pb) {
			fmt.Sscanf(pb[i], "%d", &nb)
		}
		if na != nb {
			return na < nb
		}
	}
	return false
}

// Import validates and stores sk under its id and version. A stored id and
// version is immutable: the same digest is an idempotent no-op (existed
// true), a different digest is errSkinVersionConflict.
func (l *skinLibrary) Import(sk skin.Skin, importedBy string) (skinLibraryEntry, bool, error) {
	if err := skin.Validate(&sk); err != nil {
		return skinLibraryEntry{}, false, err
	}
	owner, _, _ := strings.Cut(sk.Metadata.ID, "/")
	if config.IsDashboardSkinReservedOwner(owner) {
		return skinLibraryEntry{}, false, fmt.Errorf("skin id %q uses the reserved owner %q", sk.Metadata.ID, owner)
	}
	digest, err := skin.Digest(&sk)
	if err != nil {
		return skinLibraryEntry{}, false, err
	}
	if sk.Digest == "" {
		sk.Digest = digest
	}
	entry := skinLibraryEntry{
		ID:         sk.Metadata.ID,
		Version:    sk.Metadata.Version,
		Digest:     digest,
		Name:       sk.Metadata.Name,
		ImportedAt: time.Now().UTC(),
		ImportedBy: importedBy,
	}
	owner, slug, _ := strings.Cut(sk.Metadata.ID, "/")
	path, err := l.skinPath(owner, slug, sk.Metadata.Version)
	if err != nil {
		return skinLibraryEntry{}, false, err
	}
	if existing, _, err := readSkinFile(path); err == nil {
		existingDigest, derr := skin.Digest(&existing)
		if derr == nil && existingDigest == digest {
			return entry, true, nil
		}
		return skinLibraryEntry{}, false, errSkinVersionConflict
	} else if !errors.Is(err, fs.ErrNotExist) {
		return skinLibraryEntry{}, false, err
	}
	b, err := skin.Canonical(&sk)
	if err != nil {
		return skinLibraryEntry{}, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), skinLibraryDirPerm); err != nil {
		return skinLibraryEntry{}, false, err
	}
	if err := atomicfile.WriteFile(path, b, skinLibraryFilePerm); err != nil {
		return skinLibraryEntry{}, false, err
	}
	if _, err := l.List(); err != nil {
		return skinLibraryEntry{}, false, err
	}
	return entry, false, nil
}

// Delete removes one id and version from the library.
func (l *skinLibrary) Delete(ref string) error {
	id, version, hasVersion := strings.Cut(strings.TrimSpace(ref), "@")
	if !hasVersion || version == "" {
		return fmt.Errorf("delete needs a pinned version: owner/slug@version")
	}
	owner, slug, hasOwner := strings.Cut(id, "/")
	if !hasOwner {
		return fmt.Errorf("delete needs a skin id: owner/slug@version")
	}
	path, err := l.skinPath(owner, slug, version)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errSkinNotFound
		}
		return err
	}
	if _, err := l.List(); err != nil {
		return err
	}
	return nil
}

// skins is the library for this request, rooted at the configured directory.
func (s *Server) skins() *skinLibrary {
	return openSkinLibrary(skinLibraryDir())
}

// handleSkinsImport is the owner-only, audited library import
// (POST /api/skins/import). The body is one skin document (JSON); the wire
// format is the canonical JSON the library stores.
func (s *Server) handleSkinsImport(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var sk skin.Skin
	if err := decodeBody(r, &sk); err != nil {
		jsonError(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	entry, existed, err := s.skins().Import(sk, requestUser(r))
	if err != nil {
		var verr *skin.ValidationError
		if errors.As(err, &verr) {
			writeSkinValidationProblems(w, verr)
			return
		}
		if errors.Is(err, errSkinVersionConflict) {
			jsonError(w, err.Error(), http.StatusConflict)
			return
		}
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.auditFromRequest(r, "skin_import", auditDetail("skin", entry.ID+"@"+entry.Version, "digest", entry.Digest, "existed", strconv.FormatBool(existed)), "")
	if existed {
		w.WriteHeader(http.StatusOK)
	} else {
		w.WriteHeader(http.StatusCreated)
	}
	jsonResponse(w, map[string]any{
		"ok":     true,
		"skin":   entry.ID + "@" + entry.Version,
		"digest": entry.Digest,
	})
}

// writeSkinValidationProblems serves a skin ValidationError as coded,
// plain-language problems so the importer can show exactly what to fix.
func writeSkinValidationProblems(w http.ResponseWriter, verr *skin.ValidationError) {
	problems := make([]map[string]string, 0, len(verr.Problems))
	for _, p := range verr.Problems {
		problems = append(problems, map[string]string{
			"code": p.Code, "field": p.Field, "message": p.Message, "fix": p.Fix,
		})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":       false,
		"error":    verr.Error(),
		"problems": problems,
	})
}

// handleSkinDelete is the owner-only, audited library delete
// (DELETE /api/skins/{owner}/{slug}/{version}).
func (s *Server) handleSkinDelete(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	ref := skinRefFromPath(r.PathValue("owner"), r.PathValue("slug"), r.PathValue("version"))
	if err := s.skins().Delete(ref); err != nil {
		if errors.Is(err, errSkinNotFound) {
			jsonError(w, err.Error(), http.StatusNotFound)
			return
		}
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.auditFromRequest(r, "skin_delete", auditDetail("skin", ref), "")
	jsonResponse(w, map[string]any{"ok": true, "deleted": ref})
}

// handleSkinManifest serves a library skin's manifest (metadata + digest,
// never the spec) at GET /api/skins/{owner}/{slug}/{version}. Public like the
// catalogue: it carries presentation metadata, never data or permissions.
func (s *Server) handleSkinManifest(w http.ResponseWriter, r *http.Request) {
	ref := skinRefFromPath(r.PathValue("owner"), r.PathValue("slug"), r.PathValue("version"))
	sk, ok, err := s.skins().Get(ref)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		jsonError(w, "unknown skin "+ref, http.StatusNotFound)
		return
	}
	jsonResponse(w, map[string]any{
		"id":          sk.Metadata.ID,
		"version":     sk.Metadata.Version,
		"name":        sk.Metadata.Name,
		"description": sk.Metadata.Description,
		"author":      sk.Metadata.Author,
		"license":     sk.Metadata.License,
		"tags":        sk.Metadata.Tags,
		"surfaces":    sk.Metadata.Surfaces,
		"remix_of":    sk.Metadata.RemixOf,
		"digest":      sk.Digest,
		"source":      "installed",
	})
}

func skinRefFromPath(owner, slug, version string) string {
	return owner + "/" + slug + "@" + version
}
