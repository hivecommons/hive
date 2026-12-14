package github

import (
	"context"
	"strings"
	"testing"
)

// `/hive approve` accepts the recommendation a park names. On
// projectbluefin/server#385 the park ended "maintainers should decide
// whether to adopt this tooling or keep the existing model": no
// recommendation, so approve has nothing to accept and must not un-park the
// issue with the decision "go with the recommendation".

func approveOn(t *testing.T, body string) (*IssueUnparkSweepResult, *unparkServer) {
	t.Helper()
	return approveCommandOn(t, body, "/hive approve")
}

func approveCommandOn(t *testing.T, body, command string) (*IssueUnparkSweepResult, *unparkServer) {
	t.Helper()
	issue := unparkWireIssue{
		Number:   9,
		Title:    "parked",
		Body:     body,
		User:     wireUser{Login: "reporter"},
		Labels:   []wireLabel{{Name: "stage/045-needs-decision"}},
		Comments: []unparkWireComment{humanComment(31, "maintainer", command)},
	}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return result, rec
}

func TestApproveWithoutRecommendationKeepsThePark(t *testing.T) {
	result, rec := approveOn(t, "Maintainers should decide whether to adopt this tooling or keep the existing model.")
	if len(result.Unparked) != 0 || len(rec.removed[9]) != 0 || len(rec.added[9]) != 0 {
		t.Fatalf("approve with nothing to approve un-parked: unparked=%+v removed=%v added=%v", result.Unparked, rec.removed[9], rec.added[9])
	}
	var reply string
	for _, body := range rec.posted[9] {
		if strings.Contains(body, unparkReplyMarkerPrefix) {
			reply = body
		}
	}
	for _, want := range []string{"names none", "stays parked", "`/hive decision <your instructions>`"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q: %v", want, rec.posted[9])
		}
	}
	if strings.Contains(reply, unparkAcceptedMarker) {
		t.Fatalf("refusal carries the accepted marker:\n%s", reply)
	}
	// The notice offers no approve here either, so the two agree.
	for _, body := range rec.posted[9] {
		if strings.Contains(body, unparkNoticeMarker) && strings.Contains(body, "/hive approve") {
			t.Fatalf("notice offers /hive approve with no recommendation:\n%s", body)
		}
	}
}

func TestApproveRecordsWhatTheMenuOffers(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"options, no recommendation", "Option A: keep the pin\nOption B: drop it\n", "go with option A: keep the pin"},
		{"recommended option", "Option A: keep the pin\nOption B: drop it\n\nRecommendation: option B.\n", "go with the recommendation (option B: drop it)"},
		{"recommendation, no options", "We recommend pinning 3.14 as the floor.", "go with the recommendation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, _ := approveOn(t, tc.body)
			if len(result.Unparked) != 1 || result.Unparked[0].Decision != tc.want {
				t.Fatalf("decision = %+v, want %q", result.Unparked, tc.want)
			}
		})
	}
}

