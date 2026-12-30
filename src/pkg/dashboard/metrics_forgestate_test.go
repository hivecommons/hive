package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/forgestate"
)

// writeForgeStateMetrics renders the forgestate counters under the hive_
// prefix with sorted labels and the right series types (drift/stale are
// gauges, the *_total series counters), and writes nothing while the
// counters are nil or idle — forgestate is opt-in, so a hive that never
// records a sample exposes no series (hivecommons/hive#28531).
func TestWriteForgeStateMetrics(t *testing.T) {
	var b strings.Builder
	writeForgeStateMetrics(&b, "h1", func(name, help, typ string) {
		t.Errorf("nil counters wrote header %s", name)
	}, nil)
	if b.Len() != 0 {
		t.Fatal("nil counters wrote output")
	}
	writeForgeStateMetrics(&b, "h1", func(name, help, typ string) {
		t.Errorf("idle counters wrote header %s", name)
	}, forgestate.NewCounters())
	if b.Len() != 0 {
		t.Fatal("idle counters wrote output")
	}

	c := forgestate.NewCounters()
	c.Drift("hivecommons/hive", 3)
	c.Stale("hivecommons/hive", true)
	c.Reconcile("hivecommons/hive", "error")
	c.WebhookPatch("hivecommons/hive", "ok")
	c.WriteThrough("hivecommons/hive", "merge")
	c.ReadThrough("hivecommons/hive", "cached")
	c.BudgetDenied(forgestate.BucketCore)

	types := map[string]string{}
	b.Reset()
	writeForgeStateMetrics(&b, "h1", func(name, help, typ string) {
		if !strings.HasPrefix(name, "hive_forgestate_") || help == "" {
			t.Errorf("header %s %q", name, help)
		}
		types[name] = typ
	}, c)
	out := b.String()
	for name, want := range map[string]string{
		"hive_forgestate_drift":               "gauge",
		"hive_forgestate_stale":               "gauge",
		"hive_forgestate_reconcile_total":     "counter",
		"hive_forgestate_webhook_patch_total": "counter",
		"hive_forgestate_writethrough_total":  "counter",
		"hive_forgestate_readthrough_total":   "counter",
		"hive_forgestate_budget_denied_total": "counter",
	} {
		if types[name] != want {
			t.Errorf("%s type = %q, want %q", name, types[name], want)
		}
	}
	for _, want := range []string{
		`hive_forgestate_drift{hive_id="h1",repo="hivecommons/hive"} 3`,
		`hive_forgestate_stale{hive_id="h1",repo="hivecommons/hive"} 1`,
		`hive_forgestate_reconcile_total{hive_id="h1",repo="hivecommons/hive",result="error"} 1`,
		`hive_forgestate_webhook_patch_total{hive_id="h1",repo="hivecommons/hive",result="ok"} 1`,
		`hive_forgestate_writethrough_total{hive_id="h1",op="merge",repo="hivecommons/hive"} 1`,
		`hive_forgestate_readthrough_total{hive_id="h1",repo="hivecommons/hive",result="cached"} 1`,
		`hive_forgestate_budget_denied_total{hive_id="h1",bucket="core"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
