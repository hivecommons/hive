package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/logread"
	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/consolediag"
)

// openTestConsoleDiag opens s's console diagnostics store in a temp dir, so
// no test touches the live /data/contributors directory.
func openTestConsoleDiag(t *testing.T, s *Server) *consolediag.Store {
	t.Helper()
	dir := t.TempDir()
	s.consoleDiag.once.Do(func() {
		s.consoleDiag.store, s.consoleDiag.err = consolediag.Open(dir, consolediag.Options{})
	})
	if s.consoleDiag.err != nil {
		t.Fatal(s.consoleDiag.err)
	}
	t.Cleanup(func() { _ = s.consoleDiag.store.Close() })
	return s.consoleDiag.store
}

const consoleCanary = "ghp_CONSOLEcanary0123456789abcdefghij"

func seedConsole(t *testing.T, s *Server) {
	t.Helper()
	store, err := s.ConsoleDiagnostics()
	if err != nil {
		t.Fatal(err)
	}
	id := consolediag.Identity{Contributor: "Alice", Instance: "inst-a", Session: "sess-1"}
	entries := []consolediag.Entry{
		{RelayStart: "r1", Origin: consolediag.OriginLauncher, Seq: 1, Text: "joining hive"},
		{RelayStart: "r1", Task: "hivecommons/hive#7", Origin: consolediag.OriginRelay, Stream: consolediag.StreamStderr, Seq: 2, Text: "cli failed to start, token " + consoleCanary, Level: "error"},
		{RelayStart: "r1", Task: "hivecommons/hive#7", Origin: consolediag.OriginRelay, Seq: 5, Text: "task revoked"},
	}
	if _, err := store.Ingest(id, entries); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Ingest(consolediag.Identity{Contributor: "bob"}, []consolediag.Entry{{Origin: consolediag.OriginRelay, Text: "bob's line"}}); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleSourceListedAndRoleGated(t *testing.T) {
	s := logTestServer(t, writeHiveLog(t, 1))
	seedConsole(t, s)
	rec := serveLog(s, config.RoleRead, "/api/logs/sources")
	var list logread.SourcesResult
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	last := list.Sources[len(list.Sources)-1]
	if last.Name != consolediag.Source || !last.Available {
		t.Fatalf("console source = %+v", last)
	}
	for _, target := range []string{
		"/api/logs/read?source=contributor-console",
		"/api/logs/read?source=contributor-console&format=text",
		"/api/logs/read?source=contributor-console&download=1&format=jsonl",
	} {
		for _, role := range []string{"", config.RoleRead} {
			rec := serveLog(s, role, target)
			if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "joining hive") {
				t.Fatalf("%s as %q: %d %s", target, role, rec.Code, rec.Body.String())
			}
		}
		if rec := serveLog(s, config.RoleReadWrite, target); rec.Code != http.StatusOK {
			t.Fatalf("%s as read-write: %d %s", target, rec.Code, rec.Body.String())
		}
	}
	readOnly := dashboardAdminMCPProvider{server: s, role: config.RoleRead}
	if _, err := readOnly.Read(context.Background(), adminmcp.ToolLogRead, map[string]any{"source": consolediag.Source}); err == nil {
		t.Fatal("contributor-console log_read must keep the read-write floor through admin MCP")
	}
	if rec := serveLog(s, config.RoleOwner, "/api/logs/read?source=contributor-console&format=html"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad format = %d", rec.Code)
	}
}