// hivecommons/hive#23246 (seen on projectbluefin/utah#2036): when a park
// names no recommendation and a trusted maintainer replies `/hive approve`
// with written instructions, treat it as `/hive decision <instructions>` so
// the issue un-parks with those instructions recorded and say so in the reply.
func TestApproveWithInstructionsWithoutRecommendationUnparksAsDecision(t *testing.T) {
	const (
		parkBody  = "Maintainers should decide how to handle the kernel-devel download fallback."
		firstLine = "the Koji signature-cache fallback for the kernel-devel download, as recommended above."
		comment   = "/hive approve " + firstLine + "\n\nUse the Koji signature-cache fallback method and keep the GPG signature check."
	)
	issue := unparkWireIssue{
		Number:   9,
		Title:    "parked",
		Body:     parkBody,
		User:     wireUser{Login: "reporter"},
		Labels:   []wireLabel{{Name: NeedsDecisionStageLabel}, {Name: issueNeedsDecisionLabel}},
		Comments: []unparkWireComment{humanComment(31, "maintainer", comment)},
	}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 1 {
		t.Fatalf("expected issue un-parked, got unparked=%+v posted=%v", result.Unparked, rec.posted[9])
	}
	if result.Unparked[0].Actor != "maintainer" || result.Unparked[0].Decision != firstLine {
		t.Fatalf("unparked event = %+v, want actor=maintainer decision=%q", result.Unparked[0], firstLine)
	}
	if !labelPresent(rec.removed[9], issueNeedsDecisionLabel) {
		t.Fatalf("expected %s removed, got %v", issueNeedsDecisionLabel, rec.removed[9])
	}
	if !labelPresent(rec.added[9], HumanAckLabel) {
		t.Fatalf("expected %s added, got %v", HumanAckLabel, rec.added[9])
	}
	var reply string
	for _, body := range rec.posted[9] {
		if strings.Contains(body, unparkReplyMarkerPrefix+"31 -->") {
			reply = body
		}
	}
	for _, want := range []string{
		unparkAcceptedMarker,
		"Un-parked by @maintainer. Decision: " + firstLine,
		unparkApproveAsDecisionNote,
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q:\n%s", want, reply)
		}
	}
	for _, reject := range []string{"names none", "stays parked"} {
		if strings.Contains(reply, reject) {
			t.Fatalf("accepted reply must not contain refusal text %q:\n%s", reject, reply)
		}
	}
}

// Trailing text only on a later line (e.g. a sign-off like "thanks") or bare
// punctuation after `/hive approve` is not written instructions, so a park
// with no recommendation stays parked.
func TestApproveWithoutInstructionsStillRefusesOnNoRecommendation(t *testing.T) {
	const parkBody = "Maintainers should decide whether to adopt this tooling or keep the existing model."
	for _, tc := range []struct {
		name, command string
	}{
		{"sign-off on next line", "/hive approve\nthanks"},
		{"bare punctuation", "/hive approve ."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, rec := approveCommandOn(t, parkBody, tc.command)
			if len(result.Unparked) != 0 || len(rec.removed[9]) != 0 || len(rec.added[9]) != 0 {
				t.Fatalf("expected park to stay: unparked=%+v removed=%v added=%v", result.Unparked, rec.removed[9], rec.added[9])
			}
			var reply string
			for _, body := range rec.posted[9] {
				if strings.Contains(body, unparkReplyMarkerPrefix+"31 -->") {
					reply = body
				}
			}
			for _, want := range []string{"names none", "stays parked"} {
				if !strings.Contains(reply, want) {
					t.Fatalf("reply missing %q:\n%s", want, reply)
				}
			}
			if strings.Contains(reply, unparkAcceptedMarker) {
				t.Fatalf("refusal must not carry accepted marker:\n%s", reply)
			}
		})
	}
}

