// Control-socket wire-contract gate (crux#569): the protocol
// docs/session-control.md describes is a compatibility surface — operations
// and fields may be added, never removed or reinterpreted — that pluk
// depends on, and pluk gates its own half (test/control-protocol-docs.test.js
// in hivecommons/pluk). This is the host's half of that gate: the op table
// and the field tables of the doc must cover exactly the operations
// control.go dispatches on and the JSON tags of controlRequest and
// controlReply.
//
// The behavioural tests in control_test.go cannot pin these names: they
// decode replies into the same struct the server encodes with, so they
// inherit the wire names from the code under test and stay green through a
// rename. Comparing the code to the doc is what makes a wire change a
// visible, deliberate act here instead of a runtime surprise for every pluk
// command that drives a session.
//
// The op names are parsed out of control.go and the field names reflected
// off the structs, not listed by hand, so an op or field added to the code
// reaches these checks without anyone remembering to extend them. The
// comparisons are exact in both directions: the doc is the wire spec, so a
// stale row is as much drift as a missing one.

package sessionbackend

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const sessionControlDoc = "docs/session-control.md"

// sessionControlDocBody reads docs/session-control.md from the module root,
// with its fenced code blocks stripped so structure parsing never reads an
// example as a heading or a table row. The doc is part of this module, so a
// missing file is a failure, not a skip — the doc gate that skipped on a
// missing file guarded nothing (#232).
func sessionControlDocBody(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "session-control.md"))
	if err != nil {
		t.Fatalf("%s is part of this module and must exist: %v", sessionControlDoc, err)
	}
	var out []string
	fenced := false
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
			continue
		}
		if !fenced {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// docSection returns the body under the heading line heading (for example
// "### attach"), up to the next heading of any level. Stopping at every
// heading, not just same-level ones, keeps each check's table inside its own
// section: the reply fields table must not leak into the ops table's check.
func docSection(t *testing.T, doc, heading string) string {
	t.Helper()
	lines := strings.Split(doc, "\n")
	start := slices.Index(lines, heading)
	if start < 0 {
		t.Fatalf("%s has no %q heading", sessionControlDoc, heading)
	}
	var body []string
	for _, line := range lines[start+1:] {
		if strings.HasPrefix(line, "#") {
			break
		}
		body = append(body, line)
	}
	return strings.Join(body, "\n")
}

// docTable returns the data rows of the Markdown table in section, with the
// header and separator rows dropped and every cell trimmed. It fails when
// the section holds no table or the table's second line is not a separator:
// a malformed table must fail loudly, not parse as data.
func docTable(t *testing.T, section, where string) [][]string {
	t.Helper()
	var rows [][]string
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		rows = append(rows, cells)
	}
	if len(rows) < 3 {
		t.Fatalf("%s in %s: no Markdown table (want a header, a separator and at least one row)", where, sessionControlDoc)
	}
	for _, c := range rows[1] {
		if c != "" && strings.Trim(c, "-") != "" {
			t.Fatalf("%s in %s: the table's second line %v is not a separator row", where, sessionControlDoc, rows[1])
		}
	}
	return rows[2:]
}

var docCodeSpan = regexp.MustCompile("`([^`\n]+)`")

// docSpans returns the contents of the code spans in s.
func docSpans(s string) []string {
	var out []string
	for _, m := range docCodeSpan.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// sameDocSet reports whether a and b hold the same distinct names, ignoring
// order and repeats.
func sameDocSet(a, b []string) bool {
	uniq := func(list []string) []string {
		var out []string
		for _, s := range list {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(uniq(a), uniq(b))
}

// jsonTagNames returns the JSON name of every field of the struct v carries,
// in declaration order. A field without a json tag fails: every field of a
// wire struct is part of the contract this gate pins.
func jsonTagNames(t *testing.T, v any) []string {
	t.Helper()
	rt := reflect.TypeOf(v)
	for rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	if rt.Kind() != reflect.Struct {
		t.Fatalf("%T is not a struct", v)
	}
	var names []string
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			t.Fatalf("%s.%s has no json tag; every wire field needs one", rt.Name(), f.Name)
		}
		names = append(names, name)
	}
	return names
}

// controlGoOps returns the operation names control.go dispatches on: the
// request ops — the case labels of the switch in do plus the attach special
// case in handle — and the ops an attach connection accepts, the case labels
// of the switch in attach. Reading them out of the source is what makes this
// a gate: an op added, renamed or removed in control.go reaches these lists
// without anyone remembering to extend them.
func controlGoOps(t *testing.T) (request, attachMode []string) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "control.go", nil, 0)
	if err != nil {
		t.Fatalf("parsing control.go: %v", err)
	}
	decl := func(name string) *ast.FuncDecl {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name {
				return fd
			}
		}
		t.Fatalf("control.go has no func %s; the dispatch moved, so this gate needs updating", name)
		return nil
	}
	switchOps := func(fn *ast.FuncDecl) []string {
		var ops []string
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok || !isOpField(sw.Tag) {
				return true
			}
			for _, c := range sw.Body.List {
				cc, ok := c.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, e := range cc.List {
					if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						ops = append(ops, strings.Trim(lit.Value, `"`))
					}
				}
			}
			return true
		})
		return ops
	}
	compareOps := func(fn *ast.FuncDecl) []string {
		var ops []string
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			b, ok := n.(*ast.BinaryExpr)
			if !ok || b.Op != token.EQL {
				return true
			}
			if lit, ok := b.Y.(*ast.BasicLit); ok && lit.Kind == token.STRING && isOpField(b.X) {
				ops = append(ops, strings.Trim(lit.Value, `"`))
			}
			if lit, ok := b.X.(*ast.BasicLit); ok && lit.Kind == token.STRING && isOpField(b.Y) {
				ops = append(ops, strings.Trim(lit.Value, `"`))
			}
			return true
		})
		return ops
	}
	request = append(switchOps(decl("do")), compareOps(decl("handle"))...)
	attachMode = switchOps(decl("attach"))
	return request, attachMode
}

