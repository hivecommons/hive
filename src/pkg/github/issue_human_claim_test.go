package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// humanClaimIssue describes the forge state behind IssueHumanClaimReason.
type humanClaimIssue struct {
	state     string
	assignees []string
	labels    []string
	// timeline events, as [event, subject, actor]: subject is the assignee
	// for (un)assigned and the label for (un)labeled.
	timeline [][3]string
	// at, when non-zero, is the created_at reported for every timeline
	// event, so a test can date a claim signal.
	at time.Time
	// comments, as [login, association, body].
	comments [][3]string
	// write maps a login to its repository permission.
	write map[string]string
}

func humanClaimServer(t *testing.T, in humanClaimIssue) *httptest.Server {
	t.Helper()
	if in.state == "" {
		in.state = "open"
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/issues/42":
			var as, ls []string
			for _, a := range in.assignees {
				as = append(as, fmt.Sprintf(`{"login":%q}`, a))
			}
			for _, l := range in.labels {
				ls = append(ls, fmt.Sprintf(`{"name":%q}`, l))
			}
			fmt.Fprintf(w, `{"number":42,"state":%q,"assignees":[%s],"labels":[%s]}`, in.state, strings.Join(as, ","), strings.Join(ls, ","))
		case r.URL.Path == "/repos/o/r/issues/42/timeline":
			var evs []string
			for _, e := range in.timeline {
				at := ""
				if !in.at.IsZero() {
					at = fmt.Sprintf(`,"created_at":%q`, in.at.UTC().Format(time.RFC3339))
				}
				switch e[0] {
				case "assigned", "unassigned":
					evs = append(evs, fmt.Sprintf(`{"event":%q,"assignee":{"login":%q},"actor":{"login":%q}%s}`, e[0], e[1], e[2], at))
				default:
					evs = append(evs, fmt.Sprintf(`{"event":%q,"label":{"name":%q},"actor":{"login":%q}%s}`, e[0], e[1], e[2], at))
				}
			}
			fmt.Fprintf(w, `[%s]`, strings.Join(evs, ","))
		case r.URL.Path == "/repos/o/r/issues/42/comments":
			var cs []string
			for _, c := range in.comments {
				cs = append(cs, fmt.Sprintf(`{"user":{"login":%q},"author_association":%q,"body":%q}`, c[0], c[1], c[2]))
			}
			fmt.Fprintf(w, `[%s]`, strings.Join(cs, ","))
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/collaborators/") && strings.HasSuffix(r.URL.Path, "/permission"):
			login := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/collaborators/"), "/permission")
			perm := in.write[login]
			if perm == "" {
				perm = "read"
			}
			fmt.Fprintf(w, `{"permission":%q,"role_name":%q,"user":{"login":%q}}`, perm, perm, login)
		default:
			http.NotFound(w, r)
		}
	}))
}

func humanClaimReasonFor(t *testing.T, in humanClaimIssue, holder string) string {
	t.Helper()
	srv := humanClaimServer(t, in)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetAppBotLogin("hive-app[bot]")
	got, err := c.IssueHumanClaimReason(context.Background(), "o/r", 42, holder)
	if err != nil {
		t.Fatalf("IssueHumanClaimReason: %v", err)
	}
	return got
}

// The operator's dispatcher claims with `gh issue edit --add-assignee` plus a
// plain "Claimed; fix in progress." comment and no ledger entry: an assignee
// set by an owner/maintainer on an open issue is a human claim.
func TestIssueHumanClaim_AssigneeSetByMaintainerPlusPlainComment(t *testing.T) {
	got := humanClaimReasonFor(t, humanClaimIssue{
		assignees: []string{"andy"},
		timeline:  [][3]string{{"assigned", "andy", "andy"}},
		comments:  [][3]string{{"andy", "MEMBER", "Claimed; fix in progress."}},
		write:     map[string]string{"andy": "admin"},
	}, "karibhou")
	want := claims.HumanClaimReason("assigned", "andy")
	if got != want {
		t.Fatalf("reason = %q, want %q", got, want)
	}
	if login, ok := claims.ParseHumanClaimReason(got); !ok || login != "andy" {
		t.Fatalf("reason %q does not parse back to the person", got)
	}
}

