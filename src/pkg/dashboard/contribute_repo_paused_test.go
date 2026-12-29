package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// A paused repository gets no relay hand-out, even while the status payload
// still lists its issues (a webhook re-read adds them between enumerations).
func TestPausedRepoIssuesAreNotHandedToRelays(t *testing.T) {
	hub, s := withheldHub(t, nil)
	s.statusMu.Lock()
	s.status.Repos = append(s.status.Repos, FrontendRepo{
		Name: "dakota-iso",
		Full: "projectbluefin/dakota-iso",
		ActionableIssues: []any{map[string]any{
			"number": float64(800),
			"title":  "iso work",
			"url":    "https://github.com/projectbluefin/dakota-iso/issues/800",
			"author": "someone",
		}},
	})
	s.statusMu.Unlock()
	s.deps.Config.Project.PausedRepos = []config.RepoPause{{Repo: "projectbluefin/dakota"}}

	got := queueNumbers(hub.ReadyQueue(readyQueueDefaultLimit))
	if len(got) != 1 || got[0] != 800 {
		t.Fatal("the Ready queue still offers a paused repository")
	}
	assertAssigns(t, hub, 800)
}
