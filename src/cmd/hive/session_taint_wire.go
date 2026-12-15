package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"strings"

	"github.com/hivecommons/hive/crux/sessiontaint"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/ioscan"
)

// canaryTaintOrigin is the origin recorded on the `secret` label a canary hit
// sets. It is the logscrub category name of the planted marker, never the
// token itself.
const canaryTaintOrigin = "hive-canary"

// sandboxKickPromptTrigger is the trigger the agent runtime passes to the
// record-prompt callback when a sandboxed kick starts (crux/agent
// startSandboxKickLocked). It is the host's kick-start signal for source S0,
// on every backend and on the sidecar runtime alike.
const sandboxKickPromptTrigger = "sandbox-kick"

// sessionTaintObserver returns the process-wide observe-only session taint
// observer (#18987, phase 0), building it on first use. It is nil unless
// `session_taint.enabled` is true, and every sessiontaint method is a no-op on
// nil, so a hive that sets nothing records nothing. The observer is shared by
// every GitHub client rebuild, so labels survive a credential re-delivery; a
// config change takes effect at the next restart.
func (b *boot) sessionTaintObserver() *sessiontaint.Observer {
	b.sessionTaintOnce.Do(func() {
		if b.cfg == nil {
			return
		}
		cfg := b.cfg.SessionTaint
		b.sessionTaint = sessiontaint.New(sessiontaint.Options{
			Enabled:             cfg.Enabled,
			MaxSessions:         cfg.MaxSessionsOrDefault(),
			MaxLabelsPerSession: cfg.MaxLabelsPerSessionOrDefault(),
			MaxDecisions:        cfg.MaxDecisionsOrDefault(),
			Logger:              b.logger,
			Audit:               b.sessionTaintAudit,
		})
	})
	return b.sessionTaint
}

// sessionTaintAudit writes one observer entry to the audit log. The detail
// carries labels and ids only.
func (b *boot) sessionTaintAudit(agent, action, detail string) {
	if b.dashSrv == nil {
		return
	}
	b.dashSrv.AuditLog(agent, action, detail, agent)
}

// recordCanaryTaint is source S3: a canary hit means the agent whose token it
// is has been exposed to a secret-shaped marker. Observe only.
func (b *boot) recordCanaryTaint(leak ioscan.CanaryLeak) {
	b.sessionTaintObserver().RecordLabel(leak.Agent, sessiontaint.LabelSecret, canaryTaintOrigin, sessiontaint.SourceCanaryHit)
}

// proxyBodyTaintOrigin is the origin recorded on a label the proxy's
// response-body observation sets. It names the surface, never the content:
// ioscan findings keep only a bounded masked snippet, and this function stores
// none of it.
const proxyBodyTaintOrigin = "github-body"

// maxDecompressedProxyBody bounds how much of a compressed read body is
// inflated before scanning, so a compression bomb cannot exhaust memory.
const maxDecompressedProxyBody = 1024 * 1024

// taintProxyResponseBody is the proxy's ResponseBodyTaint (GHSA-p6f6-3vf2-p93w
// follow-up, #24004): it shape-scans the relayed body of an issue, pull or
// comment read and records a label on the consuming session. The response
// itself has already been delivered unchanged; only the observe-only observer
// is touched, so the existing taint policy decides what the agent may do later.
// With session taint off the observer is nil and this returns immediately.
func (b *boot) taintProxyResponseBody(agent, path, contentEncoding string, body []byte) {
	obs := b.sessionTaintObserver()
	if obs == nil || agent == "" || len(body) == 0 {
		return
	}
	text, ok := decodeProxyBody(body, contentEncoding)
	if !ok {
		// A body in an encoding this observer cannot decode is not scanned;
		// the next observation of a plain body still runs. Listed as a
		// follow-up gap in the changelog fragment.
		return
	}
	v := ioscan.ScanInput(string(text))
	if v.HasCriticalInjection() {
		// A body carrying instruction-override text means the session's state
		// cannot be trusted; `unknown` is the existing fail-closed label.
		obs.RecordLabel(agent, sessiontaint.LabelUnknown, proxyBodyTaintOrigin, sessiontaint.SourceProxyRead)
	}
	if hasSecretFinding(v) {
		obs.RecordLabel(agent, sessiontaint.LabelSecret, proxyBodyTaintOrigin, sessiontaint.SourceProxyRead)
	}
	b.logger.Debug("proxy: observed untrusted read body for session taint",
		"agent", agent, "path", path, "findings", len(v.Findings))
}

