package hub

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// A manual upgrade's history row names who asked for it, and a second request
// while that upgrade is still open neither adds a row nor changes the name.
func TestManualUpgradeHistoryNamesRequester(t *testing.T) {
	s, _ := scheduleActionFixture(t, AutoUpgradeModeDaily, 12)
	click := func(user string) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleUpgradeHive(rec, manualUpgradeReq(scheduleActionHive, user))
		if rec.Code != http.StatusOK {
			t.Fatalf("manual upgrade by %s: %d %s", user, rec.Code, rec.Body)
		}
	}

	click("alice")
	row, ok := s.upgradeHistory.open(scheduleActionHive)
	if !ok || row.Trigger != spoke.UpgradeTriggerManual {
		t.Fatalf("no open manual row: ok=%v row=%+v", ok, row)
	}
	if row.StartedBy != "alice" {
		t.Fatalf("manual upgrade history row: StartedBy = %q, want \"alice\"", row.StartedBy)
	}

	h := loadSaaSHive(scheduleActionHive)
	h.Owner = "bob"
	if err := saveSaaSHive(h); err != nil {
		t.Fatal(err)
	}
	click("bob")
	rows := s.upgradeHistory.recent(scheduleActionHive)
	if len(rows) != 1 || !rows[0].Open() || rows[0].StartedBy != "alice" {
		t.Fatalf("second request must keep the one open row and its name, got %+v", rows)
	}

	// A request made while a scheduled attempt is open leaves that row alone.
	s.upgradeHistory.end(scheduleActionHive, spoke.UpgradeOutcomeDone, "", "", "", time.Now())
	s.upgradeHistory.start(scheduleActionHive, "ccccccc", scheduleTargetA, spoke.UpgradeTriggerScheduled, time.Now())
	click("bob")
	row, ok = s.upgradeHistory.open(scheduleActionHive)
	if !ok || row.Trigger != spoke.UpgradeTriggerScheduled || row.StartedBy != "" {
		t.Fatalf("open scheduled row changed: ok=%v row=%+v", ok, row)
	}
}

func TestUpgradeHistoryManualRequesterRendering(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	parts := []string{
		"const assert = require('node:assert/strict');",
		"function esc(s) { return String(s || ''); }",
		"function escAttr(s) { return esc(s); }",
	}
	for _, name := range []string{"UPGRADE_PROGRESS_LABELS", "UPGRADE_HISTORY_MAX_ROWS"} {
		parts = append(parts, extractHubJSVar(t, dashboardHTML, name)+";")
	}
	for _, name := range []string{"upgradeProgressLabel", "renderUpgradeHistory"} {
		parts = append(parts, jsFunc(t, name))
	}
	parts = append(parts, `
const manual = {trigger: 'manual', outcome: 'done', target: 'abc1234', startedBy: 'alice', endedAt: '2026-12-27T12:53:05Z'};
const early = {trigger: 'scheduled', outcome: 'done', target: 'abc1234', startedBy: 'bob', endedAt: '2026-12-27T12:53:05Z'};
const manualHTML = renderUpgradeHistory({upgradeHistory: [manual]}, true);
assert.ok(manualHTML.includes('requested by alice'), 'manual row does not say who requested it');
assert.ok(!manualHTML.includes('started early'), 'manual row says started early');
assert.ok(renderUpgradeHistory({upgradeHistory: [early]}, true).includes('started early by bob'), 'early-start wording changed');
assert.equal(renderUpgradeHistory({upgradeHistory: [manual]}), '', 'a finished manual upgrade must not add a history badge');
assert.ok(renderUpgradeHistory({upgradeHistory: [early]}).includes('history'), 'early-start badge is gone');
`)
	if out, err := exec.Command(node, "-e", strings.Join(parts, "\n")).CombinedOutput(); err != nil {
		t.Fatalf("manual requester rendering failed: %v\n%s", err, out)
	}
}
