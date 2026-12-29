package github

import (
	"strings"
	"sync"
)

// The base branch tips the stale-red refresh last read, for readers that must
// not call GitHub themselves: the dashboard offers a red head no worker could
// change to its author again once the base has moved (hivecommons/hive#27998).

// BaseTip is what the last pass saw on a base branch.
type BaseTip struct {
	SHA string
	// Red are the checks that finished red on SHA.
	Red map[string]bool
}

var (
	baseTipsMu sync.RWMutex
	baseTips   = map[string]BaseTip{}
)

func baseTipKey(repo, baseRef string) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "@" + strings.TrimSpace(baseRef)
}

// PublishBaseTip records the tip of repo's baseRef as st describes it.
func PublishBaseTip(repo, baseRef string, st StaleRedBaseState) {
	if strings.TrimSpace(st.SHA) == "" {
		return
	}
	red := make(map[string]bool, len(st.Red))
	for name, isRed := range st.Red {
		if isRed {
			red[name] = true
		}
	}
	baseTipsMu.Lock()
	baseTips[baseTipKey(repo, baseRef)] = BaseTip{SHA: st.SHA, Red: red}
	baseTipsMu.Unlock()
}

// BaseTipOf is the last published tip of repo's baseRef; ok is false when none
// was read since the hive started.
func BaseTipOf(repo, baseRef string) (tip BaseTip, ok bool) {
	baseTipsMu.RLock()
	defer baseTipsMu.RUnlock()
	tip, ok = baseTips[baseTipKey(repo, baseRef)]
	return tip, ok
}
