package dashboard

import "github.com/hivecommons/hive/pkg/github"

// Reviewer App identity fallback advisory (#20153 requirement 8). When
// github.identities.reviewer is configured but its key, installation or token
// mint is unusable, or agents share the dev UID, boot leaves the reviewer
// unset and reviews keep posting as the author App. That is a safe state, so
// the check warns rather than fails.

// healthCheckReviewerIdentity is the check name both health surfaces use.
const healthCheckReviewerIdentity = "reviewer_identity"

// reviewerIdentityCheck returns the reviewer_identity check, ok=false when no
// fallback was recorded (identity loaded or not configured).
func reviewerIdentityCheck() (status, detail string, ok bool) {
	reason, fellBack := github.ReviewerIdentityFallback()
	if !fellBack {
		return "", "", false
	}
	return "warn", "reviewer App identity (github.identities.reviewer) is configured but not in use; reviews fall back to the author App: " + reason, true
}

// UIDIsolationExpected reports whether this deployment runs agents on
// per-agent UIDs (see uidIsolationExpected), honouring the test seam. The
// reviewer App identity loads only when it is true (#20153 requirement 7).
func UIDIsolationExpected() bool {
	if uidIsolationExpectedFn != nil {
		return uidIsolationExpectedFn()
	}
	return uidIsolationExpected()
}
