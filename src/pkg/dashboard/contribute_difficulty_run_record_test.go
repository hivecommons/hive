package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// contribute_difficulty_run_record_test.go - hivecommons/hive#27901: a relay
// that routes its model by task difficulty reports the level it rated the
// task at and the model its map picked on the terminal frames; the hub books
// both on the run record so a reviewer sees why a run used its model.

func TestDifficultyFieldsBookedOnRunRecord(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame WSMessage
	}{
		{"completed", WSMessage{Type: "task_complete", Result: "completed", DifficultyLevel: "complex", DifficultyModel: "big-model"}},
		{"failed", WSMessage{Type: "task_failed", Reason: "tests failed", DifficultyLevel: "simple", DifficultyModel: "small-model"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := scratchRunLog(t)
			s, ts := setupWSTest(t)
			user := "difficultyrun"
			conn, reg := authWithModelSource(t, s, ts, user, modelSourceRouterAlias, "gpt-6.1-terra")
			holder := mustConn(t, s.contributeHub, reg["contributor_id"])
			holder.mu.Lock()
			holder.currentTask = &WSTaskAssign{TaskID: "t-difficulty", Kind: "issue", Repo: "acme/widgets", Number: 1}
			holder.mu.Unlock()
			frame := tc.frame
			frame.TaskID = "t-difficulty"
			if err := conn.WriteJSON(frame); err != nil {
				t.Fatalf("%s: send %s: %v", tc.name, frame.Type, err)
			}
			var rec *TaskRunRecord
			waitFor(t, func() bool {
				recs, err := readTaskRunsForUser(path, user, time.Hour, 10)
				if err != nil {
					return false
				}
				for i := range recs {
					if recs[i].TaskID == "t-difficulty" {
						rec = &recs[i]
						return true
					}
				}
				return false
			}, "difficulty run record")
			if rec.DifficultyLevel != tc.frame.DifficultyLevel || rec.DifficultyModel != tc.frame.DifficultyModel {
				t.Fatalf("%s: booked difficulty = %q/%q, want %q/%q", tc.name,
					rec.DifficultyLevel, rec.DifficultyModel, tc.frame.DifficultyLevel, tc.frame.DifficultyModel)
			}
			settleReadLoop(t, conn)
			conn.Close()
			ts.Close()
		})
	}
}

// The fields are additive: a record written before they existed (or by a
// relay that does not route by difficulty) round-trips without them and a
// legacy reader never sees them.
func TestDifficultyRunRecordRoundTrip(t *testing.T) {
	in := TaskRunRecord{Model: "m", DifficultyLevel: "medium", DifficultyModel: "mid-model"}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out TaskRunRecord
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.DifficultyLevel != "medium" || out.DifficultyModel != "mid-model" {
		t.Errorf("round trip = %q/%q", out.DifficultyLevel, out.DifficultyModel)
	}
	legacy, _ := json.Marshal(TaskRunRecord{Model: "m"})
	if strings.Contains(string(legacy), "difficulty_") {
		t.Errorf("legacy record gained fields: %s", legacy)
	}
}
