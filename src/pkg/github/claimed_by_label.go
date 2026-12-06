package github

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// The `hive/claimed-by-<who>` "who" modifier. One rule for the suffix lives
// in pkg/claims (ClaimedByPrefix): the generic `human` for any claim with a
// human behind it, the agent name for hive-agent claims, never a login and
// never a backend name. The writers here enforce it; the issue reconciler
// heals the malformed backend-named form a hand-applied label can introduce
// and swaps the retired per-login spelling of the live holder for the
// generic label.

// ApplyClaimedByLabel puts the claim's own claimed-by label on the issue (one
// label per party): backend-named `hive/claimed-by-*` labels, a sibling
// replica's label in the same lane (scanner-2 when scanner holds it), and this
// holder's retired per-login label are removed and the derived one is added
// when absent. Other parties' labels are left alone — a person's label
// survives a contributor's claim, matching healBackendClaimedByLabels and
// RemoveClaimedByLabel. An agent claim also clears the generic human label
// when trusted App comments show the latest human-principal marker has a
// matching release; a missing or unreleased marker is not evidence that
// another party's label is stale. A claim with no usable holder
// (claims.ClaimedByLabel == "") only
// strips backend-named labels. Returns the labels it removed and whether it
// added one.
func (c *Client) ApplyClaimedByLabel(ctx context.Context, repo string, number int, claim claims.Claim) (removed []string, added bool, err error) {
	if c == nil {
		return nil, false, ErrNoGitHubClient
	}
	want := c.claimLabel(claim.Holder, claim.Kind)
	legacy := ""
	if claim.Kind != claims.KindAgent {
		legacy = claims.LegacyClaimedByLabel(claim.Holder)
	}
	owner, name := c.splitRepo(repo)
	labeler := c.StageLabeler()
	current, err := labeler.Labels(ctx, owner, name, number)
	if err != nil {
		return nil, false, err
	}
	// Do not infer a release from the new agent claim or from TTL expiry:
	// another party's label is only stale with explicit release evidence.
	staleHuman := false
	if claim.Kind == claims.KindAgent && want != "" && issueHasLabel(current, claims.ClaimedByHumanLabel) {
		staleHuman, err = c.humanClaimReleased(ctx, owner, name, number)
		if err != nil {
			return nil, false, err
		}
	}
	have := false
	for _, l := range current {
		if !claims.IsClaimedByLabel(l) {
			continue
		}
		if want != "" && strings.EqualFold(l, want) {
			have = true
			continue
		}
		if !claims.ClaimedByLabelIsBackend(l) && !(legacy != "" && strings.EqualFold(l, legacy)) &&
			!(staleHuman && claims.IsClaimedByHumanLabel(l)) &&
			!(claim.Kind == claims.KindAgent && c.isSameLaneAgentLabel(l, claim.Holder)) {
			continue
		}
		if rerr := labeler.RemoveLabel(ctx, owner, name, number, l); rerr != nil {
			return removed, false, rerr
		}
		removed = append(removed, l)
	}
	if want == "" || have {
		return removed, false, nil
	}
	if err := labeler.AddLabels(ctx, owner, name, number, []string{want}); err != nil {
		return removed, false, err
	}
	return removed, true, nil
}

// humanClaimReleased reads fresh evidence rather than the live-claim cache:
// the agent's new marker may already be the latest claim overall, hiding the
// previous human claim and its release. Keep human claims and release markers
// in forge order so Latest still rejects stale or unrelated releases and a
// newer human re-claim supersedes an earlier release. Only our trusted App's
// comments can authorize removing a human label.
func (c *Client) humanClaimReleased(ctx context.Context, owner, repo string, number int) (bool, error) {
	comments, err := c.listIssueComments(ctx, owner, repo, number)
	if err != nil {
		return false, err
	}
	var bodies []string
	// The claim ledger (claims.LedgerMarker) is one comment rewritten per
	// transition: once released it carries only the release marker, the
	// human claim it ended no longer appears anywhere. A ledger whose
	// current state is a human release is a released human claim.
	ledgerReleasedHuman := false
	for _, comment := range comments {
		if !c.isTrustedAppBotCommentAuthor(comment) {
			continue
		}
		body := comment.GetBody()
		if rel, ok := issueclaim.ParseReleaseMarker(body); ok {
			bodies = append(bodies, body)
			if strings.Contains(body, claims.LedgerMarker) {
				ledgerReleasedHuman = humanClaimKind(rel.Kind)
			}
			continue
		}
		marker, ok := issueclaim.ParseMarker(body)
		if !ok {
			continue
		}
		if humanClaimKind(marker.Kind) {
			bodies = append(bodies, body)
		} else if strings.Contains(body, claims.LedgerMarker) {
			ledgerReleasedHuman = claims.LedgerHumanReleased(body)
		}
	}
	latest, found := issueclaim.Latest(bodies, 0)
	if !found {
		return ledgerReleasedHuman, nil
	}
	return latest.Released, nil
}

