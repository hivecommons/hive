package tokens

import (
	"path/filepath"

	"github.com/hivecommons/hive/crux/cline"
)

// SetClineHomesRoot adds normalized Cline usage in shared and per-agent homes.
// Configure before Start, like the other session-directory setters.
func (c *Collector) SetClineHomesRoot(root string) { c.clineHomesRoot = root }

func (c *Collector) mergeClineUsage(agg *AggregateSummary) {
	if c.clineHomesRoot == "" {
		return
	}
	paths, err := filepath.Glob(filepath.Join(c.clineHomesRoot, "agents", "*", cline.UsageRelativeDir))
	if err != nil {
		c.logger.Warn("Cline usage discovery failed", "error", err)
		return
	}
	paths = append(paths, filepath.Join(c.clineHomesRoot, cline.UsageRelativeDir))
	for _, path := range paths {
		recorded, err := clineUsageSource{dir: path, detector: c.detector}.Scan()
		if err != nil {
			c.logger.Warn("Cline usage scan failed", "error", err)
			continue
		}
		mergeSourceUsage(agg, recorded)
	}
}
