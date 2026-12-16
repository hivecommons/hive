package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDecideRefTarget(t *testing.T) {
	for in, want := range map[string][3]any{
		"hivecommons/hive#15126":                           {"hivecommons", "hive", 15126},
		"https://github.com/hivecommons/hive/issues/15126": {"hivecommons", "hive", 15126},
		"https://github.com/hivecommons/hive/pull/42":      {"hivecommons", "hive", 42},
	} {
		owner, repo, number, err := decideRefTarget(strings.Fields(in))
		if err != nil || owner != want[0] || repo != want[1] || number != want[2] {
			t.Fatalf("%q → %s/%s#%d, %v (want %v)", in, owner, repo, number, err, want)
		}
	}
	if owner, repo, number, err := decideRefTarget([]string{"hivecommons/hive", "42"}); err != nil || owner != "hivecommons" || repo != "hive" || number != 42 {
		t.Fatalf("two-arg form: %s/%s#%d %v", owner, repo, number, err)
	}
	for _, bad := range []string{"hive#1", "o/r#0", "o/r", "o/r#x", "o/r/n#1"} {
		if _, _, _, err := decideRefTarget([]string{bad}); err == nil {
			t.Fatalf("%q accepted", bad)
		} else if ExitCode(err) != ExitUsage {
			t.Fatalf("%q: exit=%d want usage", bad, ExitCode(err))
		}
	}
}

// TestDecideCommandPostsToDelegatedRoute: the command is a transport for the
// dashboard's own route — same path, same body fields the dashboard sends,
// and nothing the server would not see from the browser.
func TestDecideCommandPostsToDelegatedRoute(t *testing.T) {
	var got map[string]any
	var method, path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		got = nil // a body-less request must not inherit the previous request's fields
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"o/r#7@1","repo":"o/r","number":7,"type":"issue","status":"running","requester":"alice","started_at":"2026-12-15T00:00:00Z"}`)
	}))
	defer server.Close()

	out, _, err := execute(t, server, "", "decide", "o/r#7", "--type", "issue", "--reason", "needs decision",
		"--force", "--no-merge", "--prs", "10,11", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost || path != "/api/repos/o/r/items/7/decide-delegated" {
		t.Fatalf("request = %s %s", method, path)
	}
	if got["type"] != "issue" || got["reason"] != "needs decision" || got["force"] != true || got["no_merge"] != true {
		t.Fatalf("body = %#v", got)
	}
	if prs, ok := got["prs"].([]any); !ok || len(prs) != 2 || prs[0] != float64(10) || prs[1] != float64(11) {
		t.Fatalf("prs = %#v", got["prs"])
	}
	if !strings.Contains(out, `"status": "running"`) {
		t.Fatalf("stdout = %q", out)
	}

	// Omitted flags are omitted from the body, as the dashboard omits them.
	out, _, err = execute(t, server, "", "decide", "https://github.com/o/r/pull/7")
	if err != nil {
		t.Fatal(err)
	}
	if got["force"] != nil || got["no_merge"] != nil || got["prs"] != nil || got["reason"] != nil {
		t.Fatalf("body with default flags = %#v", got)
	}
	if !strings.Contains(out, "running") {
		t.Fatalf("table stdout = %q", out)
	}
}

// TestDecideCommandSurfacesRefusals: the server's own 401/403 reach the
// operator with the lane they can act on; the command adds no bypass.
func TestDecideCommandSurfacesRefusals(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   string
		exit   int
	}{
		{http.StatusUnauthorized, `{"error":"GitHub user session required to delegate a decision"}`, "hivectl login", ExitAuth},
		{http.StatusForbidden, `{"error":"delegated decisions are disabled (decisions.delegate.enabled, or decisions.delegate.repos.<repo>.enabled for this repository)"}`, "same gate", ExitAuth},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		}))
		_, _, err := execute(t, server, "", "decide", "o/r#7")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("HTTP %d: err = %v, want %q in it", tc.status, err, tc.want)
		}
		if ExitCode(err) != tc.exit {
			t.Fatalf("HTTP %d: exit = %d want %d", tc.status, ExitCode(err), tc.exit)
		}
		server.Close()
	}
}

// TestDecideCommandConflictWithoutWait: a 409 answers with the running job;
// the command prints it and says --wait follows it, like `claim` prints a
// held claim.
func TestDecideCommandConflictWithoutWait(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"id":"o/r#7@1","repo":"o/r","number":7,"status":"running","requester":"bob"}`)
	}))
	defer server.Close()

	out, _, err := execute(t, server, "", "decide", "o/r#7")
	if err == nil || !strings.Contains(err.Error(), "already running") || !strings.Contains(err.Error(), "--wait") {
		t.Fatalf("err = %v", err)
	}
	if ExitCode(err) != ExitAPI {
		t.Fatalf("exit = %d want %d", ExitCode(err), ExitAPI)
	}
	if !strings.Contains(out, "running") {
		t.Fatalf("running job not printed: %q", out)
	}
}

