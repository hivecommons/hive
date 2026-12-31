package webstatic

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// TestIndexHTMLIsGenerated pins the rule that static/index.html is an
// artifact: it must equal the generated output from static-src/ per
// manifest.txt. A failure means someone edited the artifact directly or
// changed a source without running `make dashboard-gen`.
func TestIndexHTMLIsGenerated(t *testing.T) {
	want, err := os.ReadFile("../static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ConcatIndex(os.DirFS("../static-src"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got, want) {
		return
	}
	line, col := firstDiff(got, want)
	t.Fatalf("static/index.html differs from the concatenation of static-src/ (first difference at line %d, byte %d).\n"+
		"Edit the per-area sources in static-src/, then run `make dashboard-gen` (go generate ./pkg/dashboard/webstatic/) and commit both.", line, col)
}

func firstDiff(a, b []byte) (line, col int) {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	prefix := a[:i]
	return bytes.Count(prefix, []byte("\n")) + 1, i - (bytes.LastIndexByte(prefix, '\n') + 1)
}

func TestIndexManifestEveryFileListedAndUsed(t *testing.T) {
	data, err := os.ReadFile("../static-src/" + IndexManifestName)
	if err != nil {
		t.Fatal(err)
	}
	files, err := ParseIndexManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, f := range files {
		if listed[f] {
			t.Errorf("%s listed twice in manifest", f)
		}
		listed[f] = true
	}
	src := os.DirFS("../static-src")
	var onDisk []string
	for _, dir := range []string{"css", "js", "html", "glue", "."} {
		entries, err := os.ReadDir("../static-src/" + dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() || e.Name() == IndexManifestName {
				continue
			}
			name := e.Name()
			if dir != "." {
				name = dir + "/" + name
			}
			onDisk = append(onDisk, name)
		}
	}
	for _, name := range onDisk {
		if !listed[name] {
			t.Errorf("static-src/%s exists but is not in manifest.txt (it would be silently dropped from index.html)", name)
		}
	}
	for _, name := range files {
		if _, err := src.Open(name); err != nil {
			t.Errorf("manifest lists %s: %v", name, err)
		}
	}
}

