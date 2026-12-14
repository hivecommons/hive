package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// writeStackedMetrics renders the active-stacking counters
// (hivecommons/hive#22849, part of #22840) from pkg/github's process-wide
// StackCounters: stacked dispatches per repository and successful
// hive-initiated update-branch refresh heads per repository. The mode
// label is the repository's currently configured
// stacked-PRs mode, so a repo running stacking (dependent or
// family) reads apart from one that does not (off) on the same scrape.
// No series are written until a counter has moved.
func writeStackedMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), c *ghpkg.StackCounters, cfg *config.Config) {
	if c == nil {
		return
	}
	samples := c.Snapshot()
	if len(samples) == 0 {
		return
	}
	modeOf := func(repo string) string {
		if cfg == nil {
			return config.StackModeOff
		}
		if mode := cfg.Governor.StackedPRsPolicyFor(repo).Mode; mode != "" {
			return mode
		}
		return config.StackModeOff
	}
	writeHeader("hive_stacked_dispatch_total",
		"Dependent issues the kick planner promoted from held to offered as the next native-stack layer, per repository and its configured stacked_prs mode.", "counter")
	for _, s := range samples {
		fmt.Fprintf(b, "hive_stacked_dispatch_total{hive_id=%s,repo=%s,mode=%s} %d\n",
			promQuote(hiveID), promQuote(s.Repo), promQuote(modeOf(s.Repo)), s.Dispatches)
	}
	writeHeader("hive_stack_refresh_heads_total",
		"Successful hive-initiated update-branch (\"Merge main\") refreshes per repository and its configured stacked_prs mode; refreshes agents push themselves are not counted.", "counter")
	for _, s := range samples {
		fmt.Fprintf(b, "hive_stack_refresh_heads_total{hive_id=%s,repo=%s,mode=%s} %d\n",
			promQuote(hiveID), promQuote(s.Repo), promQuote(modeOf(s.Repo)), s.RefreshHeads)
	}
}
