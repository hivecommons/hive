package dashboard

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// hivecommons/hive#20604: the dashboard renders clanker MTTR and rework on
// the leaderboard and the contributor cards, with the sample size and a
// "low sample" hint under five, and the hub page renders the same columns.
func TestClankerStatsRendering(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"${contributorClankerStatsBadge(c)}",
		"clankerStatsCell(e.clanker_stats, 'mttr')",
		"clankerStatsCell(e.clanker_stats, 'rework')",
		"data.clanker_stats",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	hub, err := os.ReadFile("../hub/static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"clankerStatCell(e.clanker_stats, 'mttr')", "clankerStatCell(e.clanker_stats, 'rework')", "(low sample)"} {
		if !strings.Contains(string(hub), want) {
			t.Errorf("hub page missing %q", want)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: clanker stats rendering was NOT executed")
	}
	js := jsFunctionBody(t, html, "function esc(s)") + "\nconst CLANKER_LOW_SAMPLE_N = 5;\n" +
		jsFunctionBody(t, html, "function clankerDuration(sec)") + "\n" +
		jsFunctionBody(t, html, "function clankerWindowText(w, kind)") + "\n" +
		jsFunctionBody(t, html, "function clankerStatsCell(st, kind)") + "\n" +
		jsFunctionBody(t, html, "function contributorClankerStatsBadge(c)") + `
function assert(ok, message) { if (!ok) throw new Error(message); }
assert(clankerStatsCell(null, 'mttr').includes('n/a'), 'missing stats must render n/a');
assert(contributorClankerStatsBadge({}) === '', 'no stats, no badge');
const st = {
  all_time: {n: 3, mttr_median_s: 5400, rework_n: 3, rework_mean: 1.33, rework_median: 1, rework_ci: 3, rework_review: 1, closed: 2},
  last_30d: {n: 6, mttr_median_s: 7200, rework_n: 6, rework_mean: 0.5, rework_median: 0, rework_ci: 2, rework_review: 1},
  rework_since: '2026-11-30T00:00:00Z',
  prs: [{repo: 'acme/widget', pr: 9, state: 'merged', mttr_s: 3600, rework_ci: 1, rework_review: 0, rework_tracked: true},
        {repo: '"<img>', pr: 2, state: 'closed', rework_tracked: false}],
};
const mttr = clankerStatsCell(st, 'mttr');
assert(mttr.includes('1.5h n=3 (low sample)'), mttr);
assert(mttr.includes('30d: 2h n=6') && !mttr.includes('n=6 (low sample)'), mttr);
const rework = clankerStatsCell(st, 'rework');
assert(rework.includes('mean 1.33 / median 1 (CI 3, review 1) n=3 (low sample)'), rework);
const badge = contributorClankerStatsBadge({clanker_stats: st});
assert(badge.includes('MTTR 1.5h n=3 (low sample)') && badge.includes('Closed 2'), badge);
assert(badge.includes('acme/widget#9 merged in 1h'), badge);
assert(!badge.includes('<img>'), 'unescaped PR repo: ' + badge);
assert(clankerDuration(59) === '1m' && clankerDuration(3 * 86400) === '3d', 'duration format');
`
	if out, err := exec.Command(node, "-e", js).CombinedOutput(); err != nil {
		t.Fatalf("clanker stats rendering failed: %v\n%s", err, out)
	}
}
