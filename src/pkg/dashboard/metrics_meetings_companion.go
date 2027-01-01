package dashboard

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Companion smart-turn hint counters (hivecommons/hive#29257). The hint
// route answers 204 and stores nothing, and its per-hint log record sits at
// Debug, which a hive at the default info level drops — so whether hints
// arrive at all was invisible without reading the companion's own local
// diagnostics. Every answered turn-hint request is counted here per channel
// and outcome class and exposed on /metrics, next to the first-hint
// Info line the meetings manager logs. Labels stay bounded by construction:
// the channel label is the route's call|mic enum (anything else counts
// under "unknown"), and the outcome label is the fixed enum below, so a
// caller cannot grow the series.

// Outcome classes for the companion turn-hint counters.
const (
	// companionTurnAccepted: the hint passed validation and the meeting
	// check, and was answered 204.
	companionTurnAccepted = "accepted"
	// companionTurnInvalid: the request failed channel/seq/probability
	// validation and was answered 400.
	companionTurnInvalid = "invalid"
	// companionTurnRefused: the meetings service refused the hint (unknown
	// meeting, someone else's meeting, meeting no longer live).
	companionTurnRefused = "refused"
)

// companionTurnUnknownChannel is the counter label for a channel outside
// the route's call|mic enum; the caller-supplied value never becomes a
// label.
const companionTurnUnknownChannel = "unknown"

// companionTurnSample is one channel/outcome counter reading.
type companionTurnSample struct {
	Channel string
	Outcome string
	Count   int
}

// companionTurnCounters counts answered companion turn-hint requests per
// channel and outcome class. It resets on restart, like the admin MCP
// counters.
type companionTurnCounters struct {
	mu     sync.Mutex
	counts map[[2]string]int
}

// newCompanionTurnCounters returns an empty counter set.
func newCompanionTurnCounters() *companionTurnCounters {
	return &companionTurnCounters{counts: map[[2]string]int{}}
}

var defaultCompanionTurnCounters = newCompanionTurnCounters()

// testCompanionTurnCounters, when set, replaces the default counter set. It
// is atomic because tests swap it while server goroutines left over from
// earlier tests may still be recording.
var testCompanionTurnCounters atomic.Pointer[companionTurnCounters]

func globalCompanionTurnCounters() *companionTurnCounters {
	if c := testCompanionTurnCounters.Load(); c != nil {
		return c
	}
	return defaultCompanionTurnCounters
}

// companionTurnChannelLabel bounds the channel label to the route's enum,
// mirroring the handler's own channel check.
func companionTurnChannelLabel(channel string) string {
	if channel == "call" || channel == "mic" {
		return channel
	}
	return companionTurnUnknownChannel
}

// record counts one answered turn-hint request. The channel label is
// bounded by companionTurnChannelLabel; callers pass an outcome constant.
func (c *companionTurnCounters) record(channel, outcome string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = map[[2]string]int{}
	}
	c.counts[[2]string{companionTurnChannelLabel(channel), outcome}]++
}

// snapshot returns every channel/outcome counter, sorted by channel then
// outcome.
func (c *companionTurnCounters) snapshot() []companionTurnSample {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]companionTurnSample, 0, len(c.counts))
	for k, n := range c.counts {
		out = append(out, companionTurnSample{Channel: k[0], Outcome: k[1], Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Channel != out[j].Channel {
			return out[i].Channel < out[j].Channel
		}
		return out[i].Outcome < out[j].Outcome
	})
	return out
}

// writeCompanionTurnMetrics renders the companion smart-turn hint counters
// (hivecommons/hive#29257): turn-hint requests the companion route
// answered, per channel and outcome class. No series are written until a
// counter has moved.
func writeCompanionTurnMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), samples []companionTurnSample) {
	if len(samples) == 0 {
		return
	}
	writeHeader("hive_meetings_companion_turn_hints_total",
		"Companion smart-turn hint requests answered, per channel and outcome class.", "counter")
	for _, s := range samples {
		fmt.Fprintf(b, "hive_meetings_companion_turn_hints_total{hive_id=%s,channel=%s,outcome=%s} %d\n",
			promQuote(hiveID), promQuote(s.Channel), promQuote(s.Outcome), s.Count)
	}
}
