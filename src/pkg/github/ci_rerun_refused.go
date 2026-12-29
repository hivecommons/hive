package github

import (
	"strings"
	"sync"
	"time"
)

// ciRerunRefusedFor is how long a refused re-run stands for its head. The
// stage pass asks again well inside it for as long as the head needs the
// re-run, and a new head or a green one ends it at once.
const ciRerunRefusedFor = 6 * time.Hour

type ciRerunRefusal struct {
	head string
	at   time.Time
}

var (
	ciRerunRefusedMu    sync.Mutex
	ciRerunRefusedHeads = map[string]ciRerunRefusal{}
)

// NoteCIRerunRefused records that this head needs only a re-run of its checks
// and GitHub refused the hive that re-run: the App has no Actions write.
func NoteCIRerunRefused(repo string, number int, head string) {
	now := time.Now()
	ciRerunRefusedMu.Lock()
	defer ciRerunRefusedMu.Unlock()
	for key, r := range ciRerunRefusedHeads {
		if now.Sub(r.at) >= ciRerunRefusedFor {
			delete(ciRerunRefusedHeads, key)
		}
	}
	ciRerunRefusedHeads[noChangeHeadKey(repo, number)] = ciRerunRefusal{head: strings.TrimSpace(head), at: now}
}

// CIRerunRefusedAt reports a refusal that stands for repo#number at head.
func CIRerunRefusedAt(repo string, number int, head string) bool {
	ciRerunRefusedMu.Lock()
	defer ciRerunRefusedMu.Unlock()
	r, ok := ciRerunRefusedHeads[noChangeHeadKey(repo, number)]
	return ok && head != "" && strings.EqualFold(r.head, strings.TrimSpace(head)) && time.Since(r.at) < ciRerunRefusedFor
}
