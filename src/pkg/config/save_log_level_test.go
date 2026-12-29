package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// TestSaveRefusalLogsAtWarnLevel pins the level, not just the text, of the
// save-refusal warning (hivecommons/hive#28110).
//
// A refusal logged through the std log package is bridged into slog at INFO
// once slog.SetDefault has run, and INFO is below two gates that exist to
// carry exactly this kind of event: the fleet self-report feed observes only
// WARN+ (pkg/fleetreport/slogfeed, minLevel = slog.LevelWarn) and log_read's
// min_level filter drops everything below warn. A hive that silently stopped
// persisting its config left no warn-level trace of the reason anywhere.
//
// The capture installs a text handler as the default logger; slog.SetDefault
// also routes the std log package through it at INFO, so on the pre-#28110
// code the same refusal arrives here as level=INFO and this test fails.
func TestSaveRefusalLogsAtWarnLevel(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	c := &Config{} // empty project.org: the first validateSaveGuard refusal
	if err := c.validateSaveGuard(); err == nil {
		t.Fatal("validateSaveGuard accepted a config with an empty project.org")
	}

	out := buf.String()
	if !strings.Contains(out, "config.Save() blocked") {
		t.Fatalf("no save-refusal record was logged:\n%s", out)
	}
	if !strings.Contains(out, "level=WARN") {
		t.Fatalf("save refusal is not recorded at WARN; slogfeed and log_read(min_level=warn) cannot see it (#28110):\n%s", out)
	}
}
