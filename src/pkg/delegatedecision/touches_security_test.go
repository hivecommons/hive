package delegatedecision

import "testing"

func TestTouchesSecurityNeedsAnAsk(t *testing.T) {
	// The title and opening of hivecommons/hive#24795, blocked on an upstream
	// product.
	const amp = "Child of #23833. Amp remains deferred per the RFC document on the parent.\n\n" +
		"Before an Amp slice can land, both must be shown against the installed binary:\n\n" +
		"1. A documented per-run unattended posture. Either `--dangerously-allow-all` appears in `--help`, or a `--settings-file` containing `amp permissions` rules is verified to grant the posture per run.\n" +
		"2. A bad credential fails within a bounded time. Today a bogus `AMP_API_KEY` with `-x` produced nothing after 30 s."
	for _, tc := range []struct {
		name, title, body string
		labels            []string
		want              bool
	}{
		{name: "an upstream wait that mentions a credential", title: "[scanner] Amp backend is blocked until its unattended posture and bad-credential exit are verifiable", body: amp},
		{name: "a mention in the body", title: "Bridge drops messages", body: "The bridge holds the credentials."},
		{name: "a security label is not an ask", title: "Document the review lanes", labels: []string{"security"}},
		{name: "rotate a token", title: "Rotate the deploy token", want: true},
		{name: "a missing scope", title: "GITHUB_TOKEN lacks packages:write", want: true},
		{name: "branch protection", title: "Branch protection on main", want: true},
		{name: "grant in the body", title: "Publish the package", body: "Add an NPM secret to the repository.", want: true},
		{name: "expose a credential", title: "Print the token in the debug log", want: true},
		{name: "loosen a control", title: "Skip the security review for docs", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{Kind: KindIssue, Title: tc.title, Body: tc.body, Labels: tc.labels}
			if got := TouchesSecurity(in); got != tc.want {
				t.Fatalf("TouchesSecurity = %v, want %v", got, tc.want)
			}
		})
	}
}