// humanClaimKind reports whether kind names a human principal: a person, a
// relay contributor or an external bot acting for one.
func humanClaimKind(kind string) bool {
	return strings.EqualFold(kind, string(claims.KindHuman)) ||
		strings.EqualFold(kind, string(claims.KindContributor)) || strings.EqualFold(kind, string(claims.KindExternal))
}

// RemoveClaimedByLabel removes the claimed-by label(s) derived from claim:
// the current one and, for a human-principal claim, the retired per-login
// spelling. It never touches another holder's label: an agent's
// `hive/claimed-by-scanner` survives the release of a human claim on the
// same issue.
func (c *Client) RemoveClaimedByLabel(ctx context.Context, repo string, number int, claim claims.Claim) error {
	if c == nil {
		return ErrNoGitHubClient
	}
	for _, label := range c.claimedByLabels(claim) {
		if err := c.RemoveLabel(ctx, repo, number, label); err != nil {
			return err
		}
	}
	return nil
}

// healBackendClaimedByLabels replaces a backend-named `hive/claimed-by-*`
// label (`-copilot`, `-claude`, `-pi`, …) on an issue the reconciler sees
// with the label of its live claim holder, or just removes it when the issue
// carries no live claim. When the live holder is a human principal, its
// retired per-login label (`hive/claimed-by-<login>`) is swapped for the
// generic `hive/claimed-by-human` the same way. Only those forms are
// touched: an unrelated label is left alone even when it is not the live
// holder, because an issue may legitimately carry one label per party (a
// human's and a contributor's). Returns how many labels it rewrote.
func healBackendClaimedByLabels(ctx context.Context, client *Client, in IssueStageInput, logger *slog.Logger) int {
	want, legacy := "", ""
	if in.Bucket == workBucketClaimed && in.ClaimedBy != "" {
		live := claims.Claim{Holder: in.ClaimedBy, Kind: claims.Kind(strings.ToLower(in.ClaimKind))}
		want = client.claimLabel(live.Holder, live.Kind)
		if live.Kind != claims.KindAgent {
			legacy = claims.LegacyClaimedByLabel(live.Holder)
		}
	}
	var bad []string
	for _, l := range in.Labels {
		if claims.ClaimedByLabelIsBackend(l) || (legacy != "" && strings.EqualFold(l, legacy)) {
			bad = append(bad, l)
		}
	}
	if len(bad) == 0 || client == nil {
		return 0
	}
	healed := 0
	for _, l := range bad {
		if err := client.RemoveLabel(ctx, in.Repo, in.Number, l); err != nil {
			if logger != nil {
				logger.Warn("claimed-by label: removing backend-named label failed", "repo", in.Repo, "issue", in.Number, "label", l, "error", err)
			}
			continue
		}
		healed++
	}
	if want != "" && !issueHasLabel(in.Labels, want) {
		if err := client.AddLabels(ctx, in.Repo, in.Number, []string{want}); err != nil && logger != nil {
			logger.Warn("claimed-by label: adding holder label failed", "repo", in.Repo, "issue", in.Number, "label", want, "error", err)
		}
	}
	if logger != nil && healed > 0 {
		logger.Info("claimed-by label healed", "repo", in.Repo, "issue", in.Number, "removed", bad, "added", want)
	}
	return healed
}

// removeSiblingReplicaLabels removes a per-replica claimed-by label left by a
// sibling of the LIVE holder's lane (scanner-2's label while scanner holds the
// claim) and keeps the lane's shared label. A lost claim race used to leave
// exactly that debris on an issue that then carries an in-progress stage, and
// the lapsed-claim sweep skips those issues, so the in-progress sweep owns
// this cleanup. Returns the labels it removed.
func removeSiblingReplicaLabels(ctx context.Context, client *Client, repo string, number int, labels []string, live issueclaim.Claim, logger *slog.Logger) []string {
	if client == nil || live.Identity == "" || !strings.EqualFold(live.Kind, string(claims.KindAgent)) {
		return nil
	}
	keep := client.claimLabel(live.Identity, claims.KindAgent)
	var debris []string
	for _, l := range labels {
		if strings.EqualFold(l, keep) || !client.isSameLaneAgentLabel(l, live.Identity) {
			continue
		}
		debris = append(debris, l)
	}
	if len(debris) == 0 {
		return nil
	}
	if err := client.RemoveLabelsFresh(ctx, repo, number, debris...); err != nil { // writeback:gated — the stage labeler it writes through consults the gate
		if logger != nil {
			logger.Warn("claimed-by label: removing sibling replica label failed",
				"repo", repo, "issue", number, "labels", debris, "error", err)
		}
		return nil
	}
	if logger != nil {
		logger.Info("claimed-by label: sibling replica claim label removed",
			"repo", repo, "issue", number, "labels", debris, "holder", live.Identity)
	}
	return debris
}

