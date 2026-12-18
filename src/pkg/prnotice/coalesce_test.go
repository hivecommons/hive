package prnotice

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBurstThresholdKeepsEarlyNoticesIndividualThenSummarises(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 2, burstPeriod: 2 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{
		"acme/hive#1", "acme/hive#2", "acme/hive#3", "acme/hive#4", "acme/hive#5",
	}, map[string]EventPref{EventMerged: slackPref()}))

	for number := 1; number <= 5; number++ {
		h.mustHandle(TransitionMerged, mergeAttrs(number))
	}
	if got := h.sender.count(); got != 2 {
		t.Fatalf("individual sends = %d; want the threshold (2)", got)
	}
	if got := len(h.eng.Store().Bursts()); got != 1 {
		t.Fatalf("burst windows = %d; want 1", got)
	}
	w, _ := h.eng.Store().Burst(ChannelSlack)
	if !w.Summary || len(w.Items) != 3 {
		t.Fatalf("window = %+v; want a summary with 3 items", w)
	}

	// The summary waits for the period to end.
	h.flush(visits{})
	if got := h.sender.count(); got != 2 {
		t.Fatalf("summary sent before the period ended: %d sends", got)
	}

	h.clock.Advance(2 * time.Minute)
	res := h.flush(visits{})
	if res.Summaries != 1 {
		t.Fatalf("summaries = %d; want 1", res.Summaries)
	}
	msgs := h.sender.sent()
	if len(msgs) != 3 {
		t.Fatalf("total sends = %d; want 2 individual + 1 summary", len(msgs))
	}
	summary := msgs[2]
	for _, want := range []string{"3 PR notices were due", "PR #3 merged", "PR #4 merged", "PR #5 merged", "for: @ops"} {
		if !strings.Contains(summary.Body, want) {
			t.Errorf("summary missing %q:\n%s", want, summary.Body)
		}
	}
	if got := len(h.eng.Store().Bursts()); got != 0 {
		t.Fatalf("burst windows after summary = %d; want 0", got)
	}

	// The queued occurrences are spent, so a later flush never resends them.
	h.clock.Advance(10 * time.Minute)
	h.flush(visits{})
	if got := h.sender.count(); got != 3 {
		t.Fatalf("sends after the summary = %d; want 3", got)
	}
}

func TestBurstIncludesMergeAfterThreshold(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 1, burstPeriod: time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#1", "acme/hive#2"}, map[string]EventPref{
		EventMerged: ntfyPref(),
	}))
	h.mustHandle(TransitionMerged, mergeAttrs(1))
	h.mustHandle(TransitionMerged, mergeAttrs(2))
	// The merge crossed the threshold, so it is queued, not sent.
	if got := h.sender.count(); got != 1 {
		t.Fatalf("sends = %d; want 1 before the summary", got)
	}
	h.clock.Advance(time.Minute)
	h.flush(visits{})
	msgs := h.sender.sent()
	if len(msgs) != 2 {
		t.Fatalf("sends = %d; want 1 individual + 1 summary", len(msgs))
	}
	if !strings.Contains(msgs[1].Body, "PR #2 merged") {
		t.Errorf("summary omitted the merge:\n%s", msgs[1].Body)
	}
}

func TestBurstPerChannel(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 1, burstPeriod: time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#1", "acme/hive#2"}, map[string]EventPref{
		EventMerged: {Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}, {Kind: ChannelSlack}}},
	}))
	h.mustHandle(TransitionMerged, mergeAttrs(1))
	h.mustHandle(TransitionMerged, mergeAttrs(2))
	// Each channel got one individual notice and holds one summary item.
	if got := len(h.eng.Store().Bursts()); got != 2 {
		t.Fatalf("burst windows = %d; want one per channel", got)
	}
	h.clock.Advance(time.Minute)
	res := h.flush(visits{})
	if res.Summaries != 2 {
		t.Fatalf("summaries = %d; want one per channel", res.Summaries)
	}
	if got := h.sender.count(); got != 4 {
		t.Fatalf("sends = %d; want 2 individual + 2 summaries", got)
	}
}

func TestBurstFailureKeepsOneSummaryForRetry(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 1, burstPeriod: time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#1", "acme/hive#2"}, map[string]EventPref{
		EventMerged: ntfyPref(),
	}))
	h.mustHandle(TransitionMerged, mergeAttrs(1))
	h.mustHandle(TransitionMerged, mergeAttrs(2))

	h.sender.fail = func(attempt int, _ ChannelRef) error {
		if attempt == 2 { // the summary is the second send
			return ErrRateLimited
		}
		return nil
	}
	h.clock.Advance(time.Minute)
	h.flush(visits{})
	if got := h.sender.count(); got != 1 {
		t.Fatalf("sends = %d; want only the individual notice (the summary was held)", got)
	}
	if got := len(h.audit.withReason(ReasonRateLimit)); got != 1 {
		t.Fatalf("rate_limit rows = %d; want 1", got)
	}

	h.sender.fail = nil
	h.flush(visits{})
	msgs := h.sender.sent()
	if len(msgs) != 2 {
		t.Fatalf("after the retry sends = %d; want the individual and one summary", len(msgs))
	}
	if !strings.Contains(msgs[1].Body, "PR #2 merged") {
		t.Errorf("retried summary lost its item:\n%s", msgs[1].Body)
	}
}

