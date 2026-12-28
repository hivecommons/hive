package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// The simple workflow has no failure cooldown: an issue whose worker turns are
// spent is kept back until something changes, so its row must not promise a
// time. Observed 2026-12-28 on hivecommons/hive#27684 (hive v6).
func TestSpentIssueTurnsAreNotShownAsAFailureCooldown(t *testing.T) {
	s, hub, it := issueFindingServer(t, &stallFallbackGH{})
	const key = "myorg/repo1#7"
	issue := map[string]any{"number": float64(7), "title": "x"}
	status := statusWith(it.Repo, issue)
	s.UpdateStatus(status)
	now := time.Now()
	hub.completedMu.Lock()
	hub.failedTasks[key] = now.Add(-15 * time.Minute)
	hub.completedMu.Unlock()
	s.stageStore.SetReworkRequeue(stagelabels.Key(it.Repo, 7), stagelabels.ReworkRequeue{Count: config.SimpleWorkflowMaxIssueTurns, At: now.Add(-15 * time.Minute), PushChecked: true})

	ladder := hub.newAdmissionLadder(now, status.Repos)
	w := ladder.classifyIssue(status.Repos[0], issue, worksource.Ref{Repo: it.Repo, Number: 7}).withheld
	if w == nil || w.Reason != withheldReasonFailureCooldown {
		t.Fatalf("withheld = %+v, want the spent issue kept back", w)
	}
	const want = "Worker turns are spent: no worker is offered this until something changes or a person decides"
	if w.CooldownUntil != "" || w.Detail != want {
		t.Fatalf("spent issue: cooldown_until=%q detail=%q, want no time and %q", w.CooldownUntil, w.Detail, want)
	}
	if got := withheldShortPhrase(*w); got != "worker turns spent" {
		t.Fatalf("short = %q, want %q", got, "worker turns spent")
	}
}
