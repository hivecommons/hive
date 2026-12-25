package agent

import (
	"strings"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/relaystats"
)

const (
	// sandboxFailureTailMax bounds the failure text attached to a report's
	// diagnostics (the tail keeps the verify command's last output).
	sandboxFailureTailMax = 1500
	// sandboxFailureKeySep joins the (repo, phase) parts of the condition key.
	sandboxFailureKeySep = "|"
)

// auditSandboxFailed audits a failed sandbox kick and reports the failure
// shapes that used to stay invisible upstream: a Job that hit its deadline, a
// publish.verify run that failed (a stuck hive-quality-verify Job, a pytest
// run broken by the relay or a proxy), and a clone-token mint that expired
// because the GitHub host did not answer (a forge-reachability fault, not a
// Job deadline). All are keyed per (repo, phase), with
// no agent or pod name, so one issue covers every agent and hive that hits
// the same wall. The diagnostics carry the failure tail and the relay's own
// refusal counts; observeCondition scrubs credentials from both.
func (m *Manager) auditSandboxFailed(name string, err error, timedOut bool, phase, repo string) {
	m.auditSandbox(name, "sandbox_failed", err.Error())
	class, message := classifySandboxFailure(err.Error(), timedOut)
	if class == "" {
		return
	}
	m.observeCondition(class, class+sandboxFailureKeySep+repo+sandboxFailureKeySep+phase, message, sandboxFailureDiagnostics(err.Error()))
}

// classifySandboxFailure maps a failed kick's error text to a report class
// and a stable message (no pod name, number or path), or "" when the failure
// is the agent's own outcome and not a sandbox fault.
func classifySandboxFailure(errText string, timedOut bool) (class, message string) {
	lower := strings.ToLower(errText)
	switch {
	case timedOut:
		return crux.ClassSandboxJobDeadlineExceeded, "sandbox job deadline exceeded: the Job was terminated at its deadline"
	case isCloneTokenMintDeadline(lower):
		return crux.ClassForgeUnreachable, "sandbox clone-token mint: github host unreachable (the mint's own deadline expired before a Job was launched)"
	case strings.Contains(lower, "deadlineexceeded"), strings.Contains(lower, "deadline exceeded"):
		return crux.ClassSandboxJobDeadlineExceeded, "sandbox job deadline exceeded: the Job was terminated at its deadline"
	case strings.Contains(lower, "verify failed") && !isTestAssertionFailure(lower):
		return crux.ClassSandboxVerifyFailed, "sandbox publish verify failed: a verify command failed in the sandbox"
	}
	return "", ""
}

// isCloneTokenMintDeadline reports whether a failed kick's error is a
// clone-token mint whose own deadline fired: the "minting clone token" wrap
// around a context deadline from the GitHub API call. The mint is hard-bounded
// by tokenMintTimeout (pkg/github) and runs in workspace prep, before any Job
// exists, so this deadline means the GitHub host did not answer in time — a
// forge-reachability fault, never a Job terminated at its deadline. Reporting
// it as the latter sent operators to the Job's timeout during an egress
// outage (hivecommons/hive#26710). A mint error without a deadline (a 403, a
// missing installation) is a different fault and stays unclassified here.
func isCloneTokenMintDeadline(lower string) bool {
	if !strings.Contains(lower, "minting clone token") {
		return false
	}
	return strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "deadlineexceeded")
}

// isTestAssertionFailure reports whether a verify failure carries a test
// runner's own failure summary (pytest's "short test summary info"). Those
// are the repo's tests failing, an agent outcome rather than a sandbox fault,
// unless the relay refused the run (proxy authentication required).
func isTestAssertionFailure(lower string) bool {
	return strings.Contains(lower, "short test summary info") && !strings.Contains(lower, "proxy authentication required")
}

// sandboxFailureDiagnostics is the redacted bundle attached to the report:
// the relay's refusal counts, then the tail of the failure text.
func sandboxFailureDiagnostics(errText string) string {
	var b strings.Builder
	if s := relaystats.Summary(); s != "" {
		b.WriteString(s)
		b.WriteByte('\n')
	}
	if len(errText) > sandboxFailureTailMax {
		errText = "..." + errText[len(errText)-sandboxFailureTailMax:]
	}
	b.WriteString("failure tail: ")
	b.WriteString(errText)
	return b.String()
}