// TestDecideCommandWaitPollsToDone: --wait reads the status endpoint until
// the job leaves running, then reports the outcome; a 409 is followed the
// same way a fresh 202 is.
func TestDecideCommandWaitPollsToDone(t *testing.T) {
	oldInterval := decidePollInterval
	decidePollInterval = 5 * time.Millisecond
	t.Cleanup(func() { decidePollInterval = oldInterval })

	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"id":"o/r#7@1","repo":"o/r","number":7,"type":"pr","status":"running","requester":"bob"}`)
			return
		}
		if reads.Add(1) == 1 {
			io.WriteString(w, `{"id":"o/r#7@1","repo":"o/r","number":7,"type":"pr","status":"running","requester":"bob"}`)
			return
		}
		io.WriteString(w, `{"id":"o/r#7@1","repo":"o/r","number":7,"type":"pr","status":"done","requester":"bob","decision":{"verdict":"approve","rule":"small-low-risk","text":"approve"},"notes":["posted /hive decision with the delegated marker"],"items":[{"number":10,"status":"done","decision":{"verdict":"approve","rule":"small-low-risk"}}]}`)
	}))
	defer server.Close()

	out, _, err := execute(t, server, "", "decide", "o/r#7", "--wait", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	if reads.Load() < 2 {
		t.Fatalf("status read %d times, want at least 2", reads.Load())
	}
	for _, want := range []string{`"status": "done"`, `"verdict": "approve"`, `"number": 10`} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %s: %q", want, out)
		}
	}
}

// TestDecideCommandWaitFailedJob: a failed job is a non-zero exit carrying
// the job's error, so scripts can tell the outcomes apart.
func TestDecideCommandWaitFailedJob(t *testing.T) {
	oldInterval := decidePollInterval
	decidePollInterval = 5 * time.Millisecond
	t.Cleanup(func() { decidePollInterval = oldInterval })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"o/r#7@1","repo":"o/r","number":7,"status":"failed","error":"reading o/r#7: boom"}`)
	}))
	defer server.Close()

	out, _, err := execute(t, server, "", "decide", "o/r#7", "--wait")
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if ExitCode(err) != ExitFailure {
		t.Fatalf("exit = %d want %d", ExitCode(err), ExitFailure)
	}
	if !strings.Contains(out, "failed") {
		t.Fatalf("failed job not printed: %q", out)
	}
}

// TestDecideCommandWaitBound: --max-wait bounds the polling; a job that never
// finishes is reported as still running, not followed forever.
func TestDecideCommandWaitBound(t *testing.T) {
	oldInterval := decidePollInterval
	decidePollInterval = 5 * time.Millisecond
	t.Cleanup(func() { decidePollInterval = oldInterval })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"o/r#7@1","repo":"o/r","number":7,"status":"running"}`)
	}))
	defer server.Close()

	_, _, err := execute(t, server, "", "decide", "o/r#7", "--wait", "--max-wait", "10ms")
	if err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("err = %v", err)
	}
	if ExitCode(err) != ExitFailure {
		t.Fatalf("exit = %d want %d", ExitCode(err), ExitFailure)
	}
}

// TestDecideCommandStatusReadsOnly: --status reads the latest job (in memory
// or from the ledger) and never posts.
func TestDecideCommandStatusReadsOnly(t *testing.T) {
	var method, path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"o/r#7@1","repo":"o/r","number":7,"status":"done","from_ledger":true,"requester":"alice"}`)
	}))
	defer server.Close()

	out, _, err := execute(t, server, "", "decide", "o/r#7", "--status", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodGet || path != "/api/repos/o/r/items/7/decide-delegated" {
		t.Fatalf("request = %s %s", method, path)
	}
	if !strings.Contains(out, `"from_ledger": true`) {
		t.Fatalf("stdout = %q", out)
	}
}

// TestDecideCommandTablePrintsFanOut: an issue job that decided each nested
// pull request prints one row per outcome.
func TestDecideCommandTablePrintsFanOut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"o/r#7@1","repo":"o/r","number":7,"type":"issue","status":"done","requester":"alice",
			"decision":null,"items":[{"number":10,"status":"done","decision":{"verdict":"approve","rule":"small-low-risk"}},{"number":11,"status":"failed","error":"boom"}]}`)
	}))
	defer server.Close()

	out, _, err := execute(t, server, "", "decide", "o/r#7", "--status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"NUMBER", "10", "11", "approve", "small-low-risk", "failed", "boom"} {
		if !strings.Contains(out, want) {
			t.Fatalf("table missing %q: %q", want, out)
		}
	}
}

// TestDecideCommandStatusMissing: a 404 from the status endpoint is the
// server's "no delegated decision for this item", not a client failure.
func TestDecideCommandStatusMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"no delegated decision for this item"}`)
	}))
	defer server.Close()

	_, _, err := execute(t, server, "", "decide", "o/r#7", "--status")
	if err == nil || !strings.Contains(err.Error(), "no delegated decision") {
		t.Fatalf("err = %v", err)
	}
	if ExitCode(err) != ExitAPI {
		t.Fatalf("exit = %d want %d", ExitCode(err), ExitAPI)
	}
}