func TestConcatIndexIsByteExact(t *testing.T) {
	fsys := fstest.MapFS{
		IndexManifestName: {Data: []byte("# comment\nhead.html\n\ncss/a.css\njs/b.js\n")},
		"head.html":       {Data: []byte("<html>\n  <style>\n")},
		"css/a.css":       {Data: []byte("a{b:c}")}, // no trailing newline: must not get one
		"js/b.js":         {Data: []byte("\n</style></html>\n")},
	}
	got, err := ConcatIndex(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if want := "<html>\n  <style>\na{b:c}\n</style></html>\n"; string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if _, err := ConcatIndex(fstest.MapFS{IndexManifestName: {Data: []byte("missing.css\n")}}); err == nil || !strings.Contains(err.Error(), "missing.css") {
		t.Fatalf("expected missing-file error, got %v", err)
	}
	if _, err := ParseIndexManifest([]byte("../escape.css\n")); err == nil {
		t.Fatal("expected rejection of path escaping the source root")
	}
}

func TestParseIndexManifestRejectsUncleanPaths(t *testing.T) {
	for _, bad := range []string{"/abs/head.html\n", "../escape.html\n", "css//double.css\n", "./dot.css\n", "# only comments\n\n"} {
		if _, err := ParseIndexManifest([]byte(bad)); err == nil {
			t.Errorf("ParseIndexManifest(%q) accepted; want error", bad)
		}
	}
	files, err := ParseIndexManifest([]byte("# c\n\n head.html \ncss/a.css\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0] != "head.html" || files[1] != "css/a.css" {
		t.Fatalf("files = %v", files)
	}
}

func TestConcatIndexErrors(t *testing.T) {
	if _, err := ConcatIndex(fstest.MapFS{}); err == nil {
		t.Error("missing manifest accepted")
	}
	if _, err := ConcatIndex(fstest.MapFS{"manifest.txt": {Data: []byte("../x\n")}}); err == nil {
		t.Error("unclean manifest path accepted")
	}
	if _, err := ConcatIndex(fstest.MapFS{"manifest.txt": {Data: []byte("head.html\n")}}); err == nil {
		t.Error("manifest naming a missing file accepted")
	}
}

func TestConcatIndexExpandsBreakpoints(t *testing.T) {
	fsys := fstest.MapFS{
		IndexManifestName: {Data: []byte("css/a.css\njs/b.js\n")},
		"css/a.css": {Data: []byte(`/* @media (--bp-typo) {} */
@media (--bp-phone) { .card { content: "(--bp-phone)"; } }
@media (--bp-tablet), (--bp-desktop) and (pointer: coarse) { .card { display: flex; } }
`)},
		"js/b.js": {Data: []byte(`const example = "@media (--bp-phone) {}";`)},
	}
	got, err := ConcatIndex(fsys)
	if err != nil {
		t.Fatal(err)
	}
	const want = `@media (width < 640px) { .card { content: "(--bp-phone)"; } }
@media (640px <= width < 1024px), (width >= 1024px) and (pointer: coarse) { .card { display: flex; } }
const example = "@media (--bp-phone) {}";`
	if string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	fsys["css/a.css"] = &fstest.MapFile{Data: []byte("@media (--bp-typo) {}")}
	if _, err := ConcatIndex(fsys); err == nil || !strings.Contains(err.Error(), "css/a.css") || !strings.Contains(err.Error(), "--bp-typo") {
		t.Fatalf("unknown breakpoint should identify the source and token, got %v", err)
	}
}

func TestStripCSSComments(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"no comments", "a{b:c}", "a{b:c}"},
		{"whole line", "a{\n  /* note */\n  b:c;\n}\n", "a{\n  b:c;\n}\n"},
		{"multi-line block", "  /* one\n     two */\nx{}\n", "x{}\n"},
		{"crlf whole line", "/* n */\r\nx{}\r\n", "x{}\r\n"},
		{"trailing", "  --x: 1;  /* why */\n", "  --x: 1;\n"},
		{"trailing at eof", "x{} /* end */", "x{}"},
		{"leading", "  /* why */ x{}\n", "  x{}\n"},
		{"between blanks", "x{a:1 /* c */ b:2}", "x{a:1 b:2}"},
		{"blank after only", "x{a:1;/* c */ b:2}", "x{a:1; b:2}"},
		{"preserve token boundary", "a{width:1/* note */px}", "a{width:1/**/px}"},
		{"preserve compound selector", ".a/* note */.b{}", ".a/**/.b{}"},
		{"double-quoted string", `a{content:"/* x */"}`, `a{content:"/* x */"}`},
		{"single-quoted string", `a{content:'/* x */'}`, `a{content:'/* x */'}`},
		{"escaped quote in string", `a{content:"\"/* x */"}`, `a{content:"\"/* x */"}`},
		{"continued string", "a{content:'\\\r\n/* x */'}", "a{content:'\\\r\n/* x */'}"},
		{"escaped slash", `a{--x:\/* foo */bar}`, `a{--x:\/* foo */bar}`},
		{"unquoted url", "a{b:url(data:x/*y*/z)}", "a{b:url(data:x/*y*/z)}"},
		{"quoted url", `a{b:url( "/*" )}`, `a{b:url( "/*" )}`},
		{"multiline quoted url", "a{b:url(\n')/*literal*/')}", "a{b:url(\n')/*literal*/')}"},
		{"url inside ident is not a url", "a{b:xurl(1) /* c */\n}", "a{b:xurl(1)\n}"},
		{"unterminated kept", "a{}\n/* open", "a{}\n/* open"},
		{"comment containing slash-star", "/* the author/* label */\nx{}\n", "x{}\n"},
	} {
		if got := string(stripCSSComments([]byte(tc.in))); got != tc.want {
			t.Errorf("%s: stripCSSComments(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestConcatIndexStripsOnlyCSSComments pins that comment stripping applies to
// *.css sources and leaves every other source byte-exact (#23619).
func TestConcatIndexStripsOnlyCSSComments(t *testing.T) {
	fsys := fstest.MapFS{
		IndexManifestName: {Data: []byte("head.html\ncss/a.css\njs/b.js\n")},
		"head.html":       {Data: []byte("<style>/* html */\n")},
		"css/a.css":       {Data: []byte("  /* gone */\n  a{b:c} /* gone */\n")},
		"js/b.js":         {Data: []byte("</style><script>/* kept */</script>\n")},
	}
	got, err := ConcatIndex(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if want := "<style>/* html */\n  a{b:c}\n</style><script>/* kept */</script>\n"; string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