// decodeProxyBody returns the body as text when it is plain or gzip-encoded,
// and ok=false for any other encoding.
func decodeProxyBody(body []byte, contentEncoding string) ([]byte, bool) {
	enc := strings.ToLower(strings.TrimSpace(contentEncoding))
	if enc == "" || enc == "identity" {
		return body, true
	}
	if enc != "gzip" {
		return nil, false
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, false
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxDecompressedProxyBody))
	if err != nil {
		return nil, false
	}
	return out, true
}

// hasSecretFinding reports whether a verdict found a credential-shaped value.
func hasSecretFinding(v ioscan.Verdict) bool {
	for _, f := range v.Findings {
		if f.Kind == ioscan.KindSecret {
			return true
		}
	}
	return false
}

// recordPromptCallback is the agent runtime's record-prompt callback. With
// session taint off it is exactly the dashboard's RecordPrompt, as before;
// with it on, a sandboxed kick start also runs source S0 off the caller's
// goroutine, since the runtime calls this with its lock held and S0 may make
// a visibility lookup.
func (b *boot) recordPromptCallback() func(agent, trigger, prompt string) {
	record := b.dashSrv.RecordPrompt
	if b.sessionTaintObserver() == nil {
		return record
	}
	return func(agent, trigger, prompt string) {
		record(agent, trigger, prompt)
		if trigger == sandboxKickPromptTrigger {
			go b.recordKickTargetTaint(agent)
		}
	}
}

// recordKickTargetTaint is source S0: a sandboxed kick whose target is a
// private repository sets private-repo(owner/repo) on the agent's session.
// The target is the project's primary repo, the one the runtime clones for a
// sandboxed kick. Visibility is looked up with the hive's own credential; a
// repo off GitHub, a missing client or a failed lookup counts as private.
// Observe only.
func (b *boot) recordKickTargetTaint(agent string) {
	obs := b.sessionTaintObserver()
	if obs == nil {
		return
	}
	name := b.projectCtx.PrimaryRepo()
	if name == "" {
		return
	}
	ctx := b.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	client := b.ghClient
	recordKickTargetTaint(obs, agent, b.projectCtx.Org+"/"+name, func(repo string) bool {
		if !b.cfg.RepoOnGitHub(repo) {
			return true
		}
		return client.TaintSourceRepoPrivate(ctx, repo)
	})
}

// recordKickTargetTaint records the S0 label when isPrivate says the target
// is private. Only the owner/repo id is stored. Safe on a nil observer.
func recordKickTargetTaint(obs *sessiontaint.Observer, agent, repo string, isPrivate func(repo string) bool) {
	if obs == nil || !isPrivate(repo) {
		return
	}
	obs.RecordLabel(agent, sessiontaint.LabelPrivateRepo, repo, sessiontaint.SourceKickTarget)
}

// sessionTaintView converts the observer's state into the read-only GET
// /api/session-taint view (#20799, phase 1). With the feature off it reports
// Enabled false and nothing else. Only ids, label kinds and timestamps are
// copied; the store holds no credential, body or file content.
func (b *boot) sessionTaintView() dashboard.SessionTaintView {
	obs := b.sessionTaintObserver()
	if obs == nil {
		return dashboard.SessionTaintView{}
	}
	st := obs.Stats()
	view := dashboard.SessionTaintView{
		Enabled:         true,
		Sessions:        []dashboard.SessionTaintSession{},
		Recent:          make([]dashboard.SessionTaintDecision, 0, len(st.Recent)),
		WouldAct:        st.WouldAct,
		SinksObserved:   st.SinksObserved,
		SinksClean:      st.SinksClean,
		SessionsEvicted: st.SessionsEvicted,
		LabelsDropped:   st.LabelsDropped,
	}
	for _, sess := range obs.Sessions() {
		labels := make([]dashboard.SessionTaintLabel, 0, len(sess.Labels))
		for _, l := range sess.Labels {
			labels = append(labels, dashboard.SessionTaintLabel{
				Kind: string(l.Label), Origin: l.Origin, Source: string(l.Source), FirstSeen: l.FirstSeen,
			})
		}
		view.Sessions = append(view.Sessions, dashboard.SessionTaintSession{Agent: sess.Agent, Labels: labels})
	}
	for _, d := range st.Recent {
		view.Recent = append(view.Recent, dashboard.SessionTaintDecision{
			At: d.At, Agent: d.Agent, Rule: d.Rule, Verdict: string(d.Verdict), Sink: string(d.Sink),
			DestRepo: d.DestRepo, Label: string(d.Label), Origin: d.Origin,
		})
	}
	return view
}
