package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// rankingsClankerMarker opens the block of clanker MTTR / rework helpers the
// public Rankings renderer uses; the block ends where lbRow begins.
const rankingsClankerMarker = "// ── Clanker MTTR and rework on the Rankings (#20604)"

// rankingsClankerBlock returns the shipped helper block (constants plus
// functions) so a test runs the real source, not a copy of it.
func rankingsClankerBlock(t *testing.T, page string) string {
	t.Helper()
	start := strings.Index(page, rankingsClankerMarker)
	if start < 0 {
		t.Fatalf("rendered page has no %q block", rankingsClankerMarker)
	}
	end := strings.Index(page[start:], "function lbRow(e,rank){")
	if end < 0 {
		t.Fatal("clanker helper block is not followed by lbRow")
	}
	return page[start : start+end]
}

// rankingsReflowBlock returns the body of the Rankings narrow-width media block.
func rankingsReflowBlock(t *testing.T, page string) string {
	t.Helper()
	const open = "@media(max-width:1100px){\n"
	start := strings.Index(page, open)
	if start < 0 {
		t.Fatal("contribute page has no @media(max-width:1100px) Rankings block")
	}
	end := strings.Index(page[start:], "\n}\n")
	if end < 0 {
		t.Fatal("unterminated @media(max-width:1100px) block")
	}
	return page[start+len(open) : start+end]
}

// hivecommons/hive#20604: the public contribute Rankings carry the clanker
// MTTR and Rework columns after Abandoned, reflow them onto their own line on
// narrow screens, and read only the public aggregates.
func TestContributeRankingsClankerColumnsSource(t *testing.T) {
	landing := renderContributePage(t)
	for _, want := range []string{
		"sortable.header('mttr','MTTR')",
		"sortable.header('rework','Rework')",
		"lbClankerCell(e.clanker_stats,'mttr')",
		"lbClankerCell(e.clanker_stats,'rework')",
		"grid-template-columns:56px minmax(0,1fr) 120px 70px 70px 80px 72px 90px 76px 76px",
		".lb-row>:nth-child(9){grid-column:1/3;grid-row:4;text-align:left}",
		".lb-row>:nth-child(10){grid-column:3/-1;grid-row:4}",
	} {
		if !strings.Contains(landing, want) {
			t.Errorf("contribute page missing %q", want)
		}
	}
	// The reflow must be inside the narrow-width media block, so a phone never
	// gets the ten-track desktop row (which would scroll sideways).
	block := rankingsReflowBlock(t, landing)
	for _, want := range []string{
		"#leaderboard-list .lb-row{grid-template-columns:2.1rem minmax(0,1fr) 3.2rem 3.2rem 3.4rem;",
		"#leaderboard-list .lb-row>:nth-child(10){grid-column:3/-1;grid-row:4}",
		// The header labels must shrink wherever the narrow tracks apply,
		// not only under 600px, or "Findings" spills out of 3.4rem.
		"#leaderboard-list .lb-head .lb-stat,#leaderboard-list .lb-head .lb-rank{font-size:var(--fs-2xs)}",
		// The MTTR cell is narrow on a phone: the hint must be free to wrap.
		"#leaderboard-list .lb-clanker{white-space:normal}",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("Rankings reflow block missing %q", want)
		}
	}
	// The Team leagues rows share .lb-row with four children; an unscoped rule
	// in the 1100px block would reflow them on tablets too (#20697).
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, ".lb") {
			t.Errorf("unscoped rule in the Rankings reflow block: %q", line)
		}
	}
	// Privacy: the public renderer never touches the per-PR rows the
	// authenticated contributors API carries.
	renderer := rankingsClankerBlock(t, landing) +
		extractJSFunc(t, landing, "function lbRow(e,rank){") +
		extractJSFunc(t, landing, "function renderLeaderboard(contribs){")
	for _, leak := range []string{".prs", "rework_tracked", "mttr_s)", "pr.repo", "/api/contributors"} {
		if strings.Contains(renderer, leak) {
			t.Errorf("public Rankings renderer references per-PR data %q", leak)
		}
	}
}

