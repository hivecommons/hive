package github

import (
	"testing"
	"time"
)

// hivecommons/hive#27304: prow mirrors do-not-merge/work-in-progress onto
// every draft. The sweep read that exempt label as a hold, so a draft whose
// issue a merged PR had already closed got no notice and no close, only the
// audit record "held; awaiting an operator decision".

func TestSupersessionSweep_WIPMirrorLabelIsNotAHold27304(t *testing.T) {
	wip := []string{"size/S", wipMirrorLabel}

	// close_contributor_prs on. First pass: the grace notice, as on any
	// other superseded PR.
	res, obs := runAutoCloseSweep(t, supersessionPRFixture{Labels: wip}, autoCloseEnabled)
	if len(res.Commented) != 1 || res.Commented[0].Action != SupersessionActionCommentedGrace {
		t.Fatalf("a superseded draft got no grace notice: %+v", res)
	}
	if len(obs.comments[12]) != 1 {
		t.Fatalf("grace notice comments = %v, want one", obs.comments[12])
	}

	// A later pass, the grace window over with no reply: closed and labelled.
	body := obs.comments[12][0]
	res, obs = runAutoCloseSweep(t, supersessionPRFixture{
		Labels:   wip,
		Comments: []supersessionCommentFixture{noticeComment(body, time.Now().Add(-25*time.Hour))},
	}, autoCloseEnabled)
	if len(res.Closed) != 1 || len(obs.closed) != 1 || obs.closed[0] != 12 {
		t.Fatalf("a superseded draft past its grace window stayed open: result=%+v closed=%v", res, obs.closed)
	}
	if got := obs.labels[12]; len(got) != 1 || got[0] != SupersededLabel {
		t.Fatalf("labels = %v, want %s", got, SupersededLabel)
	}
}

// The close stays opt-in (supersession_sweep.close_contributor_prs, off by
// default): with it off a superseded draft gets the notice and is never
// closed, however old the notice is.
func TestSupersessionSweep_WIPDraftIsNotClosedWithTheKnobOff27304(t *testing.T) {
	wip := []string{"size/S", wipMirrorLabel}
	res, obs := runAutoCloseSweep(t, supersessionPRFixture{Labels: wip}, SupersessionSweepOptions{})
	if len(res.Commented) != 1 || len(obs.comments[12]) != 1 {
		t.Fatalf("a superseded draft got no notice with the close off: %+v comments=%v", res, obs.comments[12])
	}
	if len(res.Closed) != 0 || len(obs.closed) != 0 {
		t.Fatalf("the sweep closed a contributor draft with close_contributor_prs off: %v", obs.closed)
	}
	grace := graceNoticeBody(t)
	res, obs = runAutoCloseSweep(t, supersessionPRFixture{
		Labels:   wip,
		Comments: []supersessionCommentFixture{noticeComment(grace, time.Now().Add(-25*time.Hour))},
	}, SupersessionSweepOptions{})
	if len(res.Closed) != 0 || len(obs.closed) != 0 {
		t.Fatalf("the sweep closed a contributor draft with close_contributor_prs off: %v", obs.closed)
	}
}

// A deliberate hold still stops every write, and the audit record says a
// person is awaited, which is what makes the tracker row ask.
func TestSupersessionSweep_HoldStillStopsWrites27304(t *testing.T) {
	for _, label := range []string{"do-not-merge/hold", "hold", "do-not-merge/needs-rebase"} {
		t.Run(label, func(t *testing.T) {
			var audited []SupersessionSweepEvent
			opts := autoCloseEnabled
			opts.Audit = func(e SupersessionSweepEvent) { audited = append(audited, e) }
			res, obs := runAutoCloseSweep(t, supersessionPRFixture{Labels: []string{"size/S", wipMirrorLabel, label}}, opts)
			if res.Actions() != 0 || len(obs.comments[12]) != 0 || len(obs.closed) != 0 || len(obs.labels[12]) != 0 {
				t.Fatalf("the sweep wrote on a held PR: result=%+v comments=%v closed=%v labels=%v", res, obs.comments[12], obs.closed, obs.labels[12])
			}
			if len(audited) != 1 || audited[0].Action != SupersessionActionDetectedContributor || audited[0].Reason != SupersessionHeldReason || audited[0].CloserPR != 22 {
				t.Fatalf("audit = %+v, want one detection awaiting an operator", audited)
			}
		})
	}
}

func TestSupersessionSweepHeld27304(t *testing.T) {
	c := &Client{}
	c.SetExemptLabels([]string{"wontfix"})
	cases := []struct {
		labels []string
		want   bool
	}{
		{nil, false},
		{[]string{"size/S"}, false},
		{[]string{wipMirrorLabel}, false},
		{[]string{"Do-Not-Merge/Work-In-Progress"}, false},
		{[]string{wipMirrorLabel, "do-not-merge/hold"}, true},
		{[]string{"do-not-merge"}, true},
		{[]string{"hold"}, true},
		{[]string{wipMirrorLabel, "wontfix"}, true},
	}
	for _, tc := range cases {
		if got := c.supersessionSweepHeld(tc.labels); got != tc.want {
			t.Errorf("supersessionSweepHeld(%v) = %v, want %v", tc.labels, got, tc.want)
		}
	}
}
