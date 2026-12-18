package kubejob

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadTailKeepsLastWholeLines(t *testing.T) {
	in := strings.Repeat("0123456789\n", 50) + `{"type":"result","result":"done"}` + "\n"
	got, err := readTail(strings.NewReader(in), 64)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 64 || !strings.HasSuffix(string(got), `{"type":"result","result":"done"}`+"\n") {
		t.Errorf("readTail = %q, want the result record within 64 bytes", got)
	}
	if !strings.HasPrefix(string(got), "0123456789\n") && !strings.HasPrefix(string(got), "{") {
		t.Errorf("readTail = %q, want it to start on a whole line", got)
	}
	short, _ := readTail(strings.NewReader("a\nb\n"), 64)
	if string(short) != "a\nb\n" {
		t.Errorf("readTail short = %q, want unchanged", short)
	}
}

// A stream-json log past maxLogBytes keeps its final result record
// (hivecommons/hive#22527): podLog reads the tail, not limitBytes' head.
func TestPodLogKeepsTailPastCap(t *testing.T) {
	line := strings.Repeat("x", 1023) + "\n"
	n := maxLogBytes/len(line) + 100
	result := `{"type":"result","result":"final answer"}` + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("limitBytes") {
			t.Errorf("podLog sent limitBytes, which keeps the head")
		}
		for i := 0; i < n; i++ {
			_, _ = w.Write([]byte(line))
		}
		_, _ = w.Write([]byte(result))
	}))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	got := l.podLog(context.Background(), "hive", "p")
	if len(got) > maxLogBytes {
		t.Errorf("podLog len = %d, want <= %d", len(got), maxLogBytes)
	}
	if !strings.HasSuffix(got, result) {
		t.Errorf("podLog lost the final result record")
	}
	if !strings.HasPrefix(got, line) {
		t.Errorf("podLog should start on a whole line")
	}
}
