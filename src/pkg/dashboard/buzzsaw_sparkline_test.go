package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The Buzzsaw panel sparklines are pure string builders, so the test pulls the
// functions out of the built index.html and runs them under node.
func TestBuzzsawSparklines(t *testing.T) {
	html := indexHTML(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH, the Buzzsaw sparkline rendering was NOT executed by this run")
	}
	charts, err := os.ReadFile(filepath.Join("static-src", "js", "charts.js"))
	if err != nil {
		t.Fatal(err)
	}
	// bzSpark draws through hiveChart, so charts.js loads first.
	script := "const window = {};\n" + string(charts) + "\nconst BZ_SPARK_W = 120, BZ_SPARK_H = 28, BZ_SPARK_PAD = 3, BZ_SPARK_MIN_POINTS = 2, BZ_FLAT_THRESHOLD = 0.05;\n"
	for _, fn := range []string{"bzEsc", "bzNum", "bzPoints", "bzTrend", "bzSpark", "bzTile"} {
		script += jsFunc(t, html, fn) + "\n"
	}
	script += bzSparkAssertions
	path := filepath.Join(t.TempDir(), "bz.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("buzzsaw sparkline check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

const bzSparkAssertions = `
let fails = 0;
function check(name, cond) { if (!cond) { fails++; console.log('FAIL ' + name); } }
const hist = (key, better, values) => ({stats: {[key]: {unit: 'min', better, values}}});

const down = bzSpark(hist('m', 'down', [10, 9, 8, 5]), 'm');
check('falling is improving when lower is better', down.includes('data-bz-spark="down"') && down.includes('data-bz-tone="good"'));
check('has an svg polyline', down.includes('<svg class="hc-svg"') && down.includes('<polyline class="hc-line"'));
check('tooltip has min and max', down.includes('min 5') && down.includes('max 10'));
check('rising is a regression when lower is better', bzSpark(hist('m', 'down', [5, 6, 9]), 'm').includes('data-bz-tone="bad"'));
check('rising is improving when higher is better', bzSpark(hist('m', 'up', [5, 6, 9]), 'm').includes('data-bz-tone="good"'));
const flat = bzSpark(hist('m', 'down', [100, 101, 102]), 'm');
check('small change is flat and neutral', flat.includes('data-bz-spark="flat"') && flat.includes('data-bz-tone="neutral"'));
check('all zero is flat', bzTrend([0, 0, 0], 'up').dir === 'flat');
check('zero to nonzero is not flat', bzTrend([0, 3], 'up').dir === 'up');
check('trend uses first and last non-null', bzTrend([null, 10, null, 4, null], 'down').dir === 'down');

const gap = bzSpark(hist('m', 'down', [1, 2, null, 3, 4]), 'm');
check('null splits the line into two runs', (gap.match(/<polyline/g) || []).length === 2);
check('no NaN in the drawing', !gap.includes('NaN'));
check('lone point between gaps becomes a dot', bzSpark(hist('m', 'down', [1, 2, null, 3, null, 4, 5]), 'm').includes('hc-gap-dot'));
check('gap shows as a dash in the data table, not zero', gap.includes('<td>3</td><td>—</td>'));

for (const [name, h, key] of [
  ['history absent', undefined, 'm'],
  ['history null', null, 'm'],
  ['stats absent', {}, 'm'],
  ['series absent', hist('x', 'down', [1, 2, 3]), 'm'],
  ['one point', hist('m', 'down', [null, 4, null]), 'm'],
  ['all null', hist('m', 'down', [null, null]), 'm'],
  ['empty values', hist('m', 'down', []), 'm'],
]) {
  const out = bzSpark(h, key);
  check(name + ' shows muted empty state', out.includes('no history yet') && !out.includes('<svg'));
}

check('null renders n/a not 0', bzNum(null) === 'n/a' && bzNum(undefined) === 'n/a' && bzNum(0, 0) === '0');
check('tile appends sparkline', bzTile('L', 'v', '', '', '<i>s</i>').includes('<i>s</i>'));
if (fails) process.exit(1);
`
