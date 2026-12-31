package github

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"
)

// Somebody who labels a pull request for Tide on the forge has it put in line
// for a merge train; the hive's own labels and half an approval ask nothing
// (hivecommons/hive#28920).
func TestAdmitLabelledToTrain(t *testing.T) {
	body := func(sender, label, labels, state string) []byte {
		return []byte(fmt.Sprintf(`{"action":"labeled","label":{"name":%q},"sender":{"login":%q},"repository":{"full_name":"o/r"},"pull_request":{"number":7,"state":%q,"labels":[%s]}}`, label, sender, state, labels))
	}
	const both = `{"name":"lgtm"},{"name":"approved"}`
	for name, tc := range map[string]struct {
		body []byte
		want bool
	}{
		"a person's second label": {body("alice", "approved", both, "open"), true},
		"only one label yet":      {body("alice", "lgtm", `{"name":"lgtm"}`, "open"), false},
		"another label":           {body("alice", "docs", both, "open"), false},
		"the hive's own label":    {body("hive-bot[bot]", "approved", both, "open"), false},
		"already closed":          {body("alice", "approved", both, "closed"), false},
		"already in line":         {body("alice", "approved", both+`,{"name":"`+TrainTideHoldLabel+`"}`, "open"), true},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewClientForTest("http://127.0.0.1:1", "o", []string{"r"}, slog.New(slog.DiscardHandler))
			c.SetAppBotLogin("hive-bot[bot]")
			asked := make(chan string, 1)
			c.SetTrainAdmission(func(_ context.Context, repo string, number int) bool {
				asked <- fmt.Sprintf("%s#%d", repo, number)
				return true
			})
			if got := c.AdmitLabelledToTrain("pull_request", tc.body, WebhookEventResult{}); got != tc.want {
				t.Fatalf("asked = %v, want %v", got, tc.want)
			}
			if !tc.want {
				return
			}
			select {
			case got := <-asked:
				if got != "o/r#7" {
					t.Fatalf("asked for %s, want o/r#7", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the merge engine was not asked")
			}
		})
	}
}
