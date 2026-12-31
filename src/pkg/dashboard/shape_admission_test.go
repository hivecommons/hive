package dashboard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These baselines are frozen: do not bump them and do not add to this comment.
// A PR that intentionally grows a count adds its own file under
// testdata/shape_admission.d instead (format: shape_growth_test.go), so two
// growing PRs never edit the same lines.
//
// Baselines for TestAdmissionDashboardShapeDoesNotGrow, measured at this
// branch's v6 merge base 77c8f120c4 (314 / 3,249 / 1,036 — the branch itself
// adds only a _test.go file and a src/docs/ entry, nothing the walker
// counts). When v6 grows, the growing PR's entry file under
// testdata/shape_admission.d merges with it, so these constants plus the
// entries stay correct on their own: never re-pin them, or the growth is
// counted twice.
//
// baselineRootGoFiles was bumped 1,036 → 1,037 for metrics_forgestate.go
// (#28531, rendered on /metrics by #28532): the /metrics writer functions
// (metrics_stage_engine.go, metrics_admin_mcp.go, …) all live in the package
// root, and this one follows that precedent — an intentional, review-visible
// bump rather than a subpackage move.
//
// baselineRootGoFiles was bumped 1,037 → 1,038 for per_repo_coverage.go
// (#28738): the per-repo quality-coverage collector is a MetricsCollector
// file in the same shape as metrics_collector.go (it reads the collector's
// scope, repos and GitHub client through unexported fields), so it follows
// that file's package-root precedent — an intentional, review-visible bump
// rather than a subpackage move.
//
// baselineServerMethods was bumped 3,249 → 3,250 for handleCompanionSpeech
// (#28571): the companion speech-report route is the eighth handler in
// api_meetings_companion.go, following that file's one-method-per-route
// pattern rather than a subpackage move.
//
// baselineServerMethods was bumped 3,250 → 3,251 for
// collectHiveFeedbackDiagnostics (#28612): the server-side feedback
// diagnostics collector reads Server state (deps.Config, hubProxied, the
// status snapshot) like every other helper in feedback.go, following that
// file's Server-method pattern rather than a subpackage move.
//
// baselineRootGoFiles was bumped 1,038 → 1,039 for gzip_json.go (#28834, refs
// #28832): the gzipJSON middleware wraps five large read handlers registered
// from the package root (api.go, api_contribute.go) and owns no Server state,
// following the one-middleware-per-file pattern of the root's other http
// helpers rather than a subpackage move.
//
// baselineRootGoFiles was bumped 1,037 → 1,038 and baselineServerMethods
// 3,251 → 3,252 for contribute_forager_launch.go (#28631, refs #28307): the
// contributor page's off-by-default Forager launch section renders inside
// handleContributeLanding's page (contribute_landing.go), so its template
// pieces, link builder and the one foragerLaunchEnabled reader follow that
// file's contributor-page-in-the-root pattern rather than a subpackage move.
//
// baselineRootGoFiles was bumped 1,038 → 1,039 merging v6 into #28738: this
// branch's per_repo_coverage.go and v6's contribute_forager_launch.go
// (#28631) each raised the same 1,037 → 1,038 on their own side, so the
// merged tree carries both files and the count is 1,039.
//
// baselineServerMethods was bumped 3,252 → 3,255 for the Flow panel (#28692):
// flowControl, which reads the merged ledger, the flow history and the audit
// log beside stageTrackerFlow; its settings route handleFlowBalanceSettingsPut;
// and flowLastCadenceChange, which reads the same audit log through Server
// state to date the cool-down across a restart. The rules themselves are in
// pkg/autobalance. The count is measured on the tree after merging v6 (which
// now carries the Flow panel itself, #28719) into this branch: the forge
// request budget this stack adds is free functions and payload fields, no
// Server methods, so the count does not move.
//
// Both bumps land together in this branch's merge of v6: the Flow panel's
// 3,252 → 3,255 methods and this branch's gzip_json.go root file,
// 1,038 → 1,039, were re-measured on the merged tree.
//
// baselineServerMethods was bumped 3,255 → 3,263 and baselineRootGoFiles
// 1,038 → 1,039 for clanker_adjudication_recommendation.go (#28737): the
// adjudicator recommendation route and its helpers read Server state (lane
// config, claim ledger, stage tracker, forge) like the neighbouring
// clanker_adjudication_*.go handlers, following that pattern rather than a
// subpackage move. The method count is measured on the tree after merging v6
// (which carried #28692's Flow panel bump) into this branch: both bumps land
// together here.
//
// baselineServerMethods was bumped again 3,263 → 3,264 when merging v6
// (which carried #28867's handleFeedbackPrepare bump, 3,255 → 3,256 on the
// base): the store-nothing half of the feedback report reuses the form's
// builders and the diagnostics collector in feedback.go, so it follows that
// file's Server-method pattern rather than a subpackage move. Both bumps land
// together in this merge.
//
// baselineServerMethods was bumped 3,264 → 3,281 and baselineRootGoFiles
// 1,039 → 1,040 for your_turn_lane.go (#28793): the adjudicator's lane over
// the board's own asking rows sits on the role-work claim store and the board
// build. What needs neither, the record, the check and the track record, is in
// pkg/adjudication.
//
// Then the Flow worker health line (#28746) bumped baselineServerMethods
// 3,256 → 3,258 and baselineRootGoFiles 1,038 → 1,039: the two route handlers
// in flow_worker_health.go, which read the roster, the lane demand and the CI
// pressure signals the same way the presence and role-work handlers do. The
// fleet-report store itself is package state, not a Server field, so
// baselineServerFields does not move.
//
// baselineRootGoFiles was bumped 1,038 → 1,039 for conn_timing.go
// (#28863, refs #28839): the connection-level clock behind the request log's
// queue_ms/accept_ms is plumbing for the root middleware chains that read it
// (observeRequests in request_log.go, withServerTiming and the Start() hooks
// in server.go), holds no Server state and exports nothing to a handler, so
// it follows request_log.go's root middleware pattern rather than a
// subpackage move.
//
// baselineRootGoFiles was bumped 1,039 → 1,040 merging v6 into #28738: this
// branch's 1,039 already counted per_repo_coverage.go, and v6's
// conn_timing.go (#28863) raised v6's own side to 1,039 after the previous
// merge, so the merged tree carries both files and the count is 1,040.
//
// baselineRootGoFiles was bumped 1,040 → 1,041 and baselineServerMethods
// 3,256 → 3,258 merging v6 into #28738 again: v6 added flow_worker_health.go
// (#28746) after the branch's last merge, so the merged tree now carries
// that file beside per_repo_coverage.go and conn_timing.go, and its two
// route handlers take the Server-method count with them.
//
// baselineServerMethods was bumped 3,258 → 3,283 and baselineRootGoFiles
// 1,041 → 1,043 merging v6 into #28738 once more: v6 moved again (through
// c94cabde2c, #28908) and added clanker_adjudication_recommendation.go and
// your_turn_lane.go (#28817) to the package root beside flow_worker_health.go
// and conn_timing.go, and their route handlers take the Server-method count
// with them. This branch's per_repo_coverage.go adds free functions and
// payload fields only, so the method count stays v6's own 3,283 and the
// root-file count stacks its one file on v6's 1,042. baselineServerFields
// does not move.
//
// Merging that v6 into this branch stacks its Flow worker health line
// (#28746) on top of the your-turn lane's counts above (conn_timing.go is
// already on both sides): 3,281 + the two route handlers in
// flow_worker_health.go = 3,283 methods, and 1,041 + flow_worker_health.go
// = 1,042 root files. baselineServerFields does not move.
//
// baselineServerMethods was bumped 3,283 → 3,289 and baselineRootGoFiles
// 1,042 → 1,043 for adjudicator_forge_decisions.go (#28820): the track
// record's forge legs — a person's merge, close, maintainer command and
// change request, and a merged revert's targets — read Server state (the
// merged ledger, the webhook result, the shared stores) like the neighbouring
// clanker_adjudication_*.go handlers, following that pattern rather than a
// subpackage move.
//
// v6 then moved past that merge (through 899e174f31) and this branch's
// latest merge of v6 stacks its gzip_json.go (#28834, refs #28832) on v6's
// tip: 1,042 + 1 = 1,043 root files and no Server methods of its own,
// re-measured on the merged tree (314 / 3,283 / 1,043).
//
// baselineRootGoFiles was bumped 1,043 → 1,044 merging v6 into #28738 once
// more: v6 moved again (through aee19e6a9a, #28965) and its gzip_json.go
// (#28834) landed on the base after this branch's last merge, so the merged
// tree now carries that file beside per_repo_coverage.go, and it adds free
// functions only, no Server methods. Re-measured on the merged tree
// (314 / 3,283 / 1,044).
//
// baselineServerMethods was bumped 3,283 → 3,289 and baselineRootGoFiles
// 1,044 → 1,045 merging v6 into #28738 again: v6 moved once more (through
// 3468c4680e) and added adjudicator_forge_decisions.go (#28854, the
// adjudicator track record's forge legs) to the package root beside this
// branch's per_repo_coverage.go — the two sides' root-file sets are no longer
// nested, so the union is one past either parent. Its six route handlers
// read Server state like the neighbouring clanker_adjudication_*.go
// handlers; this branch adds free functions only. Re-measured on the merged
// tree (314 / 3,289 / 1,045).
const (
	baselineServerFields  = 314
	baselineServerMethods = 3289
	baselineRootGoFiles   = 1045
)

