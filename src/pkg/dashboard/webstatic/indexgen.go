package webstatic

import (
	"bufio"
	"bytes"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"
)

// static/index.html is a GENERATED artifact. Its sources live in
// src/pkg/dashboard/static-src/ (one file per dashboard area, listed in
// manifest.txt) and are concatenated by gen/concat.go after preparing the CSS.
// The artifact stays in the tree so `//go:embed static`, the
// node test harnesses and every test that reads static/index.html keep
// working unchanged — but edits belong in static-src/**, never in the
// artifact; TestIndexHTMLIsGenerated fails when the two drift.
//
//go:generate go run ./gen -src ../static-src -out ../static/index.html

// IndexManifestName is the ordered list of source files, one path per line
// relative to the source root; blank lines and lines starting with '#' are
// ignored.
const IndexManifestName = "manifest.txt"

// ParseIndexManifest returns the source paths in concatenation order.
func ParseIndexManifest(data []byte) ([]string, error) {
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if path.IsAbs(line) || line != path.Clean(line) || strings.HasPrefix(line, "..") {
			return nil, fmt.Errorf("%s:%d: %q must be a clean relative path", IndexManifestName, n, line)
		}
		out = append(out, line)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s lists no files", IndexManifestName)
	}
	return out, nil
}

// ConcatIndex builds the index document from the source tree rooted at src:
// the bytes of every file named in manifest.txt, in order, with no separators.
// CSS parts expand named breakpoints and drop authoring comments to stay
// within the served shell's 1 MiB budget (#23619).
// Every other source is copied byte for byte.
func ConcatIndex(src fs.FS) ([]byte, error) {
	manifest, err := fs.ReadFile(src, IndexManifestName)
	if err != nil {
		return nil, err
	}
	files, err := ParseIndexManifest(manifest)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	for _, name := range files {
		b, err := fs.ReadFile(src, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", IndexManifestName, err)
		}
		if path.Ext(name) == ".css" {
			b = stripCSSComments(b)
			b, err = expandBreakpoints(b)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		buf.Write(b)
	}
	return buf.Bytes(), nil
}

// Viewport bands (#21298 Q2) meet at the same edges, including at fractional
// widths. Device overrides and touch detection belong to data-ff.
const (
	tabletStart  = "640px"
	desktopStart = "1024px"
)

var (
	mediaPreludeRE   = regexp.MustCompile(`(?i)@media\b[^{}"']*\{`)
	breakpointTokens = strings.NewReplacer(
		"(--bp-phone)", "(width < "+tabletStart+")",
		"(--bp-tablet)", "("+tabletStart+" <= width < "+desktopStart+")",
		"(--bp-desktop)", "(width >= "+desktopStart+")",
	)
)

// CSS var() cannot supply a media condition. Resolve the tokens at generation
// time so the browser can apply ordinary media queries before the boot script.
func expandBreakpoints(css []byte) ([]byte, error) {
	if !bytes.Contains(css, []byte("--bp-")) {
		return css, nil
	}
	var unresolved string
	css = mediaPreludeRE.ReplaceAllFunc(css, func(prelude []byte) []byte {
		expanded := breakpointTokens.Replace(string(prelude))
		if strings.Contains(expanded, "--bp-") {
			unresolved = strings.TrimSpace(expanded)
		}
		return []byte(expanded)
	})
	if unresolved != "" {
		return nil, fmt.Errorf("unknown breakpoint in %q", unresolved)
	}
	return css, nil
}

// stripCSSComments removes authoring comments from a CSS source.
//
// It is deliberately conservative so the rules a browser parses are unchanged:
//   - "/*" inside a quoted string or an unquoted url(...) is not a comment and
//     is copied verbatim;
//   - an unterminated comment is copied verbatim (CSS would swallow the rest
//     of the input, so keeping it preserves that behaviour);
//   - a comment with non-whitespace on both sides on its line (e.g.
//     ".a/**/.b") is reduced to an empty comment: dropping it could fuse
//     tokens and adding a space could turn a compound selector into a descendant.
//
// Layout: a comment that is alone on its line(s) is removed together with
// its indentation and line break; a trailing comment is removed together
// with the blanks before it; a leading comment is removed together with the
// blanks after it.
func stripCSSComments(src []byte) []byte {
	out := make([]byte, 0, len(src))
	isBlank := func(c byte) bool { return c == ' ' || c == '\t' }
	n := len(src)
	for i := 0; i < n; {
		c := src[i]
		switch {
		case c == '\\' && i+1 < n:
			// An escaped quote or slash does not open a string or comment.
			out = append(out, src[i:i+2]...)
			i += 2
		case c == '"' || c == '\'':
			j := i + 1
			for j < n && src[j] != c && src[j] != '\n' {
				if src[j] == '\\' && j+1 < n {
					j++
					if src[j] == '\r' && j+1 < n && src[j+1] == '\n' {
						j++
					}
				}
				j++
			}
			if j < n && src[j] == c {
				j++
			}
			out = append(out, src[i:j]...)
			i = j
		case (c == 'u' || c == 'U') && i+4 <= n && strings.EqualFold(string(src[i:i+4]), "url(") &&
			(i == 0 || !isCSSNameByte(src[i-1])):
			j := i + 4
			for j < n && (isBlank(src[j]) || src[j] == '\r' || src[j] == '\n' || src[j] == '\f') {
				j++
			}
			if j < n && (src[j] == '"' || src[j] == '\'') {
				// Quoted url("..."): the string case handles the argument.
				out = append(out, src[i:j]...)
				i = j
				continue
			}
			for j < n && src[j] != ')' {
				if src[j] == '\\' && j+1 < n {
					j++
				}
				j++
			}
			if j < n {
				j++
			}
			out = append(out, src[i:j]...)
			i = j
		case c == '/' && i+1 < n && src[i+1] == '*':
			end := bytes.Index(src[i+2:], []byte("*/"))
			if end < 0 {
				out = append(out, src[i:]...)
				return out
			}
			j := i + 2 + end + 2 // first byte after "*/"
			// Blanks after the comment, up to the next byte of content.
			k := j
			for k < n && isBlank(src[k]) {
				k++
			}
			atEOL := k == n || src[k] == '\n' || (src[k] == '\r' && k+1 < n && src[k+1] == '\n')
			// Blanks already emitted before the comment on this line.
			m := len(out)
			for m > 0 && isBlank(out[m-1]) {
				m--
			}
			atBOL := m == 0 || out[m-1] == '\n'
			switch {
			case atBOL && atEOL:
				// Whole-line comment: drop indentation, comment and line break.
				out = out[:m]
				if k < n && src[k] == '\r' {
					k++
				}
				if k < n && src[k] == '\n' {
					k++
				}
				i = k
			case atEOL:
				// Trailing comment: drop the blanks before it, keep the line break.
				out = out[:m]
				i = k
			case atBOL || m < len(out):
				// Leading comment, or blanks already precede it: drop it and the
				// blanks after it; the blanks before still separate tokens.
				i = k
			case k > j:
				// Blanks follow it: drop just the comment.
				i = j
			default:
				out = append(out, "/**/"...)
				i = j
			}
		default:
			out = append(out, c)
			i++
		}
	}
	return out
}

// isCSSNameByte reports whether c can continue a CSS identifier, so that
// "url(" is only recognised as a function token at an identifier start.
func isCSSNameByte(c byte) bool {
	return c == '-' || c == '_' || c >= 0x80 ||
		(c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
