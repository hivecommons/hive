package adminmcp

import (
	"net/url"
	"strings"
	"testing"
)

// TestLogReadPathCarriesConsoleSelectors: the contributor-console selectors
// (#22612) reach GET /api/logs/read unchanged, so log_read and the dashboard
// read the same records.
func TestLogReadPathCarriesConsoleSelectors(t *testing.T) {
	path, err := LogReadPath(ToolLogRead, map[string]any{
		"source": "contributor-console", "contributor": "alice", "instance": "inst-a",
		"session": "sess-1", "task": "hivecommons/hive#7", "lines": float64(20),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := strings.CutPrefix(path, "/api/logs/read?")
	if !ok {
		t.Fatalf("path = %q", path)
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"source": "contributor-console", "contributor": "alice", "instance": "inst-a", "session": "sess-1", "task": "hivecommons/hive#7", "lines": "20"} {
		if q.Get(key) != want {
			t.Errorf("%s = %q, want %q", key, q.Get(key), want)
		}
	}
	props := logReadSchema()
	for _, key := range []string{"contributor", "instance", "session", "task"} {
		if _, ok := props[key]; !ok {
			t.Errorf("log_read schema missing %q", key)
		}
	}
}