// removeLapsedClaimedByLabels takes this hive's agent `hive/claimed-by-<agent>`
// labels off an issue the reconciler sees that carries no live claim: no
// live `hive:claim` marker or assignee on the forge and no live claim in the
// hub's ledger (issueClaimFor; with no ledger installed, the forge alone).
// The ledger's release hook removes the labels of the claims it holds, but a
// label written without one — a `claim` request on an issue no kick listed
// to the agent, governor.claims off, a release hook whose write failed —
// had no other remover, so parked issues kept a lapsed agent's label for
// good (projectbluefin/utah#10 and #855: hive/claimed-by-scanner long after
// its claim lapsed). Every issue the cycle saw is visited, held and parked
// ones included; nothing is kicked.
//
// Only labels naming one of agents — the lane's shared label or a
// per-replica spelling from before replicas shared labels — are candidates:
// the generic human label, a retired per-login label and another hive's agent
// label are never touched. A live agent claim also licenses removing a
// SIBLING replica's label in the same lane (debris from a lost claim race),
// while the holder's own lane label stays. An issue still wearing an
// in-progress stage label is left to the in-progress sweep, which owns the
// start mark that label stands for. A claim read failure keeps the labels
// (fail closed). Returns how many labels it removed.
func removeLapsedClaimedByLabels(ctx context.Context, client *Client, in IssueStageInput, agents []string, now time.Time, logger *slog.Logger) int {
	if client == nil || len(agents) == 0 || hasInProgressTrigger(in.Labels) {
		return 0
	}
	var stale []string
	seen := map[string]bool{}
	for _, l := range in.Labels {
		if !claims.IsClaimedByLabel(l) || claims.IsClaimedByHumanLabel(l) {
			continue
		}
		for _, agent := range agents {
			// Both the shared lane label and the per-replica spelling a hive
			// wrote before replicas shared one label are candidates, so debris
			// from a scaled-down replica is swept too.
			suffix := claims.ClaimedBySuffix(agent, claims.KindAgent)
			if suffix == claims.ClaimedByFallback {
				continue
			}
			if strings.EqualFold(l, client.claimLabel(agent, claims.KindAgent)) ||
				strings.EqualFold(l, claims.ClaimedByPrefix+suffix) {
				if !seen[strings.ToLower(l)] {
					seen[strings.ToLower(l)] = true
					stale = append(stale, l)
				}
				break
			}
		}
	}
	if len(stale) == 0 {
		return 0
	}
	// The longer of the claim and agent TTLs: a marker is only ever clamped
	// shorter, and a label must not come off while its claim may be live.
	_, ttl := client.issueClaimsSetting()
	if agentTTL := client.inProgressSetting().TTL; agentTTL > ttl {
		ttl = agentTTL
	}
	owner, name := client.splitRepo(in.Repo)
	issue := Issue{Repo: in.Repo, Number: in.Number, UpdatedAt: in.UpdatedAt, Assignees: in.Assignees}
	liveClaim, live, err := client.issueClaimFor(ctx, owner, name, &issue, ttl, now)
	if err != nil {
		if logger != nil {
			logger.Warn("claimed-by label: claim read failed; keeping the label this cycle",
				"repo", in.Repo, "issue", in.Number, "labels", stale, "error", err)
		}
		return 0
	}
	if live {
		// A live sibling replica in the same lane means a label naming one of
		// the OTHER replicas is debris from a lost claim race: remove it while
		// keeping the holder's shared lane label. A live claim in another lane
		// (or by a human) never licenses touching these labels.
		if liveClaim.Kind != string(claims.KindAgent) {
			return 0
		}
		keep := client.claimLabel(liveClaim.Identity, claims.KindAgent)
		var debris []string
		for _, l := range stale {
			if !strings.EqualFold(l, keep) && client.isSameLaneAgentLabel(l, liveClaim.Identity) {
				debris = append(debris, l)
			}
		}
		if len(debris) == 0 {
			return 0
		}
		stale = debris
	}
	if err := client.RemoveLabelsFresh(ctx, in.Repo, in.Number, stale...); err != nil { // writeback:gated — the stage labeler it writes through consults the gate
		if logger != nil {
			logger.Warn("claimed-by label: removing lapsed agent label failed", "repo", in.Repo, "issue", in.Number, "labels", stale, "error", err)
		}
		return 0
	}
	if logger != nil {
		logger.Info("claimed-by label: stale agent claim label removed", "repo", in.Repo, "issue", in.Number, "labels", stale)
	}
	return len(stale)
}
