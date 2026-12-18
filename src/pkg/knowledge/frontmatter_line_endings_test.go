package knowledge

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// lfFactFile is a fact file as hive writes it: LF line endings, no byte order
// mark. The tests below save the same text the way Windows editors do (CRLF
// line endings, a leading UTF-8 byte order mark) and expect the same fact:
// read otherwise, the frontmatter goes unseen and the fact loads as an
// approved pattern with the whole file as its body.
const lfFactFile = "---\n" +
	"title: Roadmap\n" +
	"type: vision\n" +
	"state: draft\n" +
	"tags: [strategy, internal]\n" +
	"related: [pricing-notes]\n" +
	"confidence: 0.7\n" +
	"---\n" +
	"\n" +
	"First line of the body.\n" +
	"Second line with an #inline tag and a [[linked-page]].\n"

// testBOM is the UTF-8 byte order mark, spelled as bytes.
const testBOM = "\xef\xbb\xbf"

func withCRLF(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

// windowsVariants returns the LF text as a Windows editor may save it.
func windowsVariants(lf string) []struct{ name, content string } {
	return []struct{ name, content string }{
		{"CRLF", withCRLF(lf)},
		{"byte order mark", testBOM + lf},
		{"byte order mark and CRLF", testBOM + withCRLF(lf)},
	}
}

func TestFactFileParsesTheSameWithCRLFOrByteOrderMark(t *testing.T) {
	want := parseObsidianFileDetailed(lfFactFile, "fallback")
	if want.title != "Roadmap" || want.factType != FactVision || want.state != StateDraft || want.confidence != 0.7 {
		t.Fatalf("LF file: title %q type %q state %q confidence %v", want.title, want.factType, want.state, want.confidence)
	}
	if want.body != "First line of the body.\nSecond line with an #inline tag and a [[linked-page]]." {
		t.Fatalf("LF file: body = %q", want.body)
	}
	for _, v := range windowsVariants(lfFactFile) {
		t.Run(v.name, func(t *testing.T) {
			got := parseObsidianFileDetailed(v.content, "fallback")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("parsed differently from the LF file:\n got title %q type %q state %q body %q\nwant title %q type %q state %q body %q",
					got.title, got.factType, got.state, got.body, want.title, want.factType, want.state, want.body)
			}
		})
	}
}

// A draft vision fact saved with CRLF or a byte order mark must be as private
// as its LF twin: read without its frontmatter it would be an approved
// pattern, which the public knowledge endpoint serves.
func TestFileStoreServesCRLFAndByteOrderMarkFactsLikeTheirLFTwin(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"lf.md":       lfFactFile,
		"crlf.md":     withCRLF(lfFactFile),
		"bom.md":      testBOM + lfFactFile,
		"bom-crlf.md": testBOM + withCRLF(lfFactFile),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store, err := NewFileStore(dir, "vault", fileStoreTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	want, err := store.ReadPage("lf")
	if err != nil {
		t.Fatal(err)
	}
	if want.Type != FactVision || want.State != StateDraft {
		t.Fatalf("LF fact: type %q state %q", want.Type, want.State)
	}
	for _, slug := range []string{"crlf", "bom", "bom-crlf"} {
		got, err := store.ReadPage(slug)
		if err != nil {
			t.Fatal(err)
		}
		if got.Type != want.Type || got.State != want.State || got.Title != want.Title {
			t.Errorf("%s: type %q state %q title %q, want %q / %q / %q", slug, got.Type, got.State, got.Title, want.Type, want.State, want.Title)
		}
		if got.Body != want.Body || got.BodySize != want.BodySize {
			t.Errorf("%s: body %q (%d bytes), want %q (%d bytes)", slug, got.Body, got.BodySize, want.Body, want.BodySize)
		}
	}
	// All four are drafts, so none may pass an approved-only filter.
	if kept := FilterByLifecycle(store.ListPages(""), nil); len(kept) != 0 {
		t.Errorf("draft facts passed the approved-only filter: %v", factSlugs(kept))
	}
}

func factSlugs(facts []Fact) []string {
	var out []string
	for _, f := range facts {
		out = append(out, f.Slug)
	}
	return out
}

// frontmatterFenceLines counts the "---" lines of a file: two for one block.
func frontmatterFenceLines(content string) int {
	n := 0
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == "---" {
			n++
		}
	}
	return n
}

