package delegatedecision

import "testing"

// Change #3: an item whose subject is a token, secret, RBAC/permission check,
// branch protection, Private Vulnerability Reporting, repository setting,
// credential or rotation is the owner's alone. The delegate sets owner-only,
// labels it needs-owner and never offers or auto-approves — an "approved"
// label nobody can act on would be worse than parking it (#25600 token
// rotate, #25271 RBAC check, historical #872/#3652/#621 repo settings).
func TestOwnerOnlyMarkersAreShortCircuited(t *testing.T) {
	t.Parallel()
	titles := []string{
		"Rotate the deploy token",
		"RBAC check for the writes role",
		"Enable branch protection on main",
		"Update repo settings to require reviews",
		"Rotate the release credential",
		"Private Vulnerability Reporting is disabled",
	}
	for _, title := range titles {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			in := Input{Kind: KindIssue, Number: 40, Title: title}
			if !OwnerOnly(in) {
				t.Fatalf("OwnerOnly(%q) = false, want true", title)
			}
			d := Run(in)
			if d.Verdict != VerdictOwnerOnly || d.Rule != "owner-only" || !d.KeepsPark {
				t.Fatalf("%q: decision = %+v, want owner-only that keeps the park", title, d)
			}
			var added []string
			for _, a := range d.Actions {
				if a.Kind == ActionLabelsAdd {
					added = append(added, a.Labels...)
				}
				switch a.Kind {
				case ActionCommentDecision, ActionApproveReview, ActionAdoptSupersede, ActionCloseDuplicate:
					t.Errorf("%q: owner-only must never act or approve: %+v", title, a)
				}
			}
			if !hasAnyLabel(added, LabelNeedsOwner) {
				t.Errorf("%q: needs-owner not among the labels added: %v", title, added)
			}
		})
	}
}

// A hive-config change that happens to mention branch protection stays a
// policy recommendation (the owner confirms those), not an owner-only hold.
func TestHiveConfigBranchProtectionStaysPolicy(t *testing.T) {
	t.Parallel()
	in := Input{Kind: KindIssue, Number: 10, Title: "Change hive.yaml branch protection defaults"}
	if !HivePolicyChange(in) {
		t.Fatalf("hive.yaml change = %+v, want a hive-policy change", in)
	}
	if d := Run(in); d.Rule != "hive-policy" {
		t.Fatalf("decision = %+v, want hive-policy", d)
	}
}

// The owner-marker short-circuit must not turn a PR whose title merely names
// the topic into an owner ask (hivecommons/hive#19226): a code review is not
// "set the credential named in the title".
func TestOwnerMarkerDoesNotCatchCodeReviewTitles(t *testing.T) {
	t.Parallel()
	in := Input{Kind: KindPR, Number: 88, Title: "credential stripping for http clients", CIGreen: true}
	if OwnerOnly(in) {
		t.Fatalf("a PR naming a credential topic is code review, not an owner ask: %+v", in)
	}
}
