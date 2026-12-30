package config

import (
	"net/url"
	"slices"
	"strings"
	"time"
)

// WorkFlowMaxRangeDays is the longest range the chart accepts, picked or
// configured: the issue record it reads forgets closed issues after this long.
const WorkFlowMaxRangeDays = 180

const (
	hoursPerDay = 24
	// workFlowMaxWindows bounds how many windows the chart offers.
	workFlowMaxWindows = 6
	// workFlowMaxFeeds bounds how many addresses are read.
	workFlowMaxFeeds = 4
	// defaultStageHistoryDays is the default
	// dashboard.work_flow.stage_history_days.
	defaultStageHistoryDays = 90
	// defaultWorkFlowCacheTTL is the default dashboard.work_flow.cache_ttl_s.
	defaultWorkFlowCacheTTL = 5 * time.Minute
)

// defaultWorkFlowWindowDays is the default dashboard.work_flow.windows_h, in days.
var defaultWorkFlowWindowDays = []int{1, 7, 30}

// DashboardWorkFlowConfig is dashboard.work_flow.
type DashboardWorkFlowConfig struct {
	// WindowsH is the windows the chart offers, in hours; the first is the one
	// it opens with. Values below 1 or above 180 days are ignored. Empty means
	// 24, 168 and 720.
	WindowsH []int `yaml:"windows_h,omitempty" json:"windows_h,omitempty"`
	// CacheTTLS is how long, in seconds, a computed chart is served before it
	// is computed again. 0 means the default (300).
	CacheTTLS int `yaml:"cache_ttl_s,omitempty" json:"cache_ttl_s,omitempty"`
	// StageHistoryDays is how many days the hive keeps every stage change of
	// every issue and pull request. 0 means the default (90); at most
	// WorkFlowMaxRangeDays.
	StageHistoryDays int `yaml:"stage_history_days,omitempty" json:"stage_history_days,omitempty"`
	// Feeds are the addresses of other tools' flow charts, shown below the
	// hive's own (docs/flow-chart-format.md). The hive reads each once an
	// hour. Empty means none; at most workFlowMaxFeeds are read.
	Feeds []string `yaml:"feeds,omitempty" json:"feeds,omitempty"`
}

// WorkFlowWindowHours is the effective dashboard.work_flow.windows_h.
func (c *Config) WorkFlowWindowHours() []int {
	var out []int
	if c != nil {
		for _, h := range c.Dashboard.WorkFlow.WindowsH {
			if h >= 1 && h <= WorkFlowMaxRangeDays*hoursPerDay && !slices.Contains(out, h) && len(out) < workFlowMaxWindows {
				out = append(out, h)
			}
		}
	}
	if len(out) == 0 {
		for _, d := range defaultWorkFlowWindowDays {
			out = append(out, d*hoursPerDay)
		}
	}
	return out
}

// WorkFlowCacheTTL is the effective dashboard.work_flow.cache_ttl_s.
func (c *Config) WorkFlowCacheTTL() time.Duration {
	if c == nil || c.Dashboard.WorkFlow.CacheTTLS <= 0 {
		return defaultWorkFlowCacheTTL
	}
	return time.Duration(c.Dashboard.WorkFlow.CacheTTLS) * time.Second
}

// StageHistoryRetention is the effective dashboard.work_flow.stage_history_days.
func (c *Config) StageHistoryRetention() time.Duration {
	days := defaultStageHistoryDays
	if c != nil && c.Dashboard.WorkFlow.StageHistoryDays > 0 {
		days = min(c.Dashboard.WorkFlow.StageHistoryDays, WorkFlowMaxRangeDays)
	}
	return time.Duration(days) * hoursPerDay * time.Hour
}

// WorkFlowFeeds is the effective dashboard.work_flow.feeds: http and https
// addresses, each once.
func (c *Config) WorkFlowFeeds() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, raw := range c.Dashboard.WorkFlow.Feeds {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || slices.Contains(out, u.String()) || len(out) == workFlowMaxFeeds {
			continue
		}
		out = append(out, u.String())
	}
	return out
}
