package github

import (
	"context"
	"strings"
	"testing"
)

// hivecommons/hive#23115: projectbluefin/media-writer#474 was `blocked` with
// the "What to reply" notice offering `/hive decision`. The blocked sweep
// lifted the park when the PR merged and left the notice; the maintainer's
// `/hive decision` posted after that got no reply, no audit row and no
// effect, because the sweep read commands only on parked issues.

func unblockedIssueWithNotice(number int, comments ...unparkWireComment) unparkWireIssue {
	issue := blockedOnPRIssue(number, 0, []string{"bug"})
	notice := hiveNotice(int64(number*10+1), unparkNoticeBody(issue.Body))
	unblocked := hiveNotice(int64(number*10+2), blockedPRSettledNote("org/repo#473", ""))
	issue.Comments = append([]unparkWireComment{notice, unblocked}, comments...)
	issue.CommentCount = len(issue.Comments)
	return issue
}

func sweepLiftedDecision(t *testing.T, issue unparkWireIssue, passes int) (*unparkServer, []IssueUnparkEvent, *IssueUnparkSweepResult) {
	t.Helper()
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "admin"})
	rec.postAuthor = "hive[bot]"
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetHiveIdentity(HiveIdentity{AppLogin: "hive[bot]"})
	var audited []IssueUnparkEvent
	var result *IssueUnparkSweepResult
	for range passes {
		var err error
		result, err = c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
			Audit: func(e IssueUnparkEvent) { audited = append(audited, e) },
		})
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
	}
	return rec, audited, result
}

func TestDecisionAfterUnblockIsRecordedOnce(t *testing.T) {
	issue := unblockedIssueWithNotice(474, humanComment(4740, "maintainer", "/hive decision Make rollback tell the user what it restored"))
	rec, audited, _ := sweepLiftedDecision(t, issue, 2)

	if len(rec.posted[474]) != 1 {
		t.Fatalf("expected exactly one reply over two passes, got %d: %v", len(rec.posted[474]), rec.posted[474])
	}
	reply := rec.posted[474][0]
	for _, want := range []string{unparkReplyMarkerPrefix + "4740 ", unparkAcceptedMarker, unparkLiftedDecisionReplyLead + "maintainer", "Make rollback tell the user what it restored"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q:\n%s", want, reply)
		}
	}
	if !isUnparkAcceptedReply(reply) {
		t.Fatalf("verified close must read the reply as an accepted decision:\n%s", reply)
	}
	if !labelPresent(rec.added[474], HumanAckLabel) {
		t.Fatalf("expected %s applied, added %v", HumanAckLabel, rec.added[474])
	}
	if len(audited) != 1 || audited[0].Number != 474 || audited[0].Actor != "maintainer" || audited[0].Decision != "Make rollback tell the user what it restored" {
		t.Fatalf("expected one audit row for the decision, got %+v", audited)
	}
	if len(rec.removed[474]) != 0 {
		t.Fatalf("an issue that is not parked has no label to remove, removed %v", rec.removed[474])
	}
}

func TestDecisionOnUnparkedIssueWithoutNoticeIsIgnored(t *testing.T) {
	issue := blockedOnPRIssue(475, 0, []string{"bug"}, humanComment(4750, "maintainer", "/hive decision do it differently"))
	issue.CommentCount = 1
	rec, audited, _ := sweepLiftedDecision(t, issue, 1)
	if len(rec.posted[475]) != 0 || len(rec.added[475]) != 0 || len(audited) != 0 {
		t.Fatalf("an issue the hive never parked is left alone: posted %v added %v audited %+v", rec.posted[475], rec.added[475], audited)
	}
}

func TestDecisionAfterUnblockFromReaderIsIgnored(t *testing.T) {
	issue := unblockedIssueWithNotice(476, humanComment(4760, "drive-by", "/hive decision ship it"))
	rec, audited, _ := sweepLiftedDecision(t, issue, 1)
	if len(rec.posted[476]) != 0 || len(rec.added[476]) != 0 || len(audited) != 0 {
		t.Fatalf("a commenter without write access gets nothing: posted %v added %v audited %+v", rec.posted[476], rec.added[476], audited)
	}
}

// A close request takes the parked path's dispatch (answerDecisionVerb): the
// close refusal once, and no direction recorded.
func TestCloseDecisionAfterUnblockIsRefused(t *testing.T) {
	issue := unblockedIssueWithNotice(478, humanComment(4780, "maintainer", "/hive decision close this"))
	rec, audited, _ := sweepLiftedDecision(t, issue, 2)
	if len(rec.posted[478]) != 1 || !strings.Contains(rec.posted[478][0], unparkCloseDecisionReply) {
		t.Fatalf("expected the close refusal once, got %v", rec.posted[478])
	}
	if strings.Contains(rec.posted[478][0], unparkLiftedDecisionReplyLead) || len(rec.added[478]) != 0 || len(audited) != 0 {
		t.Fatalf("a refused close records no direction: posted %v added %v audited %+v", rec.posted[478], rec.added[478], audited)
	}
}

// A parked issue keeps the parked path: the decision un-parks it.
func TestDecisionOnParkedIssueStillUnparks(t *testing.T) {
	issue := blockedOnPRIssue(477, 0, []string{"blocked"}, humanComment(4770, "maintainer", "/hive decision go ahead with B"))
	issue.CommentCount = 1
	rec, _, result := sweepLiftedDecision(t, issue, 1)
	if len(result.Unparked) != 1 || result.Unparked[0].Number != 477 {
		t.Fatalf("expected the parked issue un-parked, got %+v", result.Unparked)
	}
	if !labelPresent(rec.removed[477], "blocked") {
		t.Fatalf("expected `blocked` removed, removed %v", rec.removed[477])
	}
	joined := strings.Join(rec.posted[477], "\n")
	if !strings.Contains(joined, unparkAcceptedReplyLead+"maintainer") || strings.Contains(joined, unparkLiftedDecisionReplyLead) {
		t.Fatalf("expected the parked un-park reply, got %v", rec.posted[477])
	}
}