// isOpField reports whether e reads the Op field (req.Op, r.Op).
func isOpField(e ast.Expr) bool {
	s, ok := e.(*ast.SelectorExpr)
	return ok && s.Sel.Name == "Op"
}

// TestSessionControlDocMatchesRequestOps requires the op table of the
// Requests section to list exactly the request ops control.go dispatches on.
func TestSessionControlDocMatchesRequestOps(t *testing.T) {
	rows := docTable(t, docSection(t, sessionControlDocBody(t), "## Requests"), "the ops table")
	var documented []string
	for _, row := range rows {
		if len(row) < 3 {
			t.Fatalf("ops table row %v: want op, fields and effect columns", row)
		}
		names := docSpans(row[0])
		if len(names) != 1 {
			t.Fatalf("ops table row %v: want exactly one op name, got %v", row, names)
		}
		documented = append(documented, names[0])
	}
	request, _ := controlGoOps(t)
	if !sameDocSet(documented, request) {
		t.Errorf("the op table in %s lists %v, but control.go dispatches %v. The control-socket protocol is a compatibility surface pluk depends on: add the op to the table, or restore the removed one.",
			sessionControlDoc, documented, request)
	}
}

// TestSessionControlDocMatchesRequestFields requires the Fields column of
// the op table, plus `op` itself, to cover exactly the JSON tags of
// controlRequest.
func TestSessionControlDocMatchesRequestFields(t *testing.T) {
	rows := docTable(t, docSection(t, sessionControlDocBody(t), "## Requests"), "the ops table")
	var documented []string
	for _, row := range rows {
		if len(row) < 3 {
			t.Fatalf("ops table row %v: want op, fields and effect columns", row)
		}
		documented = append(documented, docSpans(row[1])...)
	}
	documented = append(documented, "op")
	want := jsonTagNames(t, controlRequest{})
	if !sameDocSet(documented, want) {
		t.Errorf("the Fields column of the op table in %s documents %v, but controlRequest carries %v. The control-socket protocol is a compatibility surface pluk depends on: document the field, or restore the removed one.",
			sessionControlDoc, documented, want)
	}
}

// TestSessionControlDocMatchesReplyFields requires the Reply fields table to
// cover exactly the JSON tags of controlReply.
func TestSessionControlDocMatchesReplyFields(t *testing.T) {
	rows := docTable(t, docSection(t, sessionControlDocBody(t), "### Reply fields"), "the reply fields table")
	var documented []string
	for _, row := range rows {
		if len(row) < 3 {
			t.Fatalf("reply fields row %v: want field, present and meaning columns", row)
		}
		names := docSpans(row[0])
		if len(names) != 1 {
			t.Fatalf("reply fields row %v: want exactly one field name, got %v", row, names)
		}
		documented = append(documented, names[0])
	}
	want := jsonTagNames(t, controlReply{})
	if !sameDocSet(documented, want) {
		t.Errorf("the Reply fields table in %s lists %v, but controlReply carries %v. The control-socket protocol is a compatibility surface pluk depends on: document the field, or restore the removed one.",
			sessionControlDoc, documented, want)
	}
}

// TestSessionControlDocMatchesAttachLines requires every op an attach
// connection accepts — the case labels of the switch in attach — to be named
// in the attach section: those lines get no reply, so the op table cannot
// carry them.
func TestSessionControlDocMatchesAttachLines(t *testing.T) {
	section := docSection(t, sessionControlDocBody(t), "### attach")
	_, attachMode := controlGoOps(t)
	for _, op := range attachMode {
		if !slices.Contains(docSpans(section), op) {
			t.Errorf("the attach section of %s does not name the %q line control.go accepts; document it there (it gets no reply, so the op table cannot carry it)",
				sessionControlDoc, op)
		}
	}
}