func TestApproveWithInstructionsAppliesDecisionGuardsAndTrust(t *testing.T) {
	const parkBody = "Maintainers should decide how to proceed."

	t.Run("close instruction stays refused", func(t *testing.T) {
		result, rec := approveCommandOn(t, parkBody, "/hive approve close this issue as superseded")
		if len(result.Unparked) != 0 || len(rec.removed[9]) != 0 || len(rec.added[9]) != 0 {
			t.Fatalf("close instruction must not un-park: unparked=%+v removed=%v added=%v", result.Unparked, rec.removed[9], rec.added[9])
		}
		var reply string
		for _, body := range rec.posted[9] {
			if strings.Contains(body, unparkReplyMarkerPrefix+"31 -->") {
				reply = body
			}
		}
		for _, want := range []string{"not closed", "stays open"} {
			if !strings.Contains(reply, want) {
				t.Fatalf("reply missing %q:\n%s", want, reply)
			}
		}
		if strings.Contains(reply, unparkAcceptedMarker) {
			t.Fatalf("close refusal must not carry accepted marker:\n%s", reply)
		}
	})

	t.Run("no-agent-work instruction keeps issue out of queue", func(t *testing.T) {
		result, rec := approveCommandOn(t, parkBody, "/hive approve no-work already handled out of band")
		if len(result.Unparked) != 0 || result.Replies != 1 {
			t.Fatalf("expected no-work reply without un-park: unparked=%+v replies=%d", result.Unparked, result.Replies)
		}
		if labelPresent(rec.added[9], HumanAckLabel) {
			t.Fatalf("no-work decision must not apply %s: added=%v", HumanAckLabel, rec.added[9])
		}
		var reply string
		for _, body := range rec.posted[9] {
			if strings.Contains(body, unparkReplyMarkerPrefix+"31 -->") {
				reply = body
			}
		}
		for _, want := range []string{"no agent work", "Decision: no-work already handled out of band"} {
			if !strings.Contains(reply, want) {
				t.Fatalf("reply missing %q:\n%s", want, reply)
			}
		}
	})

	t.Run("untrusted commenter is ignored", func(t *testing.T) {
		issue := unparkWireIssue{
			Number:   9,
			Title:    "parked",
			Body:     parkBody,
			User:     wireUser{Login: "reporter"},
			Labels:   []wireLabel{{Name: NeedsDecisionStageLabel}},
			Comments: []unparkWireComment{humanComment(31, "outsider", "/hive approve use the Koji fallback")},
		}
		server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"outsider": "read"})
		c := newTestClient(t, server, "org", []string{"repo"})
		result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if len(result.Unparked) != 0 || result.Replies != 0 || len(rec.added[9]) != 0 || len(rec.removed[9]) != 0 {
			t.Fatalf("untrusted comment must be ignored: unparked=%+v replies=%d added=%v removed=%v",
				result.Unparked, result.Replies, rec.added[9], rec.removed[9])
		}
		for _, body := range rec.posted[9] {
			if strings.Contains(body, unparkReplyMarkerPrefix) {
				t.Fatalf("untrusted comment must get no reply:\n%s", body)
			}
		}
	})
}

func TestApproveWithInstructionsLabelDrivenApproval(t *testing.T) {
	const (
		parkBody = "Maintainers should decide how to handle the kernel-devel download fallback."
		decision = "use the Koji signature-cache fallback"
	)
	issue := unparkWireIssue{
		Number:   41,
		Title:    "parked",
		Body:     parkBody,
		User:     wireUser{Login: "reporter"},
		Labels:   []wireLabel{{Name: NeedsDecisionStageLabel}, {Name: issueNeedsDecisionLabel}},
		Comments: []unparkWireComment{humanComment(410, laWriter, "/hive approve "+decision)},
	}
	c, rec := laServer(t, []unparkWireIssue{issue})
	rec.timelines[41] = []unparkWireTimelineEvent{
		labeledAt(1, laHive, issueNeedsDecisionLabel, laBase),
		labeledAt(2, laHive, NeedsDecisionStageLabel, laBase),
	}
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		LabelDriven:   func(string) bool { return true },
		LabelApproval: laPolicyFn(laPolicy(), true),
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 1 || result.Unparked[0].Decision != decision {
		t.Fatalf("unparked = %+v, want decision %q", result.Unparked, decision)
	}
	if !labelPresent(rec.added[41], HumanAckLabel) {
		t.Fatalf("expected %s added, got %v", HumanAckLabel, rec.added[41])
	}
	var reply string
	for _, body := range rec.posted[41] {
		if strings.Contains(body, unparkReplyMarkerPrefix+"410 -->") {
			reply = body
		}
	}
	for _, want := range []string{unparkAcceptedMarker, "Approved by @" + laWriter + ". Decision: " + decision, unparkApproveAsDecisionNote} {
		if !strings.Contains(reply, want) {
			t.Fatalf("label-driven reply missing %q:\n%s", want, reply)
		}
	}
}
