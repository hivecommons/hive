package dashboard

import (
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/logread"
	"github.com/hivecommons/hive/pkg/consolediag"
)

// consoleDiagDir is where the hub keeps contributor console diagnostics
// (hivecommons/hive#22612). A var so tests point it at a temp dir.
var consoleDiagDir = filepath.Join(defaultContributorsDir, "console-diagnostics")

// consoleDiagRuntime opens the store on first use (a contributor ingest, a
// read, or a log_sources listing), never at start, so the hub does not create
// the directory before anything asks for it.
type consoleDiagRuntime struct {
	once  sync.Once
	store *consolediag.Store
	err   error
}

// ConsoleDiagnostics returns the contributor console diagnostics store, or
// nil with the reason it is unavailable. The authenticated contributor
// transport (#22607) calls Ingest and SetSharing on it with the identity it
// bound to the connection.
func (s *Server) ConsoleDiagnostics() (*consolediag.Store, error) {
	s.consoleDiag.once.Do(func() {
		s.consoleDiag.store, s.consoleDiag.err = consolediag.Open(consoleDiagDir, consolediag.Options{
			Secrets: func() *logread.SecretScrubber {
				return logread.NewSecretScrubber(logread.CollectSecretValues(s.logSecretSources()))
			},
		})
		if s.consoleDiag.err != nil {
			slog.Warn("contributor console diagnostics store unavailable", "err", s.consoleDiag.err)
		}
	})
	return s.consoleDiag.store, s.consoleDiag.err
}

// consoleSourceInfo is the log_sources entry for the contributor console.
func (s *Server) consoleSourceInfo() logread.SourceInfo {
	info := logread.SourceInfo{Name: consolediag.Source, Description: consolediag.SourceDescription}
	if _, err := s.ConsoleDiagnostics(); err != nil {
		// The detailed error (it can name the data path) is logged by
		// ConsoleDiagnostics; log_sources is callable by the read role, so
		// the listing carries only a generic reason.
		info.Reason = "this hive cannot keep contributor console diagnostics; see the hub log"
		return info
	}
	info.Available = true
	return info
}

// parseConsoleQuery adds the contributor-console selectors to a parsed log
// read request.
func parseConsoleQuery(r *http.Request, req logread.Request) (consolediag.Query, string) {
	q := r.URL.Query()
	cq := consolediag.Query{
		Contributor: strings.TrimSpace(q.Get("contributor")),
		Instance:    strings.TrimSpace(q.Get("instance")),
		Session:     strings.TrimSpace(q.Get("session")),
		Task:        strings.TrimSpace(q.Get("task")),
		Lines:       req.Lines,
		Since:       req.Since,
		Until:       req.Until,
		MinLevel:    req.MinLevel,
		Include:     req.Include,
		Exclude:     req.Exclude,
		Cursor:      req.Cursor,
	}
	switch f := q.Get("format"); f {
	case "", "json", "text", "jsonl":
	default:
		return cq, "format must be json, text or jsonl"
	}
	return cq, ""
}

// handleConsoleRead serves source=contributor-console on GET /api/logs/read.
// The dashboard view (format=text), the dashboard download (download=1) and
// the admin MCP log_read (JSON) all come from this one read, behind the same
// read-write gate handleLogRead applied before dispatching here.
func (s *Server) handleConsoleRead(w http.ResponseWriter, r *http.Request, req logread.Request) {
	cq, msg := parseConsoleQuery(r, req)
	if msg != "" {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	var res *consolediag.Result
	if store, err := s.ConsoleDiagnostics(); err != nil {
		res = consolediag.NotAvailable(cq, "this hive cannot keep contributor console diagnostics: "+err.Error(), time.Now())
	} else {
		res = store.Read(cq)
	}
	format := r.URL.Query().Get("format")
	download := r.URL.Query().Get("download") != ""
	if format == "" && download {
		format = "text"
	}
	if format == "" || format == "json" {
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, res)
		return
	}
	header := consolediag.HeaderOf(s.consoleHiveName(), cq, res)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	ext := "log"
	if format == "jsonl" {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		ext = "jsonl"
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	if download {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", consoleDownloadName(cq, ext)))
	}
	if format == "jsonl" {
		_ = consolediag.WriteJSONL(w, header, res)
		return
	}
	_ = consolediag.WriteText(w, header, res)
}

func (s *Server) consoleHiveName() string {
	if s.deps != nil && s.deps.Config != nil {
		if name := strings.TrimSpace(s.deps.Config.Project.Name); name != "" {
			return name
		}
	}
	return ""
}

var unsafeFilenameRE = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func consoleDownloadName(q consolediag.Query, ext string) string {
	parts := []string{"hive-console"}
	for _, p := range []string{q.Contributor, q.Task} {
		if p = strings.Trim(unsafeFilenameRE.ReplaceAllString(p, "_"), "_"); p != "" {
			if len(p) > 64 {
				p = p[:64]
			}
			parts = append(parts, p)
		}
	}
	parts = append(parts, time.Now().UTC().Format("20060102-150405"))
	return strings.Join(parts, "-") + "." + ext
}
