package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func TestHandleContributeRuns_Rework(t *testing.T) {
	path := filepath.Join(t.TempDir(), taskRunLogFileName)
	s := &Server{authToken: "secret", contributeHub: &ContributeWSHub{taskRunLogFile: path}}
	now := time.Now().UTC()
	run := func(id, user string, age time.Duration) TaskRunRecord {
		return TaskRunRecord{TaskID: id, Username: user, TS: now.Add(-age).Format(time.RFC3339), Outcome: outcomeFailed, PaneTail: []string{id + " terminal output"}}
	}
	fix := func(id, user string, age time.Duration, push string, prs ...string) TaskRunRecord {
		r := run(id, user, age)
		r.Kind, r.FixPush, r.FixPRs = taskKindFixPR, push, prs
		return r
	}
	pushed := fix("pushed", "Alice", 2*time.Hour, fixPushPushed, "org/one#10", "org/two#20")
	notPushed := fix("not-pushed", "alice", 4*time.Hour, fixPushNone, "org/one#30")
	unknown := fix("unknown", "alice", 48*time.Hour, "", "org/one#40")
	writeLog := func(path string, rows ...TaskRunRecord) {
		t.Helper()
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		for _, row := range rows {
			if err := enc.Encode(row); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeLog(path, run("older-issue", "alice", 3*time.Hour), run("latest-issue", "alice", time.Hour),
		run("expired-issue", "alice", 8*24*time.Hour))
	writeLog(filepath.Join(filepath.Dir(path), fixTaskRunLogFileName), unknown, notPushed, pushed,
		fix("other-contributor", "bob", time.Minute, fixPushPushed, "org/one#99"))

	serve := func(query, role string, wantIDs ...string) []TaskRunRecord {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/contribute/runs?username=ALICE"+query, nil)
		req.Header.Set("X-Hive-Role", role)
		w := httptest.NewRecorder()
		s.handleContributeRuns(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("run history: %d %s", w.Code, w.Body.String())
		}
		var got struct {
			Returned        int             `json:"returned"`
			PaneTailVisible bool            `json:"pane_tail_visible"`
			Runs            []TaskRunRecord `json:"runs"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range got.Runs {
			ids = append(ids, r.TaskID)
			if role == "" && r.PaneTail != nil {
				t.Errorf("anonymous viewer got pane output for %s", r.TaskID)
			}
			if role == config.RoleOwner && !slices.Equal(r.PaneTail, []string{r.TaskID + " terminal output"}) {
				t.Errorf("owner pane for %s = %v", r.TaskID, r.PaneTail)
			}
		}
		if got.PaneTailVisible != (role == config.RoleOwner) {
			t.Errorf("pane visibility = %v for role %q", got.PaneTailVisible, role)
		}
		if got.Returned != len(wantIDs) || !slices.Equal(ids, wantIDs) {
			t.Fatalf("returned %d runs %v, want %v", got.Returned, ids, wantIDs)
		}
		if role == "" && bytes.Contains(w.Body.Bytes(), []byte(`"pane_tail"`)) {
			t.Error("anonymous response contains pane_tail")
		}
		return got.Runs
	}

	rows := serve("", "", "latest-issue", "pushed", "older-issue", "not-pushed", "unknown")
	for i, want := range []TaskRunRecord{{}, pushed, {}, notPushed, unknown} {
		got := rows[i]
		if got.Kind != want.Kind || got.FixPush != want.FixPush || !slices.Equal(got.FixPRs, want.FixPRs) {
			t.Errorf("%s metadata: got %q %q %v, want %q %q %v", got.TaskID, got.Kind, got.FixPush, got.FixPRs, want.Kind, want.FixPush, want.FixPRs)
		}
	}
	serve("&days=1", "", "latest-issue", "pushed", "older-issue", "not-pushed")
	serve("&days=1&limit=2", config.RoleOwner, "latest-issue", "pushed")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	serve("&days=1", "", "pushed", "not-pushed")
}
