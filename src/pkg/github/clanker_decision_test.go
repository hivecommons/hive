package github

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The decision table for the clanker-requested policy's close and report
// modes (hivecommons/hive#23935). Every row is one acceptance criterion
// from the spec's Modes, Who is approved, Always exempt, Closing and
// Report-only groups; the executor tests cover the GitHub effects.

var (
	decisionNow    = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	decisionBefore = decisionNow.Add(-2 * time.Hour)
	decisionAfter  = decisionNow.Add(5 * time.Minute)
)

func closePolicy() config.ClankerPolicy {
	return config.ClankerPolicy{Action: config.ClankerActionClose, Label: "clanker-requested"}
}

func parkPolicy() config.ClankerPolicy {
	return config.ClankerPolicy{Action: config.ClankerActionPark, Label: "clanker-requested"}
}

func reportPolicy() config.ClankerPolicy {
	return config.ClankerPolicy{Action: config.ClankerActionReport, Label: "clanker-requested"}
}

func offPolicy() config.ClankerPolicy {
	return config.ClankerPolicy{Action: config.ClankerActionOff, Label: "clanker-requested"}
}

func strangerFacts() ClankerPRFacts {
	return ClankerPRFacts{
		Repo: "org/a", Number: 7, AuthorLogin: "stranger", AuthorID: 42,
		AuthorType: "User", Association: "NONE", OpenedAt: decisionAfter,
	}
}

func unapproved() ClankerApproval {
	return ClankerApproval{Reasons: []ClankerReason{ClankerReasonNoAssociation, ClankerReasonNotOnAccountList}}
}

func approved() ClankerApproval { return ClankerApproval{Approved: true} }

