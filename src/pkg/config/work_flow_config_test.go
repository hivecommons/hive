package config

import (
	"reflect"
	"testing"
	"time"
)

func TestWorkFlowConfigDefaultsAndBounds(t *testing.T) {
	want := []int{24, 168, 720}
	if got := (*Config)(nil).WorkFlowWindowHours(); !reflect.DeepEqual(got, want) {
		t.Errorf("nil config windows = %v, want %v", got, want)
	}
	if got := (*Config)(nil).WorkFlowCacheTTL(); got != defaultWorkFlowCacheTTL {
		t.Errorf("nil config ttl = %v", got)
	}
	c := &Config{}
	c.Dashboard.WorkFlow = DashboardWorkFlowConfig{WindowsH: []int{-1, 0, 48, 48, WorkFlowMaxRangeDays*hoursPerDay + 1, 336}, CacheTTLS: 60}
	if got := c.WorkFlowWindowHours(); !reflect.DeepEqual(got, []int{48, 336}) {
		t.Errorf("windows = %v, want the two valid ones in order", got)
	}
	if got := c.WorkFlowCacheTTL(); got != time.Minute {
		t.Errorf("ttl = %v", got)
	}
	c.Dashboard.WorkFlow.WindowsH = []int{0}
	if got := c.WorkFlowWindowHours(); !reflect.DeepEqual(got, want) {
		t.Errorf("no valid window = %v, want the defaults", got)
	}
}

func TestStageHistoryRetention(t *testing.T) {
	const day = hoursPerDay * time.Hour
	if got := (*Config)(nil).StageHistoryRetention(); got != defaultStageHistoryDays*day {
		t.Errorf("default = %v", got)
	}
	c := &Config{}
	for days, want := range map[int]time.Duration{0: defaultStageHistoryDays * day, -3: defaultStageHistoryDays * day, 30: 30 * day, 9999: WorkFlowMaxRangeDays * day} {
		c.Dashboard.WorkFlow.StageHistoryDays = days
		if got := c.StageHistoryRetention(); got != want {
			t.Errorf("%d days = %v, want %v", days, got, want)
		}
	}
}
