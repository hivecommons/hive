package delegatedecision

import (
	"strings"
	"testing"
)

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

// A review question on a PR that merely names a credential is a code
// question, not an owner ask. Two such PRs were parked owner-only by the
// bare word in the question, with a "rotate the token named in the title"
// note that named no token (hivecommons/hive#25414, #25422).
func TestOwnerOnlyPRQuestionNamingCredentialIsNotAnAsk(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"Should an unauthenticated, owner-approved external agent enrollment endpoint (new bearer-token issuer) land with a global 256-slot pending cap, or get a per-source limit first?",
		"Confirm that withholding the cluster GitHub App key from spokes that report a non-GitHub forge and no GitHub repos is the intended credential-delivery rule.",
	} {
		in := Input{Kind: KindPR, Number: 25414, Title: "fix: gate the App key per forge", Question: q, CIGreen: true}
		if OwnerOnly(in) {
			t.Errorf("question %q is a code decision, not an owner ask", q)
		}
		if d := Run(in); d.Rule == "owner-only" {
			t.Errorf("question %q decided owner-only: %+v", q, d)
		}
	}
}

// The explicit asks stay owner-only: a question addressed to the owner, a
// park reason that needs a credential, and a grant-shaped title.
func TestOwnerOnlyPRExplicitAskStillMatches(t *testing.T) {
	t.Parallel()
	for _, in := range []Input{
		{Kind: KindPR, Number: 50, Title: "fix: release job", Question: "This needs a new repository secret REGISTRY_TOKEN; can the owner add it?"},
		// provision/regenerate/renew are grant verbs in prOwnerGrantTitleRE,
		// so an ask phrased with them parks too.
		{Kind: KindPR, Number: 50, Title: "fix: release job", Question: "The owner must regenerate the client secret before this can merge."},
		{Kind: KindPR, Number: 50, Title: "fix: release job", Reasons: []string{"needs a PAT with packages:write"}},
		// A park reason is the lane's classification, so a credential named
		// there still parks owner-only even without an ask word.
		{Kind: KindPR, Number: 50, Title: "fix: release job", Reasons: []string{"GITHUB_TOKEN lacks packages:write"}},
		{Kind: KindPR, Number: 50, Title: "Add org membership for bot"},
	} {
		if !OwnerOnly(in) {
			t.Errorf("%+v asks the owner for a grant and must stay owner-only", in)
		}
	}
}

// Only the bare words token, secret and credential need ask wording in a PR
// question. Every other owner subject keeps the park: the auto-decide sweep
// has no guard of its own for these.
func TestOwnerOnlyPRQuestionOwnerSubjectsStayOwnerOnly(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"Is it OK to rotate the signing key?",
		"Should the reader role's RBAC be widened to list every namespace?",
		"May this PR change the repository settings?",
		"Is a PAT acceptable here instead of the App?",
		"Should branch protection be relaxed for this branch?",
	} {
		in := Input{Kind: KindPR, Number: 50, Title: "fix: release job", Question: q, CIGreen: true}
		if d := Run(in); d.Rule != "owner-only" {
			t.Errorf("question %q decided %q, want owner-only", q, d.Rule)
		}
	}
}

// A body that names credentials in passing asks the owner for nothing
// (hivecommons/quorum#263: "TTS credentials" parked a proposal); a body that
// asks for one does, and the answer repeats that line.
func TestOwnerOnlyReadsTheBodyForAnAsk(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"The bridge already holds the TTS credentials, so the companion only streams audio.",
		"Log lines must not print secrets.",
	} {
		if in := (Input{Kind: KindIssue, Number: 263, Title: "Speak replies in the meeting", Body: body}); OwnerOnly(in) {
			t.Errorf("%q is prose, not an ask", body)
		}
	}
	for _, body := range []string{
		"The release job needs a new secret for the registry.",
		"Add the NPM_TOKEN secret to the repository.",
		"The signing credential expired.",
		"Remove the old DEPLOY_KEY secret from the repository.",
		"Move the registry credentials to the org.",
		"Delete the leaked personal access token.",
		"The old webhook secret needs to be removed.",
	} {
		d := Run(Input{Kind: KindIssue, Number: 11, Title: "Release job red", Body: body})
		if d.Rule != "owner-only" || !strings.Contains(d.Text, strings.TrimSuffix(body, ".")) {
			t.Errorf("%q decided %q: %q, want owner-only repeating the ask", body, d.Rule, d.Text)
		}
	}
}
