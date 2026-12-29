package github

import (
	"strings"
	"testing"
	"time"
)

// The exact sentence for what a blocked issue waits for. The reasons are the
// markers and sentences the live issues carry.
func TestBlockedSentence(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	owner := func(reason string) string { return blockedOwnerFilterReason(reason) }
	outside := func(reason string) string { return blockedOutsideFilterReason(reason) }
	for _, tc := range []struct {
		name, repo, body, reason, want string
	}{
		{"hive#26401, on an issue", "hivecommons/hive", "", "blocked on issue hivecommons/hive#26400", "Waiting for #26400 to be done."},
		{"hive#26400, on a date", "hivecommons/hive", "", owner("v5's end-of-life execution date (2027-02-05) has not arrived; the only present-day item is already covered"), "Waiting until 5 Feb 2027."},
		{"a recheck date", "acme/api", "", "blocked until 2027-02-05T00:00:00Z", "Waiting until 5 Feb 2027."},
		{"hive#24795, once its marker names the event", "hivecommons/hive", "", outside("Amp to ship an unattended mode"), "Waiting for Amp to ship an unattended mode."},
		{"hive#24795, as its comment puts it", "hivecommons/hive", "", outside("blocked on upstream Amp (a non-deprecated validated posture)"), "Waiting for Amp."},
		{"forager#337, in its own words", "hivecommons/forager", "It follows #335 and must not be started before #336 is merged.", "blocked", "Waiting for #336 to be done."},
		{"quorum-companion#194", "hivecommons/quorum-companion", "", owner("a person must run and record the consented real call; no agent or synthetic recording can stand in"), "Waiting for you: run and record the consented real call."},
		{"quorum-companion#153", "hivecommons/quorum-companion", "", owner("owner must create the self-signed certificate and add the three MACOS_SIGNING_* repository secrets (runbooks/macos-signing.md); v0.3.0 preparation is already merged"), "Waiting for you: create the self-signed certificate."},
		{"quorum-companion#247", "hivecommons/quorum-companion", "", owner("the first outside platform-verification report (a report of real use filed by someone who is not a project agent"), "Waiting for the first outside report."},
		{"quorum-companion#269", "hivecommons/quorum-companion", "", owner("the first request from someone on a non-shipping architecture (Intel Mac, Windows on Arm, or Linux aarch64) to use the companion"), "Waiting for the first request from someone on a non-shipping architecture."},
		{"quorum-companion#270", "hivecommons/quorum-companion", "", owner("waiting on the first residency report (the companion not running at call time costing a detection)"), "Waiting for the first residency report."},
		{"an owner's step", "acme/api", "", owner("grant the App workflows: write"), "Waiting for you: grant the App workflows: write."},
		{"a file", "acme/api", "", "blocked on artifact crash.log", "Waiting for the file crash.log to be attached."},
		{"another repository", "acme/api", "", "blocked on issue acme/web#4", "Waiting for acme/web#4 to be done."},
		{"a sentence of the body", "acme/api", "This stays blocked until the vendor publishes the schema.", "blocked", "Waiting until the vendor publishes the schema."},
		{"nothing", "acme/api", "Do the thing.", "blocked", BlockedReasonUnknown},
		{"an owner's step nobody named", "acme/api", "", owner(""), blockedOwnerUnknown},
	} {
		if tc.name == "a file" {
			tc.reason = blockedArtifactReasonPrefix + "crash.log"
		}
		got := BlockedSentence(tc.repo, BlockedWaitOf(tc.repo, tc.body, tc.reason), now)
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if n := len(strings.Fields(got)); n > blockedSentenceMaxWords {
			t.Errorf("%s: %d words: %q", tc.name, n, got)
		}
	}
	ref := func(numbers ...int) (out []BlockedRef) {
		for _, n := range numbers {
			out = append(out, BlockedRef{Repo: "acme/api", Number: n})
		}
		return out
	}
	for want, w := range map[string]BlockedWait{
		"Waiting for #335, then #336.":              {Refs: ref(335, 336), Chain: true},
		"Waiting for #335, then #336, then #337.":   {Refs: ref(335, 336, 337), Chain: true},
		"Waiting for #1 and #2 to be done.":         {Refs: ref(1, 2)},
		"Waiting for #1, #2 and 2 more to be done.": {Refs: ref(1, 2, 3, 4)},
	} {
		if got := BlockedSentence("acme/api", w, now); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// hivecommons/hive#27251 read "... validation run on a real.": a long clause is
// kept whole, never cut inside.
func TestBlockedSentenceIsNeverCutInsideAClause(t *testing.T) {
	event := "slice 6: a Quorum pod validation run on a real Kubernetes cluster with real Discord credentials — needs a person with a cluster"
	const want = "Waiting for slice 6: a Quorum pod validation run on a real Kubernetes cluster."
	if got := BlockedSentence("hivecommons/hive", BlockedWait{Event: event}, time.Now()); got != want {
		t.Fatalf("sentence = %q, want %q", got, want)
	}
}