func TestIssueHumanClaim_AssigneeAlonePlusCommentAloneAndLabel(t *testing.T) {
	// The assignee alone (no comment) is enough.
	if got := humanClaimReasonFor(t, humanClaimIssue{
		assignees: []string{"andy"},
		timeline:  [][3]string{{"assigned", "andy", "andy"}},
		write:     map[string]string{"andy": "write"},
	}, "karibhou"); got != claims.HumanClaimReason("assigned", "andy") {
		t.Fatalf("assignee alone: %q", got)
	}
	// A `/claim` comment from a maintainer (no assignee).
	if got := humanClaimReasonFor(t, humanClaimIssue{
		comments: [][3]string{{"andy", "OWNER", "/claim\nworking on this"}},
	}, "karibhou"); got != claims.HumanClaimReason("/claim comment", "andy") {
		t.Fatalf("/claim comment: %q", got)
	}
	// hive/claimed-by-human applied by hand by a maintainer.
	if got := humanClaimReasonFor(t, humanClaimIssue{
		labels:   []string{"hive/claimed-by-human"},
		timeline: [][3]string{{"labeled", "hive/claimed-by-human", "andy"}},
		write:    map[string]string{"andy": "maintain"},
	}, "karibhou"); got != claims.HumanClaimReason("hive/claimed-by-human label", "andy") {
		t.Fatalf("hand-applied label: %q", got)
	}
}

// hivecommons/hive#26367: the owner's sessions and the owner's relays share
// one login, so the login alone cannot tell the owner's claim from a relay's
// work. A self-assignment is the person claiming and holds a relay working
// under that same login — the hand-off reading (someone else assigned the
// holder) does not apply, because the assignee assigned themself.
func TestIssueHumanClaim_OwnerSelfAssignmentHoldsSameLoginRelay(t *testing.T) {
	got := humanClaimReasonFor(t, humanClaimIssue{
		assignees: []string{"andy"},
		timeline:  [][3]string{{"assigned", "andy", "andy"}},
		write:     map[string]string{"andy": "admin"},
	}, "andy")
	want := claims.HumanClaimReason("assigned", "andy")
	if got != want {
		t.Fatalf("reason = %q, want %q", got, want)
	}
	if login, ok := claims.ParseHumanClaimReason(got); !ok || login != "andy" {
		t.Fatalf("reason %q does not parse back to the owner", got)
	}
}

// The self-assignment holds for a bounded time only
// (humanSelfAssignmentTTL): an assignment is standing state the owner may
// never clear, so past the bound the issue is work for any relay under the
// login again.
func TestIssueHumanClaim_OwnerSelfAssignmentIsBounded(t *testing.T) {
	fresh := humanClaimReasonFor(t, humanClaimIssue{
		assignees: []string{"andy"},
		timeline:  [][3]string{{"assigned", "andy", "andy"}},
		at:        time.Now().Add(-time.Hour),
		write:     map[string]string{"andy": "admin"},
	}, "andy")
	if fresh != claims.HumanClaimReason("assigned", "andy") {
		t.Fatalf("recent self-assignment: reason = %q, want the owner's claim", fresh)
	}
	stale := humanClaimReasonFor(t, humanClaimIssue{
		assignees: []string{"andy"},
		timeline:  [][3]string{{"assigned", "andy", "andy"}},
		at:        time.Now().Add(-humanSelfAssignmentTTL - time.Minute),
		write:     map[string]string{"andy": "admin"},
	}, "andy")
	if stale != "" {
		t.Fatalf("self-assignment older than %s: reason = %q, want none", humanSelfAssignmentTTL, stale)
	}
}

// The self-assignment rule does not leak into the hand-off it carves out of:
// an assignee who IS the holder because a maintainer assigned them is still
// the maintainer handing the issue over, not a claim against the holder —
// and a self-assignment by a login without write access is nobody's claim.
func TestIssueHumanClaim_SameLoginHandOffStillNoClaim(t *testing.T) {
	if got := humanClaimReasonFor(t, humanClaimIssue{
		assignees: []string{"karibhou"},
		timeline:  [][3]string{{"assigned", "karibhou", "andy"}},
		write:     map[string]string{"andy": "admin"},
	}, "karibhou"); got != "" {
		t.Fatalf("hand-off to the holder: reason = %q, want none", got)
	}
	if got := humanClaimReasonFor(t, humanClaimIssue{
		assignees: []string{"stranger"},
		timeline:  [][3]string{{"assigned", "stranger", "stranger"}},
	}, "stranger"); got != "" {
		t.Fatalf("self-assignment without write access: reason = %q, want none", got)
	}
}

