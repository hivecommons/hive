package dashboard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The comparison between whoIsFixing and what each caller decided by itself
// (hivecommons/hive#28120). contribute.fixer_authority says which of the two
// answers counts: `shadow` (the default) keeps the caller's own, `enforce`
// takes whoIsFixing's. In both modes a difference is logged and counted. This
// file goes, with the callers' own checks, once nobody runs in shadow.

// The callers of whoIsFixing, as named in the log, /api/status and /metrics.
const (
	fixerCallerHandOut   = "relay_hand_out"
	fixerCallerBooking   = "relay_booking"
	fixerCallerLaneClaim = "lane_claim"
	fixerCallerListing   = "lane_listing"
	fixerCallerHive      = "hive_fixer"
	fixerCallerSimple    = "simple_workflow"
	fixerCallerDraft     = "draft_issue"
)

const (
	// fixerDisagreementMessage is the log line of a difference. It is grepped
	// for: keep it as it is.
	fixerDisagreementMessage = "one fixer: whoIsFixing and the caller disagree"
	// fixerAnswerHeldByAuthority: whoIsFixing names a holder the caller did not
	// see, so the caller would put a second worker on the pull request.
	fixerAnswerHeldByAuthority = "authority_held"
	// fixerAnswerHeldByCaller: the caller sees a holder whoIsFixing does not.
	fixerAnswerHeldByCaller = "caller_held"
	// fixerDisagreementRepeat is how long one difference on one pull request
	// counts once: a hand-out pass and a lane page repeat it every few seconds.
	fixerDisagreementRepeat = 10 * time.Minute
)

// FixerDisagreement is one kind of difference and how often it was seen since
// the hive started.
type FixerDisagreement struct {
	Caller string `json:"caller"`
	// Answer is authority_held or caller_held.
	Answer string `json:"answer"`
	// Source is the trace that named the holder; empty for caller_held.
	Source string `json:"source,omitempty"`
	Count  int    `json:"count"`
}

// FixerAuthorityStatus is /api/status fixerAuthority.
type FixerAuthorityStatus struct {
	Mode          string              `json:"mode"`
	Total         int                 `json:"total"`
	Disagreements []FixerDisagreement `json:"disagreements"`
}

// fixerComparison counts the differences. Its mutex is a leaf.
type fixerComparison struct {
	mu     sync.Mutex
	seen   map[string]time.Time
	counts map[FixerDisagreement]int // keyed with Count 0
}

// note records one difference and reports whether it is new.
func (c *fixerComparison) note(d FixerDisagreement, repo string, number int, now time.Time) bool {
	key := fmt.Sprintf("%s|%s|%s|%s#%d", d.Caller, d.Answer, d.Source, normalizeClankerLaneRepo(repo), number)
	c.mu.Lock()
	defer c.mu.Unlock()
	if at, ok := c.seen[key]; ok && now.Sub(at) < fixerDisagreementRepeat {
		return false
	}
	if c.seen == nil {
		c.seen, c.counts = map[string]time.Time{}, map[FixerDisagreement]int{}
	}
	for k, at := range c.seen {
		if now.Sub(at) >= fixerDisagreementRepeat {
			delete(c.seen, k)
		}
	}
	c.seen[key] = now
	c.counts[d]++
	return true
}

func (c *fixerComparison) snapshot() (rows []FixerDisagreement, total int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rows = make([]FixerDisagreement, 0, len(c.counts))
	for d, n := range c.counts {
		d.Count = n
		rows = append(rows, d)
		total += n
	}
	slices.SortFunc(rows, func(a, b FixerDisagreement) int {
		return cmp.Or(cmp.Compare(a.Caller, b.Caller), cmp.Compare(a.Answer, b.Answer), cmp.Compare(a.Source, b.Source))
	})
	return rows, total
}

// fixerAuthorityEnforced reports whether whoIsFixing's answer counts.
func (s *Server) fixerAuthorityEnforced() bool {
	cfg := s.laneConfig()
	return cfg != nil && cfg.Contribute.EffectiveFixerAuthority() == config.FixerAuthorityEnforce
}

// takesFixerHold compares the answer the caller reached by itself (own) with
// whoIsFixing's (hold, held) and reports whether the caller must act on hold
// instead of its own answer. Safe under fixerExclusionMu.
func (s *Server) takesFixerHold(caller, repo string, number int, own bool, hold fixerHold, held bool) bool {
	enforced := s.fixerAuthorityEnforced()
	if own == held {
		return enforced
	}
	d := FixerDisagreement{Caller: caller, Answer: fixerAnswerHeldByCaller}
	if held {
		d.Answer, d.Source = fixerAnswerHeldByAuthority, string(hold.source)
	}
	if s.fixerDiffs.note(d, repo, number, time.Now()) && s.logger != nil {
		s.logger.Info(fixerDisagreementMessage, "caller", caller, "repo", repo, "number", number,
			"answer", d.Answer, "source", d.Source, "holder", hold.claim.Holder, "until", hold.claim.ExpiresAt, "enforced", enforced)
	}
	return enforced
}

// fixerAuthorityStatus is the comparison as /api/status serves it.
func (s *Server) fixerAuthorityStatus() *FixerAuthorityStatus {
	st := &FixerAuthorityStatus{Mode: config.FixerAuthorityShadow}
	if s.fixerAuthorityEnforced() {
		st.Mode = config.FixerAuthorityEnforce
	}
	st.Disagreements, st.Total = s.fixerDiffs.snapshot()
	return st
}

const metricFixerDisagreements = "hive_fixer_authority_disagreements_total"

func writeFixerAuthorityMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), rows []FixerDisagreement) {
	writeHeader(metricFixerDisagreements, "Pull requests on which whoIsFixing and a caller's own check disagreed about whether somebody is fixing it.", "counter")
	if len(rows) == 0 {
		fmt.Fprintf(b, "%s{hive_id=%s} 0\n", metricFixerDisagreements, promQuote(hiveID))
		return
	}
	for _, d := range rows {
		fmt.Fprintf(b, "%s{hive_id=%s,caller=%s,answer=%s,source=%s} %d\n", metricFixerDisagreements,
			promQuote(hiveID), promQuote(d.Caller), promQuote(d.Answer), promQuote(d.Source), d.Count)
	}
}