func TestBurstTimeoutIsAuditedNotResent(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 1, burstPeriod: time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#1", "acme/hive#2", "acme/hive#3"}, map[string]EventPref{
		EventMerged: ntfyPref(),
	}))
	h.mustHandle(TransitionMerged, mergeAttrs(1))
	h.mustHandle(TransitionMerged, mergeAttrs(2))
	h.mustHandle(TransitionMerged, mergeAttrs(3))

	h.sender.fail = func(attempt int, _ ChannelRef) error {
		if attempt == 2 { // the summary is the second send
			return ErrDeliveryUnknown
		}
		return nil
	}
	h.clock.Advance(time.Minute)
	h.flush(visits{})
	if got := len(h.audit.withReason(ReasonDeliveryUnknown)); got != 2 {
		t.Fatalf("delivery_unknown rows = %d; want one per queued item", got)
	}
	if got := len(h.eng.Store().Bursts()); got != 0 {
		t.Fatalf("burst windows after a timed-out summary = %d; want 0", got)
	}
	for _, n := range []int{2, 3} {
		occ := Occurrence(string(TransitionMerged), "acme/hive", n, "", h.clock.Now().Add(-time.Minute))
		entry, ok := h.eng.Store().Ledger(LedgerKey(occ, ChannelRef{Kind: ChannelNtfy}))
		if !ok || entry.State != StateUnknown {
			t.Fatalf("ledger for PR #%d = %+v (ok=%v); want state unknown", n, entry, ok)
		}
	}

	h.sender.fail = nil
	h.clock.Advance(time.Minute)
	h.flush(visits{})
	if got := h.sender.count(); got != 1 {
		t.Fatalf("sends after the timeout = %d; want only the first individual notice, never a resent summary", got)
	}
}

func TestBurstRetryGivesUpAfterMaxAttempts(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 1, burstPeriod: time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#1", "acme/hive#2"}, map[string]EventPref{
		EventMerged: ntfyPref(),
	}))
	h.mustHandle(TransitionMerged, mergeAttrs(1))
	h.mustHandle(TransitionMerged, mergeAttrs(2))

	h.sender.fail = func(attempt int, _ ChannelRef) error {
		if attempt >= 2 {
			return errors.New("channel down")
		}
		return nil
	}
	h.clock.Advance(time.Minute)
	for i := 0; i < maxSendAttempts; i++ {
		h.flush(visits{})
	}
	if got := len(h.audit.withReason(ReasonSendFailed)); got != maxSendAttempts {
		t.Fatalf("send_failed rows = %d; want %d", got, maxSendAttempts)
	}
	if got := len(h.eng.Store().Bursts()); got != 1 {
		t.Fatalf("burst windows while attempts remain = %d; want the held summary", got)
	}

	// The next flush gives up instead of trying a sixth time.
	attempts := h.sender.attempts
	h.flush(visits{})
	if h.sender.attempts != attempts {
		t.Fatalf("a given-up summary was retried (attempts %d -> %d)", attempts, h.sender.attempts)
	}
	if got := len(h.audit.withReason(ReasonDeliveryUnknown)); got != 1 {
		t.Fatalf("delivery_unknown rows = %d; want 1 once the attempts are used", got)
	}
	if got := len(h.eng.Store().Bursts()); got != 0 {
		t.Fatalf("burst windows after giving up = %d; want 0", got)
	}
	occ := Occurrence(string(TransitionMerged), "acme/hive", 2, "", time.Time{})
	if entry, ok := h.eng.Store().Ledger(LedgerKey(occ, ChannelRef{Kind: ChannelNtfy})); !ok || entry.State != StateUnknown {
		t.Fatalf("ledger for PR #2 = %+v (ok=%v); want state unknown", entry, ok)
	}
}

func TestBurstHeldSummaryKeepsCollectingUntilItSends(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 1, burstPeriod: time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#1", "acme/hive#2", "acme/hive#3"}, map[string]EventPref{
		EventMerged: ntfyPref(),
	}))
	h.mustHandle(TransitionMerged, mergeAttrs(1))
	h.mustHandle(TransitionMerged, mergeAttrs(2))

	h.sender.fail = func(attempt int, _ ChannelRef) error {
		if attempt >= 2 {
			return errors.New("channel down")
		}
		return nil
	}
	h.clock.Advance(time.Minute)
	h.flush(visits{})

	// A new notice after the failed period must join the held summary,
	// not replace it with a fresh window that forgets PR #2.
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	w, ok := h.eng.Store().Burst(ChannelNtfy)
	if !ok || len(w.Items) != 2 {
		t.Fatalf("held window = %+v (ok=%v); want both queued items", w, ok)
	}

	h.sender.fail = nil
	h.flush(visits{})
	msgs := h.sender.sent()
	if len(msgs) != 2 {
		t.Fatalf("sends = %d; want the individual and one summary", len(msgs))
	}
	for _, want := range []string{"PR #2 merged", "PR #3 merged"} {
		if !strings.Contains(msgs[1].Body, want) {
			t.Errorf("summary is missing %q:\n%s", want, msgs[1].Body)
		}
	}
}