func TestIssueHumanClaim_NotAClaim(t *testing.T) {
	cases := map[string]humanClaimIssue{
		"the hive's own App assigned it": {
			assignees: []string{"someone"},
			timeline:  [][3]string{{"assigned", "someone", "hive-app[bot]"}},
		},
		"the contributor's own assignment": {
			assignees: []string{"karibhou"},
			timeline:  [][3]string{{"assigned", "karibhou", "andy"}},
			write:     map[string]string{"andy": "admin"},
		},
		"assigned by a user without write access": {
			assignees: []string{"stranger"},
			timeline:  [][3]string{{"assigned", "stranger", "stranger"}},
		},
		"label applied by the hive": {
			labels:   []string{"hive/claimed-by-human"},
			timeline: [][3]string{{"labeled", "hive/claimed-by-human", "hive-app[bot]"}},
		},
		"claim comment from an outside commenter": {
			comments: [][3]string{{"stranger", "NONE", "/claim"}},
		},
		"claim comment withdrawn": {
			comments: [][3]string{{"andy", "OWNER", "/claim"}, {"andy", "OWNER", "/unclaim"}},
		},
		"unassigned since": {
			assignees: nil,
			timeline:  [][3]string{{"assigned", "andy", "andy"}, {"unassigned", "andy", "andy"}},
			write:     map[string]string{"andy": "admin"},
		},
		"closed issue": {
			state:     "closed",
			assignees: []string{"andy"},
			timeline:  [][3]string{{"assigned", "andy", "andy"}},
			write:     map[string]string{"andy": "admin"},
		},
		"the contributor's own claim comment": {
			comments: [][3]string{{"karibhou", "COLLABORATOR", "/claim"}},
		},
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if got := humanClaimReasonFor(t, in, "karibhou"); got != "" {
				t.Fatalf("reason = %q, want none", got)
			}
		})
	}
}

func TestIssueHumanClaim_VerdictIsCached(t *testing.T) {
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/comments") {
			fmt.Fprint(w, `[]`)
			return
		}
		reads++
		fmt.Fprint(w, `{"number":42,"state":"open"}`)
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	for i := 0; i < 3; i++ {
		if _, err := c.IssueHumanClaimReason(context.Background(), "o/r", 42, "karibhou"); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 1 {
		t.Fatalf("forge reads = %d, want 1 (cached for %s)", reads, humanClaimCacheTTL)
	}
}

// A live ledger claim by a person or by one of the hive's own agents is read
// without a forge round trip (hivecommons/hive#18900): adoption does not open
// a copy beside work either already holds. A hive agent's claim is not a
// human-claim reason, so it never triggers the contributor yank.
func TestIssueHumanClaim_LedgerClaimsByPersonAndHiveAgent(t *testing.T) {
	srv := humanClaimServer(t, humanClaimIssue{})
	defer srv.Close()
	for kind, want := range map[string]string{
		"human": claims.HumanClaimReason("claimed in the ledger", "andy"),
		"agent": claims.ReasonHiveClaim + ": scanner",
	} {
		t.Run(kind, func(t *testing.T) {
			c := issueTestClient(t, srv.URL)
			identity := "andy"
			if kind == "agent" {
				identity = "scanner"
			}
			c.SetIssueClaimLedger(func(repo string, number int) (issueclaim.Claim, bool) {
				return issueclaim.Claim{Identity: identity, Kind: kind, ExpiresAt: time.Now().Add(time.Hour), Source: issueclaim.SourceLease}, true
			})
			got, err := c.IssueHumanClaimReason(context.Background(), "o/r", 42, "karibhou")
			if err != nil || got != want {
				t.Fatalf("reason = %q, %v; want %q", got, err, want)
			}
			if kind == "agent" {
				if _, human := claims.ParseHumanClaimReason(got); human {
					t.Fatalf("a hive agent's claim %q must not parse as a human claim", got)
				}
			}
		})
	}
}

// An author assigning an issue to themself while filing it is not a claim;
// assigning themself later is (hivecommons/hive#26654).
func TestAssignedWhileFiling(t *testing.T) {
	filed := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	issue := &gh.Issue{User: &gh.User{Login: gh.Ptr("andy")}, CreatedAt: &gh.Timestamp{Time: filed}}
	cases := map[string]struct {
		assignee, actor string
		after           time.Duration
		want            bool
	}{
		"author while filing":     {"andy", "andy", 2 * time.Second, true},
		"author later":            {"andy", "andy", time.Hour, false},
		"maintainer while filing": {"andy", "bea", 2 * time.Second, false},
		"author assigns another":  {"bea", "andy", 2 * time.Second, false},
	}
	for name, tc := range cases {
		if got := assignedWhileFiling(issue, tc.assignee, claimEvent{actor: tc.actor, at: filed.Add(tc.after)}); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}