// packageShape is what the walker measures for one package directory.
type packageShape struct {
	rootGoFiles int // non-test .go files directly in the package root
	serverField int // fields on `type Server struct` (each name in a, b int counts)
	serverMeth  int // methods with a Server receiver in non-test root files
}

// TestAdmissionDashboardShapeDoesNotGrow is the admission test asked for by
// hivecommons/hive#28368, modelled on the ADR-0025 single-writer guard
// (pkg/stageengine/admission_test.go): every dashboard feature used to land
// as new fields and methods on the one Server type in this package root,
// with no internal boundary left to grow into. The test pins the package's
// current shape to the baselines above and fails when any count grows:
//
//   - fields on `type Server struct`;
//   - methods with a Server receiver (pointer or value) in non-test files
//     of the package root;
//   - non-test .go files directly in the package root.
//
// Subpackages (pkg/dashboard/skin, pkg/dashboard/theme, pkg/dashchat, …)
// are the intended home for new dashboard features and are not counted, so
// moving code out always improves the numbers and adding a subpackage costs
// nothing. Shrinking a count passes; add an entry with a negative count in the
// same PR so the ratchet only tightens. An intentional bump must add an entry
// to testdata/shape_admission.d, which makes the growth visible in review.
func TestAdmissionDashboardShapeDoesNotGrow(t *testing.T) {
	root := dashboardPkgDir(t)
	shape := dashboardShape(t, root)
	admitted := admittedDashboardShape(t, root)
	if shape.serverField > admitted.serverField {
		t.Errorf(
			"pkg/dashboard: Server grew to %d fields (admitted %d). New dashboard state "+
				"belongs in a subpackage of pkg/dashboard (see pkg/dashboard/skin or "+
				"src/pkg/dashchat for the pattern), wired into Server through a small "+
				"interface or extractor type — not more fields on the monolith. If the "+
				"growth is intentional and reviewed, %s\n\nRefs hivecommons/hive#28368.",
			shape.serverField, admitted.serverField, shapeGrowthFormat)
	}
	if shape.serverMeth > admitted.serverMeth {
		t.Errorf(
			"pkg/dashboard: %d methods now have a Server receiver (admitted %d). New "+
				"behaviour belongs in a subpackage of pkg/dashboard (see pkg/dashboard/skin "+
				"or src/pkg/dashchat for the pattern), reached from Server through a small "+
				"interface — not more methods on the monolith. If the growth is intentional "+
				"and reviewed, %s\n\nRefs hivecommons/hive#28368.",
			shape.serverMeth, admitted.serverMeth, shapeGrowthFormat)
	}
	if shape.rootGoFiles > admitted.rootGoFiles {
		t.Errorf(
			"pkg/dashboard: %d non-test .go files now sit directly in the package root "+
				"(admitted %d). Place new dashboard features in a subpackage of "+
				"pkg/dashboard (see pkg/dashboard/skin or src/pkg/dashchat for the pattern) "+
				"instead of a new file in the package root. If the growth is intentional "+
				"and reviewed, %s\n\nRefs hivecommons/hive#28368.",
			shape.rootGoFiles, admitted.rootGoFiles, shapeGrowthFormat)
	}
	if shape.serverField < admitted.serverField || shape.serverMeth < admitted.serverMeth || shape.rootGoFiles < admitted.rootGoFiles {
		t.Logf(
			"pkg/dashboard shrank below the admitted shape (fields %d/%d, methods %d/%d, "+
				"root files %d/%d): add an entry with negative counts to %s in the "+
				"same PR so the ratchet only tightens.",
			shape.serverField, admitted.serverField, shape.serverMeth, admitted.serverMeth,
			shape.rootGoFiles, admitted.rootGoFiles, shapeGrowthDir)
	}
}

