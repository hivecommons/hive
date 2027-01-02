package dashboard

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/forgestate"
)

// forgestateMetricMeta carries the HELP text and Prometheus type for each
// forgestate series; the names are the forgestate.Metric* constants, exported
// with the hive_ prefix like every other series on /metrics.
var forgestateMetricMeta = map[string]struct{ help, typ string }{
	forgestate.MetricDrift: {
		"Items the last forgestate reconcile found missing, extra or changed in the cache, per repository.",
		"gauge",
	},
	forgestate.MetricStale: {
		"1 while the repository's forgestate snapshot is stale (the last reconcile failed and the previous good snapshot is kept), else 0.",
		"gauge",
	},
	forgestate.MetricReconcile: {
		"Forgestate reconciles per repository and result (ok, not_modified, error, denied).",
		"counter",
	},
	forgestate.MetricWebhookPatch: {
		"Webhook deliveries patched into the forgestate cache without waiting for a reconcile, per repository and result.",
		"counter",
	},
	forgestate.MetricWriteThrough: {
		"Mutations (merge, close, reopen, label add/remove, claim, miss) applied to the forgestate cache as write-throughs, per repository and operation.",
		"counter",
	},
	forgestate.MetricReadThrough: {
		"Forgestate cache reads served, per repository and result (cached, ok, removed).",
		"counter",
	},
	forgestate.MetricBudgetDenied: {
		"Forgestate GitHub calls the adaptive rate-limit budget gate denied, per bucket; a denied reconcile also marks that repository's snapshot stale, a denied single-item read or search does not.",
		"counter",
	},
}

// writeForgeStateMetrics renders the process-wide forgestate counters
// (hivecommons/hive#28531). The cache's in-process Metrics implementation
// (forgestate.Counters, what Options.Metrics defaults to) was write-only
// before this reader: budget denials and reconcile errors were recorded but
// unobservable. The repo/result/op/bucket labels are bounded — repos by the
// Store's configured repo set, the rest by fixed enums — the same discipline
// forgestate's OTel instruments document. No series are written until a
// counter has moved, so hives with forgestate disabled expose nothing.
func writeForgeStateMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), c *forgestate.Counters) {
	if c == nil {
		return
	}
	samples := c.Snapshot()
	if len(samples) == 0 {
		return
	}
	byName := make(map[string][]forgestate.Sample, len(forgestateMetricMeta))
	for _, s := range samples {
		byName[s.Name] = append(byName[s.Name], s)
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		meta, ok := forgestateMetricMeta[name]
		if !ok {
			continue
		}
		full := "hive_" + name
		writeHeader(full, meta.help, meta.typ)
		for _, s := range byName[name] {
			keys := make([]string, 0, len(s.Labels))
			for k := range s.Labels {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var lbl strings.Builder
			lbl.WriteString("hive_id=" + promQuote(hiveID))
			for _, k := range keys {
				lbl.WriteString("," + k + "=" + promQuote(s.Labels[k]))
			}
			fmt.Fprintf(b, "%s{%s} %d\n", full, lbl.String(), s.Value)
		}
	}
}