func TestDecideClankerRequested_Table(t *testing.T) {
	tests := []struct {
		name      string
		policy    config.ClankerPolicy
		facts     ClankerPRFacts
		approval  ClankerApproval
		relay     bool
		entered   time.Time
		enteredOK bool
		want      ClankerOutcomeKind
	}{
		// Modes and scope.
		{"off does nothing", offPolicy(), strangerFacts(), unapproved(), false, decisionNow, true, ClankerOutcomeNone},
		{"park parks", parkPolicy(), strangerFacts(), unapproved(), false, decisionNow, true, ClankerOutcomePark},
		{"close after entry closes", closePolicy(), strangerFacts(), unapproved(), false, decisionNow, true, ClankerOutcomeClose},
		{"close before entry parks", closePolicy(), func() ClankerPRFacts { f := strangerFacts(); f.OpenedAt = decisionBefore; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomePark},
		{"close with no recorded entry parks", closePolicy(), strangerFacts(), unapproved(), false, time.Time{}, false, ClankerOutcomePark},
		{"report after entry would close", reportPolicy(), strangerFacts(), unapproved(), false, decisionNow, true, ClankerOutcomeWouldClose},
		{"report before entry does nothing", reportPolicy(), func() ClankerPRFacts { f := strangerFacts(); f.OpenedAt = decisionBefore; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomeNone},

		// Always exempt: automation and relay work, in every mode.
		{"bot author is never closed", closePolicy(), func() ClankerPRFacts { f := strangerFacts(); f.AuthorType = "Bot"; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomeNone},
		{"relay PR is never closed", closePolicy(), strangerFacts(), unapproved(), true, decisionNow, true, ClankerOutcomeNone},
		{"relay PR is never reported", reportPolicy(), strangerFacts(), unapproved(), true, decisionNow, true, ClankerOutcomeNone},

		// Approved authors are not parked either, and gaining approval is
		// not retroactive.
		{"approved author in close is untouched", closePolicy(), strangerFacts(), approved(), false, decisionNow, true, ClankerOutcomeNone},
		{"approved author in park is untouched", parkPolicy(), strangerFacts(), approved(), false, decisionNow, true, ClankerOutcomeNone},
		{"approved parked PR stays parked", closePolicy(), func() ClankerPRFacts { f := strangerFacts(); f.Labelled = true; return f }(), approved(), false, decisionNow, true, ClankerOutcomeNone},
		{"approved author reopening a policy-closed PR gets a cleanup", closePolicy(), func() ClankerPRFacts {
			f := strangerFacts()
			f.Labelled, f.ClosedByPolicy, f.HasReopen = true, true, true
			f.ReopenedBy = "stranger"
			return f
		}(), approved(), false, decisionNow, true, ClankerOutcomeReleaseCleanup},

		// A person's release is permanent.
		{"human label removal releases", closePolicy(), func() ClankerPRFacts { f := strangerFacts(); f.Labelled, f.HumanLabelRemoval = true, true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomeReleaseCleanup},
		{"human label removal without label left nothing to clean", closePolicy(), func() ClankerPRFacts { f := strangerFacts(); f.HumanLabelRemoval = true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomeNone},
		{"maintainer reopen of a policy-closed PR is a release", closePolicy(), func() ClankerPRFacts {
			f := strangerFacts()
			f.Labelled, f.ClosedByPolicy, f.HasReopen = true, true, true
			f.ReopenedBy = "maintainer"
			return f
		}(), unapproved(), false, decisionNow, true, ClankerOutcomeReleaseCleanup},
		{"maintainer reopen of a PR the policy did not close is not a release", closePolicy(), func() ClankerPRFacts {
			f := strangerFacts()
			f.HasReopen, f.ReopenedBy = true, "maintainer"
			f.OpenedAt = decisionBefore // the reopen predates entry: parked
			return f
		}(), unapproved(), false, decisionNow, true, ClankerOutcomePark},

		// An author's reopen of a policy-closed PR follows the current
		// action, without a second close notice.
		{"author reopen in close re-closes", closePolicy(), func() ClankerPRFacts {
			f := strangerFacts()
			f.ClosedByPolicy, f.HasReopen, f.ReopenedBy = true, true, "stranger"
			return f
		}(), unapproved(), false, decisionNow, true, ClankerOutcomeReclose},
		{"author reopen in park parks", parkPolicy(), func() ClankerPRFacts {
			f := strangerFacts()
			f.ClosedByPolicy, f.HasReopen, f.ReopenedBy = true, true, "stranger"
			return f
		}(), unapproved(), false, decisionNow, true, ClankerOutcomePark},
		{"author reopen in report would close", reportPolicy(), func() ClankerPRFacts {
			f := strangerFacts()
			f.ClosedByPolicy, f.HasReopen, f.ReopenedBy = true, true, "stranger"
			return f
		}(), unapproved(), false, decisionNow, true, ClankerOutcomeWouldClose},
		{"author reopen in off does nothing", offPolicy(), func() ClankerPRFacts {
			f := strangerFacts()
			f.ClosedByPolicy, f.HasReopen, f.ReopenedBy = true, true, "stranger"
			return f
		}(), unapproved(), false, decisionNow, true, ClankerOutcomeNone},

		// Losing approval never closes an open PR.
		{"lost approval in close parks", closePolicy(), func() ClankerPRFacts { f := strangerFacts(); f.SeenApproved = true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomePark},
		{"lost approval in park parks", parkPolicy(), func() ClankerPRFacts { f := strangerFacts(); f.SeenApproved = true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomePark},
		{"lost approval in report does nothing", reportPolicy(), func() ClankerPRFacts { f := strangerFacts(); f.SeenApproved = true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomeNone},
		{"lost approval in off does nothing", offPolicy(), func() ClankerPRFacts { f := strangerFacts(); f.SeenApproved = true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomeNone},

		// A PR the policy already parked stays parked; close does not close
		// its own backlog.
		{"parked PR in close mode stays parked", closePolicy(), func() ClankerPRFacts { f := strangerFacts(); f.Labelled = true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomePark},
		{"parked PR in report mode is left alone", reportPolicy(), func() ClankerPRFacts { f := strangerFacts(); f.Labelled = true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomeNone},
		{"policy-notice without label is never acted on again", closePolicy(), func() ClankerPRFacts { f := strangerFacts(); f.HasParkNotice = true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomeNone},

		// A failed check takes no action.
		{"failed approval check defers", closePolicy(), strangerFacts(), ClankerApproval{Failed: true}, false, decisionNow, true, ClankerOutcomeDefer},

		// Drafts are treated the same way.
		{"draft PR closes the same way", closePolicy(), func() ClankerPRFacts { f := strangerFacts(); f.Draft = true; return f }(), unapproved(), false, decisionNow, true, ClankerOutcomeClose},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DecideClankerRequested(tt.policy, tt.facts, tt.approval, tt.relay, tt.entered, tt.enteredOK)
			if got.Kind != tt.want {
				t.Fatalf("outcome = %q, want %q", got.Kind, tt.want)
			}
		})
	}
}

// TestDecideClankerRequested_ReasonsRecorded pins the fixed reason set the
// audit records: one code per source that failed.
func TestDecideClankerRequested_ReasonsRecorded(t *testing.T) {
	a := ClankerApproval{Reasons: []ClankerReason{ClankerReasonNoAssociation, ClankerReasonNotOnAccountList, ClankerReasonLoginUnverified}}
	out := DecideClankerRequested(closePolicy(), strangerFacts(), a, false, decisionNow, true)
	if out.Kind != ClankerOutcomeClose {
		t.Fatalf("outcome = %q, want close", out.Kind)
	}
	if got := ClankerReasonsText(out.Reasons); got != "no_association,not_on_account_list,login_unverified" {
		t.Fatalf("reasons = %q", got)
	}
}