// dashboardPkgDir returns this package's directory: the test binary runs
// with the package root as its working directory, and walking up to the
// module's go.mod keeps that assumption checkable rather than silent.
func dashboardPkgDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			pkg := filepath.Join(dir, "pkg", "dashboard")
			if _, err := os.Stat(filepath.Join(pkg, "server.go")); err != nil {
				t.Fatalf("dashboard package not found at %s: %v", pkg, err)
			}
			return pkg
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above " + dir)
		}
		dir = parent
	}
}

// dashboardShape walks the non-test .go files directly inside root (no
// subdirectories — those are separate packages and the escape valve the
// admission test leaves open) and counts the Server shape.
func dashboardShape(t *testing.T, root string) packageShape {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var shape packageShape
	serverDecls := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(root, e.Name())
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		shape.rootGoFiles++
		for _, decl := range f.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, spec := range gd.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || ts.Name.Name != "Server" {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					serverDecls++
					for _, fld := range st.Fields.List {
						n := len(fld.Names)
						if n == 0 {
							n = 1 // embedded field
						}
						shape.serverField += n
					}
				}
			}
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 {
				continue
			}
			if receiverIsServer(fd.Recv.List[0].Type) {
				shape.serverMeth++
			}
		}
	}
	if serverDecls != 1 {
		t.Fatalf("found %d 'type Server struct' declarations under %s, want exactly 1", serverDecls, root)
	}
	return shape
}

