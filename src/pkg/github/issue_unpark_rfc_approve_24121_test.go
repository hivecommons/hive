package github

import (
	"strings"
	"testing"
)

// hivecommons/hive#24121: `/hive approve` on a Spek RFC at
// stage/018-open-for-discussion was ignored because the issue is never
// parked.

func openRFCIssue(number int, labels []string, comments ...unparkWireComment) unparkWireIssue {
	issue := blockedOnPRIssue(number, 0, labels, comments...)
	issue.Title = "RFC: release spek tasks"
	issue.Body = "spek:publish spek:plan\n\n- task one"
	issue.CommentCount = len(comments)
	return issue
}

func TestApproveOnOpenForDiscussionRFCAppliesApprovedDirection(t *testing.T) {
	issue := openRFCIssue(23935, []string{"stage/018-open-for-discussion"}, humanComment(2393501, "maintainer", "/hive approve"))
	rec, audited, _ := sweepLiftedDecision(t, issue, 2)

	if !labelPresent(rec.added[23935], HumanAckLabel) {
		t.Fatalf("expected %s applied, added %v", HumanAckLabel, rec.added[23935])
	}
	if len(rec.posted[23935]) != 1 || !strings.Contains(rec.posted[23935][0], unparkRFCApprovalReplyLead+"maintainer") {
		t.Fatalf("expected one approval reply over two passes, got %v", rec.posted[23935])
	}
	if len(audited) != 1 || audited[0].Actor != "maintainer" {
		t.Fatalf("expected one audit row, got %+v", audited)
	}
}

func TestApproveOnOpenForDiscussionRFCFromReaderIsIgnored(t *testing.T) {
	issue := openRFCIssue(23936, []string{"stage/018-open-for-discussion"}, humanComment(2393601, "drive-by", "/hive approve"))
	rec, audited, _ := sweepLiftedDecision(t, issue, 1)
	if len(rec.posted[23936]) != 0 || len(rec.added[23936]) != 0 || len(audited) != 0 {
		t.Fatalf("a commenter without write access gets nothing: posted %v added %v audited %+v", rec.posted[23936], rec.added[23936], audited)
	}
}

func TestApproveOnApprovedRFCIsLeftAlone(t *testing.T) {
	issue := openRFCIssue(23937, []string{HumanAckLabel}, humanComment(2393701, "maintainer", "/hive approve"))
	rec, _, _ := sweepLiftedDecision(t, issue, 1)
	if len(rec.posted[23937]) != 0 || len(rec.added[23937]) != 0 {
		t.Fatalf("an already approved RFC is not re-approved: posted %v added %v", rec.posted[23937], rec.added[23937])
	}
}