func TestContributeRankingsClankerColumnsRender(t *testing.T) {
	landing := renderContributePage(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: Rankings clanker cells were NOT executed")
	}
	script := `
const assert = require('node:assert/strict');
const panel = {innerHTML:''};
const document = {getElementById:()=>panel};
function tierBadge(){return '';}
function socialShareControls(){return '';}
function ccRenderLeaderboardSparklines(){}
var ccMeUsername='', lbLastData, ccMetrics=null;
function opsSortableTable(id,opts){return {rows:opts.rows,ariaSort:()=> 'none',header:(key,label)=>label};}
` + extractJSFunc(t, landing, "function esc(s){") + "\n" +
		rankingsClankerBlock(t, landing) + "\n" +
		extractJSFunc(t, landing, "function lbRow(e,rank){") + "\n" +
		extractJSFunc(t, landing, "function renderLeaderboard(contribs){") + "\n" +
		extractJSFunc(t, landing, "function opsSortEmpty(v){") + "\n" +
		extractJSFunc(t, landing, "function opsSortNumeric(v){") + "\n" +
		extractJSFunc(t, landing, "function opsSortRows(rows,col,dir,type,valueOf){") + `
const DASH='—';
// Durations: minutes, hours plus minutes, and days past 48h.
assert.equal(lbClankerDuration(45*60), '45m');
assert.equal(lbClankerDuration(12000), '3h 20m');
assert.equal(lbClankerDuration(7200), '2h');
assert.equal(lbClankerDuration(181440), '2.1d');

const full = {
  all_time: {n: 12, mttr_median_s: 18000, rework_n: 10, rework_mean: 0.8, rework_median: 1, rework_ci: 5, rework_review: 3, closed: 2},
  last_30d: {n: 6, mttr_median_s: 12000, rework_n: 6, rework_mean: 1.5, rework_median: 1, rework_ci: 6, rework_review: 3},
  rework_since: '2026-11-01T00:00:00Z',
  // A per-PR array never comes from /api/leaderboard; it is here to prove the
  // renderer would not show it even if it did.
  prs: [{repo: 'secret/repo', pr: 4242, state: 'merged', mttr_s: 60, rework_tracked: true}],
};
const mttr = lbClankerCell(full, 'mttr');
assert.match(mttr, />3h 20m</, mttr);
assert.ok(!mttr.includes('low sample'), 'n=6 is not a low sample: ' + mttr);
assert.ok(mttr.includes('last 30 days: 3h 20m (n=6)') && mttr.includes('All-time: 5h (n=12)'), mttr);
const rework = lbClankerCell(full, 'rework');
assert.match(rework, />1.5</, rework);
assert.ok(rework.includes('mean 1.5, median 1 (CI 6, review 3; n=6)'), rework);
assert.ok(rework.includes('All-time: mean 0.8, median 1 (CI 5, review 3; n=10)'), rework);
assert.ok(rework.includes('Rework counted since 2026-11-01'), rework);
assert.equal(lbClankerSortValue(full, 'mttr'), 12000);
assert.equal(lbClankerSortValue(full, 'rework'), 1.5);

// Under five merged PRs the value stays, with a "low sample" hint.
const low = {all_time: {n: 3, mttr_median_s: 5400, rework_n: 3, rework_mean: 2, rework_median: 2, rework_ci: 4, rework_review: 2},
             last_30d: {n: 3, mttr_median_s: 5400, rework_n: 3, rework_mean: 2, rework_median: 2, rework_ci: 4, rework_review: 2}};
const lowM = lbClankerCell(low, 'mttr'), lowR = lbClankerCell(low, 'rework');
assert.ok(lowM.includes('>1h 30m<span class="lb-low-sample">low sample</span>'), lowM);
assert.ok(lowR.includes('>2<span class="lb-low-sample">low sample</span>'), lowR);

// No stats at all: a dash in both cells, sorted last.
for (const kind of ['mttr', 'rework']) {
  const cell = lbClankerCell(undefined, kind);
  assert.ok(cell.includes('>' + DASH + '<') && cell.includes('lb-clanker-none'), cell);
  assert.equal(lbClankerSortValue(undefined, kind), '');
}
// Nothing merged in the last 30 days: a dash, all-time still in the tooltip.
const stale = {all_time: full.all_time, last_30d: {n: 0, rework_n: 0, closed: 1}};
const staleM = lbClankerCell(stale, 'mttr');
assert.ok(staleM.includes('>' + DASH + '<') && staleM.includes('No MTTR data in the last 30 days') && staleM.includes('All-time: 5h (n=12)'), staleM);
const staleR = lbClankerCell({...stale, rework_since: '2026-11-01T00:00:00Z'}, 'rework');
assert.ok(staleR.includes('>' + DASH + '<') && staleR.includes('No Rework data in the last 30 days') && staleR.includes('Rework counted since 2026-11-01'), staleR);

// Merged PRs that predate rework tracking: MTTR shows, rework is a dash that
// says since when it is counted.
const untracked = {all_time: {n: 4, mttr_median_s: 3600, rework_n: 0}, last_30d: {n: 4, mttr_median_s: 3600, rework_n: 0},
                   rework_since: '2026-11-30T12:00:00Z'};
assert.match(lbClankerCell(untracked, 'mttr'), />1h<span class="lb-low-sample">/);
const untrackedR = lbClankerCell(untracked, 'rework');
assert.ok(untrackedR.includes('>' + DASH + '<') && untrackedR.includes('title="Rework counted since 2026-11-30"'), untrackedR);

// The Rankings table: headers after Abandoned, cells in the same order, and
// no per-PR detail anywhere on the page.
renderLeaderboard([
  {github_username: 'alice', rank: 1, tasks_completed: 10, abandoned: 1, clanker_stats: full},
  {github_username: 'bob', rank: 2, tasks_completed: 4, clanker_stats: low},
  {github_username: 'carol', rank: 3, tasks_completed: 1},
]);
const html = panel.innerHTML;
assert.ok(/Abandoned<\/div><div class="lb-stat lb-clanker"[^>]*>MTTR<\/div><div class="lb-stat lb-clanker"[^>]*>Rework<\/div><\/div>/.test(html), html);
const rows = html.split('<div class="lb-row">').slice(1);
assert.equal(rows.length, 3);
assert.ok(rows[0].includes('>3h 20m<') && rows[0].includes('>1.5<'), rows[0]);
assert.ok(rows[1].includes('low sample'), rows[1]);
assert.equal((rows[2].match(new RegExp(DASH, 'g')) || []).length, 2, rows[2]);
for (const leak of ['secret/repo', '4242']) assert.ok(!html.includes(leak), 'per-PR detail leaked: ' + leak);

// Sorting through the shipped comparator: rows with no 30-day sample sort
// last in both directions (#20697).
const sortRows = [
  {entry: {github_username: 'none'}, rank: 1},
  {entry: {github_username: 'slow', clanker_stats: {last_30d: {n: 6, mttr_median_s: 9000, rework_n: 6, rework_mean: 2}}}, rank: 2},
  {entry: {github_username: 'fast', clanker_stats: {last_30d: {n: 6, mttr_median_s: 600, rework_n: 6, rework_mean: 0.5}}}, rank: 3},
];
for (const kind of ['mttr', 'rework']) {
  const value = (r) => lbClankerSortValue(r.entry.clanker_stats, kind);
  const asc = opsSortRows(sortRows, kind, 'asc', 'number', value).map(r => r.entry.github_username);
  const desc = opsSortRows(sortRows, kind, 'desc', 'number', value).map(r => r.entry.github_username);
  assert.deepEqual(asc, ['fast', 'slow', 'none'], kind + ' asc');
  assert.deepEqual(desc, ['slow', 'fast', 'none'], kind + ' desc');
}
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("Rankings clanker rendering failed: %v\n%s", err, out)
	}
}
