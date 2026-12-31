package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	remediationUnsignedSHA = "4baf605211350000000000000000000000000000"
	remediationHeadSHA     = "31b218adefd40000000000000000000000000000"
)

// remediationCommit is the DCO app's individual remediation commit.
func remediationCommit(login, email, sha string) stageCommitFixture {
	return stageCommitFixture{sha: remediationHeadSHA, authorLogin: login, authorName: "Sam", authorEmail: email,
		message: "DCO Remediation Commit for Sam <" + email + ">\n\nI, Sam <" + email + ">, hereby add my Signed-off-by to this commit: " + sha +
			"\n\nSigned-off-by: Sam <" + email + ">"}
}

// hivecommons/hive#29175: hivecommons/vexa#144 repaired its one unsigned commit
// the way the DCO app offers and the check passed, yet every merge pass refused
// it with no_dco. The gate and the label agree on every case.
func TestDCORemediationCommit(t *testing.T) {
	const email = "sam@example.com"
	unsigned := stageCommitFixture{sha: remediationUnsignedSHA, authorLogin: "sam", authorName: "Sam", authorEmail: email, message: "Revert the change"}
	fix := remediationCommit("sam", email, remediationUnsignedSHA)
	check := func(status, conclusion, app string) []map[string]any {
		return []map[string]any{{"name": "DCO", "status": status, "conclusion": conclusion, "app": map[string]any{"slug": app}}}
	}
	passed := check("completed", "success", "dco")
	const allow = "allowRemediationCommits:\n  individual: true\n"
	onBehalf := fix
	onBehalf.message = strings.Replace(fix.message, "I, Sam", "On behalf of Sam <"+email+">, I, Alex", 1)
	unsignedFix := fix
	unsignedFix.message = strings.Split(fix.message, "\n\nSigned-off-by:")[0]
	otherLogin := fix
	otherLogin.authorLogin = "mallory"

	for _, tc := range []struct {
		name    string
		commits []stageCommitFixture
		config  string
		checks  []map[string]any
		signed  bool
		cached  bool
	}{
		{"repaired, allowed and passed", []stageCommitFixture{unsigned, fix}, allow, passed, true, true},
		{"the repository does not allow it", []stageCommitFixture{unsigned, fix}, "allowRemediationCommits:\n  thirdParty: true\n", passed, false, true},
		{"the repository has no DCO config", []stageCommitFixture{unsigned, fix}, "", passed, false, true},
		{"the check is red", []stageCommitFixture{unsigned, fix}, allow, check("completed", "action_required", "dco"), false, false},
		{"the check is running", []stageCommitFixture{unsigned, fix}, allow, check("in_progress", "", "dco"), false, false},
		{"the check is missing", []stageCommitFixture{unsigned, fix}, allow, nil, false, false},
		{"the check is a workflow job named DCO", []stageCommitFixture{unsigned, fix}, allow, check("completed", "success", "github-actions"), false, false},
		{"signed for somebody else", []stageCommitFixture{unsigned, onBehalf}, allow, passed, false, true},
		{"another author's remediation", []stageCommitFixture{unsigned, remediationCommit("alex", "alex@example.com", remediationUnsignedSHA)}, allow, passed, false, true},
		{"another account under the same email", []stageCommitFixture{unsigned, otherLogin}, allow, passed, false, true},
		{"the remediation is unsigned", []stageCommitFixture{unsigned, unsignedFix}, allow, passed, false, true},
		{"another commit is named", []stageCommitFixture{unsigned, remediationCommit("sam", email, "ffffffff")}, allow, passed, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hgithub.ResetREST404NegativeCacheForTest()
			api := &stageAPI{commitDetails: map[int][]stageCommitFixture{144: tc.commits}}
			api.extra = func(w http.ResponseWriter, r *http.Request) bool {
				switch {
				case strings.HasSuffix(r.URL.Path, "/contents/"+dcoAppConfigPath):
					if tc.config == "" || !strings.HasPrefix(r.URL.Path, "/repos/acme/widget/") {
						http.NotFound(w, r)
						return true
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "path": dcoAppConfigPath, "encoding": "", "content": tc.config})
				case strings.HasSuffix(r.URL.Path, "/commits/"+remediationHeadSHA+"/check-runs"):
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(tc.checks), "check_runs": tc.checks})
				default:
					return false
				}
				return true
			}
			srv := newStageAPI(t, api)
			defer srv.Close()
			e, _, store := newStageEngine(t, srv.URL, &contributorLaneClock{at: time.Now()})
			pr := &gh.PullRequest{Number: gh.Ptr(144), User: &gh.User{Login: gh.Ptr("sam")}, Head: &gh.PullRequestBranch{SHA: gh.Ptr(remediationHeadSHA)}}
			reason, err := e.contributorDCOGate(context.Background(), "acme", "widget", pr)
			if err != nil || (reason == "") != tc.signed {
				t.Fatalf("gate = %q, %v; want signed=%v", reason, err, tc.signed)
			}
			obs := stageObservation{Owner: "acme", Repo: "widget", Number: 144, HeadSHA: remediationHeadSHA, Author: "sam"}
			stats, err := e.stageDCO(context.Background(), store, stageKey("acme", "widget", 144), obs, StageLabelPolicy{})
			if err != nil || (dcoState(stats.total, stats.unsigned) == stagelabels.DCOYes) != tc.signed || stats.unsettled == tc.cached {
				t.Fatalf("stage stats = %+v, %v; want signed=%v cached=%v", stats, err, tc.signed, tc.cached)
			}
			if !tc.signed {
				if stats.unsignedCommits[0] != remediationUnsignedSHA {
					t.Fatalf("unsigned commits = %q, want %s first", stats.unsignedCommits, remediationUnsignedSHA)
				}
				if ask := dcoAsk(stageDetail{DCOTotal: 2, DCOUnsigned: 1, DCOUnsignedCommits: stats.unsignedCommits[:1]}); !strings.Contains(ask, shortSHA(remediationUnsignedSHA)) || !strings.Contains(ask, "git rebase --signoff") {
					t.Fatalf("ask %q names neither the commit nor the fix", ask)
				}
			}
		})
	}
}

// A head cached as unsigned before its unsigned commits were named is read once
// more, so a repair that is already there is seen without a new push.
func TestStageDCORereadsUnnamedUnsignedCommits(t *testing.T) {
	api := &stageAPI{commits: map[int][]string{31: {"fix: a"}}}
	srv := newStageAPI(t, api)
	defer srv.Close()
	e, _, store := newStageEngine(t, srv.URL, &contributorLaneClock{at: time.Now()})
	key := stageKey("acme", "widget", 31)
	store.Observe(key, stagelabels.ReviewPending, contributorLaneReasonNoVerdict)
	store.NoteDCO(key, "c0", 1, 1, 0, 0, false)
	store.NoteDCOSignoff(key, "c0", 0, 0)
	obs := stageObservation{Owner: "acme", Repo: "widget", Number: 31, HeadSHA: "c0", Author: "sam"}
	for _, pass := range []string{"unnamed", "named"} {
		stats, err := e.stageDCO(context.Background(), store, key, obs, StageLabelPolicy{})
		if err != nil || !reflect.DeepEqual(stats.unsignedCommits, []string{"c0"}) || api.commitReads != 1 {
			t.Fatalf("%s: stats=%+v err=%v reads=%d, want c0 named after one read", pass, stats, err, api.commitReads)
		}
		store.NoteDCOUnsignedCommits(key, "c0", stats.unsignedCommits)
	}
}