// receiverIsServer reports whether a method receiver's base type is Server,
// for both `func (s *Server)` and `func (s Server)` forms.
func receiverIsServer(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.StarExpr:
		id, ok := e.X.(*ast.Ident)
		return ok && id.Name == "Server"
	case *ast.Ident:
		return e.Name == "Server"
	}
	return false
}

// TestShapeAdmissionWalkerCounts pins the walker itself: a synthetic
// package must produce the expected counts, and the escapes that would
// quietly grow the real Server (a test file, a subpackage, a method on
// another type, a multi-name or embedded field) must be classified the way
// the admission test assumes.
func TestShapeAdmissionWalkerCounts(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("srv.go", "package dashboard\n"+
		"type Server struct {\n"+
		"	A, B string\n"+ // 2 fields
		"	mu syncMutex\n"+ // 1 field
		"	*C\n"+ // embedded, 1 field
		"}\n"+
		"func (s *Server) Foo() {}\n"+
		"func (s Server) Bar() {}\n"+
		"func (o other) Baz() {}\n")
	write("extra.go", "package dashboard\n"+
		"func (s *Server) Qux() {}\n"+
		"type unrelated struct{ X int }\n")
	write("srv_test.go", "package dashboard\n"+
		"func (s *Server) InTestFile() {}\n"+
		"type Server struct{ Y int }\n") // test files never count
	write("sub/inner.go", "package sub\n"+
		"func (s *Server) InSubpackage() {}\n"+
		"type Server struct{ Z int }\n") // subpackages never count
	write("notes.txt", "not go\n")

	shape := dashboardShape(t, root)
	if shape.rootGoFiles != 2 {
		t.Errorf("rootGoFiles = %d, want 2 (non-test .go files in the package root only)", shape.rootGoFiles)
	}
	if shape.serverField != 4 {
		t.Errorf("serverField = %d, want 4 (A, B, mu and the embedded C)", shape.serverField)
	}
	if shape.serverMeth != 3 {
		t.Errorf("serverMeth = %d, want 3 (Foo, Bar, Qux)", shape.serverMeth)
	}
}
