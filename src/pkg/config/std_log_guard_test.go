package config

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Guard: production code logs through the leveled slog default logger, not
// the std log package (hivecommons/hive#28110).
//
// The hive's process logger is slog (logscrub + slogfeed tee, set as the
// default in spoke and hub boot). Since Go 1.21 slog.SetDefault also bridges
// the std log package into that handler — at LevelInfo, whatever the message
// text says. Two consumers key on the level and so never see a std-log line:
// the fleet self-report tracker (pkg/fleetreport/slogfeed observes WARN+
// only) and filtered log reads (the admin MCP log_read tool and the
// dashboard's /api/logs drop records below min_level, and info ranks below
// warn). The loudest casualty was config.Save's own refusal line: a hive
// that had stopped persisting its config showed no warn-level trace of why.
//
// The guard is structural rather than per-site because the bridge cannot
// infer severity: every warning-class std-log call has to become a leveled
// slog call by hand, and only a tree scan keeps the next one from regressing
// to INFO. It lives in pkg/config, home of the persistence refusals that
// made this consequential, because this package is in CI's always-on
// tree-scanning set (ALWAYS_PATTERNS in .github/scripts/affected-go-packages.sh),
// so the scan runs on every PR that changes any package, not only this one.
//
// The fix for a flagged line is mechanical: replace the call with
// slog.Default().Warn/Error/Info (message text unchanged — operators grep
// these strings) on the default logger, as #28110 did for ~50 sites. Extend
// the allowlist below only for a path that genuinely cannot reach the
// leveled logger, and say why in its entry.

// stdLogCallRe matches a std log package Print call. The leading alternation
// keeps selectors like slog.Printf or httplog.Printf (had they existed) from
// matching: `log.` must be preceded by start-of-line or a non-identifier
// character.
var stdLogCallRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.])log\.(Print|Printf|Println)\(`)

// stdLogAllowlist names production files still permitted to use the std log
// package, relative to src/. A listed file must carry its reason here.
var stdLogAllowlist = map[string]string{
	// Pre-logger CLI startup path: both lines fire before any logger exists
	// and the process exits immediately after, so there is no leveled stream
	// for them to miss (#28110 names this exact exception).
	"cmd/hive-admin-mcp/main.go": "configuration/server startup failures that exit the process before a logger exists",
}

// stdLogScanRoots are the production trees the guard walks, relative to src/.
// The nested Crux module (src/crux) runs its own logging conventions
// (crux/logscrub) and is out of scope.
var stdLogScanRoots = []string{"pkg", "cmd", "internal"}

func TestProductionCodeLogsThroughSlogNotStdLog(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	srcRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))

	var violations []string
	for _, dir := range stdLogScanRoots {
		err := filepath.WalkDir(filepath.Join(srcRoot, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				// testdata fixtures (e.g. pkg/tui/testdata/demohive) are not
				// production code.
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, rerr := filepath.Rel(srcRoot, path)
			if rerr != nil {
				return rerr
			}
			rel = filepath.ToSlash(rel)
			if _, allowed := stdLogAllowlist[rel]; allowed {
				return nil
			}
			data, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			for i, line := range strings.Split(string(data), "\n") {
				trimmed := strings.TrimSpace(line)
				// A pure comment line cannot be a call; it may quote one.
				if strings.HasPrefix(trimmed, "//") {
					continue
				}
				if stdLogCallRe.MatchString(line) {
					violations = append(violations, rel+":"+strconv.Itoa(i+1)+": "+trimmed)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}

	if len(violations) > 0 {
		t.Fatalf("production code uses the std log package, which slog bridges at INFO — invisible to slogfeed (WARN+) and log_read(min_level=warn) (#28110):\n\t%s\n"+
			"Replace each call with slog.Default().Warn/Error/Info on the default logger, keeping the message text unchanged, or add the file to stdLogAllowlist with a reason.",
			strings.Join(violations, "\n\t"))
	}
}