// TestConsoleParityAcrossJSONViewDownloadAndMCP: for the same filters the
// JSON read, the text view, the JSONL download and the admin MCP log_read
// return the same records, order, gap markers and redaction.
func TestConsoleParityAcrossJSONViewDownloadAndMCP(t *testing.T) {
	s := logTestServer(t, writeHiveLog(t, 1))
	seedConsole(t, s)
	const query = "source=contributor-console&contributor=alice&task=hivecommons%2Fhive%237&lines=50"

	rec := serveLog(s, config.RoleReadWrite, "/api/logs/read?"+query)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("json Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	var api consolediag.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &api); err != nil {
		t.Fatal(err)
	}
	if api.Status != consolediag.StatusOK || api.LineCount != 2 || api.GapCount != 1 || api.Untrusted != consolediag.UntrustedMarker {
		t.Fatalf("api = %+v", api)
	}
	if strings.Contains(rec.Body.String(), consoleCanary) {
		t.Fatal("canary in JSON read")
	}

	provider := dashboardAdminMCPProvider{server: s, role: config.RoleReadWrite}
	data, err := provider.Read(context.Background(), adminmcp.ToolLogRead, map[string]any{
		"source": consolediag.Source, "contributor": "alice", "task": "hivecommons/hive#7", "lines": float64(50),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(data)
	if strings.Contains(string(raw), consoleCanary) {
		t.Fatal("canary in MCP result")
	}
	var mcp consolediag.Result
	if err := json.Unmarshal(raw, &mcp); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(api.Lines, mcp.Lines) || api.GapCount != mcp.GapCount || api.Status != mcp.Status || !reflect.DeepEqual(api.Redactions, mcp.Redactions) {
		t.Fatalf("MCP differs from the API:\napi %+v\nmcp %+v", api.Lines, mcp.Lines)
	}

	dl := serveLog(s, config.RoleReadWrite, "/api/logs/read?"+query+"&download=1&format=jsonl")
	if dl.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(dl.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("download headers = %v", dl.Header())
	}
	if strings.Contains(dl.Body.String(), consoleCanary) {
		t.Fatal("canary in download")
	}
	sc := bufio.NewScanner(strings.NewReader(dl.Body.String()))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var header consolediag.Header
	var got []consolediag.Line
	for i := 0; sc.Scan(); i++ {
		if i == 0 {
			if err := json.Unmarshal(sc.Bytes(), &header); err != nil {
				t.Fatal(err)
			}
			continue
		}
		var l consolediag.Line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		got = append(got, l)
	}
	if !reflect.DeepEqual(got, api.Lines) {
		t.Fatalf("download differs from the API:\n%+v\n%+v", got, api.Lines)
	}
	if header.Selectors.Contributor != "alice" || header.Selectors.Task != "hivecommons/hive#7" || header.Complete || header.Gaps != 1 || header.Status != consolediag.StatusOK {
		t.Fatalf("download header = %+v", header)
	}

	view := serveLog(s, config.RoleReadWrite, "/api/logs/read?"+query+"&format=text")
	body := view.Body.String()
	if view.Header().Get("Content-Disposition") != "" || !strings.HasPrefix(view.Header().Get("Content-Type"), "text/plain") || view.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("view headers = %v", view.Header())
	}
	for _, want := range []string{"# contributor: alice", "# task: hivecommons/hive#7", "complete: false", "[gap: sequence, 2 line(s) missing]", "task revoked", "UNTRUSTED CONTENT"} {
		if !strings.Contains(body, want) {
			t.Errorf("text view missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, consoleCanary) || strings.Contains(body, "bob's line") || strings.Contains(body, "joining hive") {
		t.Fatalf("text view leaked or ignored the selectors:\n%s", body)
	}
}

func TestConsoleReadReportsDisabledAndUnsupported(t *testing.T) {
	s := logTestServer(t, writeHiveLog(t, 1))
	store, _ := s.ConsoleDiagnostics()
	_ = store.SetSharing("carol", "i1", consolediag.SharingDisabled)
	_ = store.SetSharing("dave", "i1", consolediag.SharingUnsupported)
	for login, want := range map[string]string{"carol": consolediag.StatusSharingDisabled, "dave": consolediag.StatusUnsupportedClient, "erin": consolediag.StatusOK} {
		rec := serveLog(s, config.RoleReadWrite, "/api/logs/read?source=contributor-console&contributor="+login)
		var res consolediag.Result
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		if res.Status != want || res.LineCount != 0 {
			t.Fatalf("%s: status %q, want %q", login, res.Status, want)
		}
	}
}

func TestConsoleReadWithoutStoreIsNotAvailable(t *testing.T) {
	s := &Server{mux: http.NewServeMux(), deps: logTestDeps(t.TempDir())}
	s.consoleDiag.once.Do(func() { s.consoleDiag.err = errTestConsoleStore })
	s.registerLogReadRoutes()
	rec := serveLog(s, config.RoleOwner, "/api/logs/read?source=contributor-console")
	var res consolediag.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Status != consolediag.StatusNotAvailable || res.Reason == "" {
		t.Fatalf("no store = %+v", res)
	}
	if info := s.consoleSourceInfo(); info.Available || info.Reason == "" {
		t.Fatalf("source info = %+v", info)
	}
}

var errTestConsoleStore = errors.New("no store in this test")
