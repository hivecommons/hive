package github

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine/stageenginetest"
)

// hivecommons/hive#29023: a relay's PR the hive held as a duplicate of the
// PR that merged is closed with a comment after the grace window when
// supersession_sweep.close_held_duplicate_prs is on, and never without it
// (the #29035 review: the setting, not the hold, decides the close).
func TestSupersessionSettlesHeldDuplicateOfRelay(t *testing.T) {
	body := graceNoticeBody(t)
	old := time.Now().Add(-25 * time.Hour)
	for _, tc := range []struct {
		name       string
		winner     int
		labels     []string
		closeHeld  bool
		wantClosed int
	}{
		{"held behind the merged PR", 22, []string{"size/S", "author/clanker"}, true, 1},
		{"the setting off", 22, []string{"size/S", "author/clanker"}, false, 0},
		{"held behind another PR", 21, []string{"size/S", "author/clanker"}, true, 0},
		{"a person's PR", 22, []string{"size/S", "author/human"}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, obs := supersessionSweepServer(t, autoCloseOrg, autoCloseRepo, autoClosePRs(supersessionPRFixture{
				Author:   "relay-user",
				Labels:   tc.labels,
				Comments: []supersessionCommentFixture{noticeComment(body, old)},
			}), []supersessionIssueFixture{{Number: 3, State: "closed", GraphQLCloserPR: 22}})
			defer server.Close()
			c := newTestClient(t, server, autoCloseOrg, []string{autoCloseRepo})
			c.SetAppBotLogin(autoCloseBot)
			c.SetStageFactSink(&stageenginetest.Recorder{})
			c.relayKnown = func(login string) bool { return login == "relay-user" }
			if _, err := c.SweepSupersededOpenPRs(context.Background(), SupersessionSweepOptions{
				ACMMLevelForRepo:      func(string) int { return acmmLevelAutonomous },
				DuplicateHeldBy:       func(string, int) int { return tc.winner },
				CloseHeldDuplicatePRs: tc.closeHeld,
			}); err != nil {
				t.Fatalf("SweepSupersededOpenPRs: %v", err)
			}
			if len(obs.closed) != tc.wantClosed {
				t.Fatalf("closed = %v, want %d", obs.closed, tc.wantClosed)
			}
		})
	}
}