// A state change on a CRLF or byte-order-mark file must update its own
// frontmatter block, not write a second one above the real frontmatter (which
// is what made the real block unreadable afterwards).
func TestLifecycleWriteUpdatesFrontmatterOfCRLFFile(t *testing.T) {
	const lf = "---\ntitle: Windows note\ntype: decision\nstate: draft\n---\n\nBody line one.\nBody line two.\n"
	for _, v := range windowsVariants(lf) {
		t.Run(v.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "windows-note.md")
			if err := os.WriteFile(path, []byte(v.content), 0o644); err != nil {
				t.Fatal(err)
			}
			store, err := NewFileStore(dir, "vault", fileStoreTestLogger())
			if err != nil {
				t.Fatal(err)
			}
			if err := store.SetLifecycleState("windows-note", StateDeprecated); err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			written := string(data)
			if n := frontmatterFenceLines(written); n != 2 {
				t.Errorf("file has %d frontmatter fence lines, want 2 (one block):\n%q", n, written)
			}
			if strings.Count(written, "state:") != 1 || !strings.Contains(written, "state: deprecated") {
				t.Errorf("state not updated in place:\n%q", written)
			}
			for _, kept := range []string{"title: Windows note", "type: decision", "Body line one.", "Body line two."} {
				if strings.Count(written, kept) != 1 {
					t.Errorf("file should hold %q exactly once:\n%q", kept, written)
				}
			}
			// The write saves the file the way hive writes facts: LF line
			// endings and no byte order mark.
			if want := strings.Replace(lf, "state: draft", "state: deprecated", 1); written != want {
				t.Errorf("file = %q\nwant   %q", written, want)
			}

			f, err := store.ReadPage("windows-note")
			if err != nil {
				t.Fatal(err)
			}
			if f.State != StateDeprecated || f.Type != FactDecision || f.Title != "Windows note" || f.Body != "Body line one.\nBody line two." {
				t.Errorf("after the write: state %q type %q title %q body %q", f.State, f.Type, f.Title, f.Body)
			}
		})
	}
}

// upsertFrontmatter is the one writer behind every lifecycle change. Whatever
// it is asked to set, a CRLF or byte-order-mark file must come out exactly as
// its LF twin does.
func TestUpsertFrontmatterTreatsCRLFAndByteOrderMarkLikeLF(t *testing.T) {
	const withBlock = "---\ntitle: Note\nstate: draft\nsuperseded_by: other\n---\n\nBody one.\nBody two.\n"
	const plain = "# Plain note\n\nNo frontmatter here.\n"
	changes := []map[string]string{
		{"state": "deprecated", "superseded_by": ""},
		{"state": "superseded", "superseded_by": "newer"},
		{"supersedes": "older"},
	}
	for _, src := range []struct{ name, lf string }{
		{"with frontmatter", withBlock},
		{"no frontmatter", plain},
	} {
		for _, v := range windowsVariants(src.lf) {
			for _, kv := range changes {
				got, want := upsertFrontmatter(v.content, kv), upsertFrontmatter(src.lf, kv)
				if got != want {
					t.Errorf("%s (%s), %v:\n got %q\nwant %q", src.name, v.name, kv, got, want)
				}
			}
		}
	}
}

// Supersession links both files' own frontmatter, also for Windows-saved
// files.
func TestSupersedeLinksCRLFFilesInTheirOwnFrontmatter(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"old-flow.md": withCRLF("---\ntitle: Old flow\ntype: decision\n---\n\nOld text.\n"),
		"new-flow.md": testBOM + withCRLF("---\ntitle: New flow\ntype: decision\n---\n\nNew text.\n"),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store, err := NewFileStore(dir, "vault", fileStoreTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Supersede("old-flow", "new-flow"); err != nil {
		t.Fatal(err)
	}
	for name := range files {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if n := frontmatterFenceLines(string(data)); n != 2 {
			t.Errorf("%s has %d frontmatter fence lines, want 2 (one block):\n%q", name, n, data)
		}
	}
	oldFact, err := store.ReadPage("old-flow")
	if err != nil {
		t.Fatal(err)
	}
	newFact, err := store.ReadPage("new-flow")
	if err != nil {
		t.Fatal(err)
	}
	if oldFact.State != StateSuperseded || oldFact.SupersededBy != "new-flow" || oldFact.Type != FactDecision {
		t.Errorf("old fact = state %q superseded_by %q type %q", oldFact.State, oldFact.SupersededBy, oldFact.Type)
	}
	if newFact.Supersedes != "old-flow" || newFact.State != StateApproved || newFact.Type != FactDecision {
		t.Errorf("new fact = state %q supersedes %q type %q", newFact.State, newFact.Supersedes, newFact.Type)
	}
}

// The stored modification time a CRLF file carries must survive the same as
// its LF twin's (the public knowledge body re-read compares it).
func TestCRLFFactKeepsModificationTime(t *testing.T) {
	dir := t.TempDir()
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, content := range map[string]string{
		"lf.md":   lfFactFile,
		"crlf.md": withCRLF(lfFactFile),
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	store, err := NewFileStore(dir, "vault", fileStoreTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	lf, err := store.ReadPage("lf")
	if err != nil {
		t.Fatal(err)
	}
	crlf, err := store.ReadPage("crlf")
	if err != nil {
		t.Fatal(err)
	}
	if !lf.Updated.Equal(crlf.Updated) {
		t.Errorf("modification time differs: lf %v crlf %v", lf.Updated, crlf.Updated)
	}
}
