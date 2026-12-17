package hub

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	channelImageWalkbackDepth = 50
	channelBranchCommitsTTL   = 45 * time.Second
	channelImageNegativeTTL   = 3 * time.Minute
	channelImageTargetTTL     = 5 * time.Minute
)

type spokeImageTagAvailability struct {
	exists bool
	at     time.Time
}

type channelImageTargetKey struct {
	branch      string
	channel     string
	floatingSHA string
}

type channelImageTargetCached struct {
	target behindTarget
	at     time.Time
}

type channelBranchCommitsCached struct {
	commits []branchSHAInfo
	at      time.Time
}

type channelBranchCommitsCall struct {
	done    chan struct{}
	commits []branchSHAInfo
}

var (
	spokeImageTagAvailabilityMu       sync.Mutex
	spokeImageTagAvailabilityCache    = map[string]spokeImageTagAvailability{}
	channelImageTargetMu              sync.Mutex
	channelImageTargetCache           = map[channelImageTargetKey]channelImageTargetCached{}
	channelImageTargetInFlight        = map[channelImageTargetKey]bool{}
	channelImageTargetRefreshDisabled bool

	channelBranchCommitsMu       sync.Mutex
	channelBranchCommitsCache    = map[string]channelBranchCommitsCached{}
	channelBranchCommitsInFlight = map[string]*channelBranchCommitsCall{}
)

var (
	listChannelBranchCommits  = cachedListChannelBranchCommits
	fetchChannelBranchCommits = func(branch string, logger *slog.Logger) []branchSHAInfo {
		return listRecentBranchCommits(hubGitHubHTTPClient(), branch, channelImageWalkbackDepth, logger)
	}
)

var channelSpokeImageTagExists = cachedSpokeImageTagExists

func cachedListChannelBranchCommits(branch string, logger *slog.Logger) []branchSHAInfo {
	now := time.Now()
	channelBranchCommitsMu.Lock()
	if cached, ok := channelBranchCommitsCache[branch]; ok && now.Sub(cached.at) < channelBranchCommitsTTL {
		commits := cloneBranchSHAInfos(cached.commits)
		channelBranchCommitsMu.Unlock()
		return commits
	}
	if call := channelBranchCommitsInFlight[branch]; call != nil {
		done := call.done
		channelBranchCommitsMu.Unlock()
		<-done
		return cloneBranchSHAInfos(call.commits)
	}
	call := &channelBranchCommitsCall{done: make(chan struct{})}
	channelBranchCommitsInFlight[branch] = call
	channelBranchCommitsMu.Unlock()

	commits := fetchChannelBranchCommits(branch, logger)

	channelBranchCommitsMu.Lock()
	call.commits = cloneBranchSHAInfos(commits)
	delete(channelBranchCommitsInFlight, branch)
	if commits != nil {
		channelBranchCommitsCache[branch] = channelBranchCommitsCached{commits: cloneBranchSHAInfos(commits), at: time.Now()}
	}
	close(call.done)
	channelBranchCommitsMu.Unlock()
	return commits
}

func cloneBranchSHAInfos(in []branchSHAInfo) []branchSHAInfo {
	if in == nil {
		return nil
	}
	out := make([]branchSHAInfo, len(in))
	copy(out, in)
	return out
}

func resetChannelBranchCommitsCacheForTest() {
	channelBranchCommitsMu.Lock()
	channelBranchCommitsCache = map[string]channelBranchCommitsCached{}
	channelBranchCommitsInFlight = map[string]*channelBranchCommitsCall{}
	channelBranchCommitsMu.Unlock()
}

func cachedSpokeImageTagExists(tag string, logger *slog.Logger) (exists bool, verified bool) {
	tag = shortSHA(tag)
	if tag == "" {
		return false, false
	}
	now := time.Now()
	spokeImageTagAvailabilityMu.Lock()
	if v, ok := spokeImageTagAvailabilityCache[tag]; ok && (v.exists || now.Sub(v.at) < channelImageNegativeTTL) {
		spokeImageTagAvailabilityMu.Unlock()
		return v.exists, true
	}
	spokeImageTagAvailabilityMu.Unlock()

	exists, verified = probeSpokeImageTag(tag, logger)
	if verified {
		spokeImageTagAvailabilityMu.Lock()
		spokeImageTagAvailabilityCache[tag] = spokeImageTagAvailability{exists: exists, at: now}
		spokeImageTagAvailabilityMu.Unlock()
	}
	return exists, verified
}

func probeSpokeImageTag(tag string, logger *slog.Logger) (exists bool, verified bool) {
	client := &http.Client{Timeout: channelResolveTimeout}
	tokenResp, err := client.Get(ghcrBase + "/token?scope=repository:" + ghcrRepoSpoke + ":pull")
	if err != nil {
		if logger != nil {
			logger.Warn("channel image target: GHCR token request failed", "repo", ghcrRepoSpoke, "tag", tag, "error", err)
		}
		return false, false
	}
	defer func() { _ = tokenResp.Body.Close() }()
	if tokenResp.StatusCode == http.StatusTooManyRequests {
		if logger != nil {
			logger.Warn("channel image target: GHCR token request rate-limited", "repo", ghcrRepoSpoke, "tag", tag)
		}
		return false, false
	}
	if tokenResp.StatusCode != http.StatusOK {
		if logger != nil {
			logger.Warn("channel image target: GHCR token request returned non-OK",
				"repo", ghcrRepoSpoke, "tag", tag, "status", tokenResp.StatusCode)
		}
		return false, false
	}
	var tok struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(tokenResp.Body).Decode(&tok); err != nil {
		if logger != nil {
			logger.Warn("channel image target: GHCR token response was not decodable",
				"repo", ghcrRepoSpoke, "tag", tag, "error", err)
		}
		return false, false
	}

	req, err := http.NewRequest(http.MethodHead, fmt.Sprintf("%s/v2/%s/manifests/%s", ghcrBase, ghcrRepoSpoke, tag), nil)
	if err != nil {
		return false, false
	}
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json")
	resp, err := client.Do(req)
	if err != nil {
		if logger != nil {
			logger.Warn("channel image target: GHCR manifest HEAD failed", "repo", ghcrRepoSpoke, "tag", tag, "error", err)
		}
		return false, false
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, true
	case http.StatusNotFound:
		return false, true
	case http.StatusTooManyRequests:
		if logger != nil {
			logger.Warn("channel image target: GHCR manifest HEAD rate-limited", "repo", ghcrRepoSpoke, "tag", tag)
		}
		return false, false
	default:
		if logger != nil {
			logger.Warn("channel image target: GHCR manifest HEAD returned non-OK",
				"repo", ghcrRepoSpoke, "tag", tag, "status", resp.StatusCode)
		}
		return false, false
	}
}

// channelFollowsBranchTip reports whether a release channel is expected to
// carry the newest published image of its source branch. candidate and edge
// do: CI retags them on every green build, so a newer immutable per-SHA image
// on the branch IS a newer channel build the floating tag has merely not
// caught up with (#10719). stable does NOT: it is promotion-gated — it moves
// only when promote-stable retags it after the soak — so a newer v5 image is
// the CANDIDATE, not a stable build the tag is lagging. Walking stable
// forward to the newest branch image bypassed the soak gate: the hub
// instructed :stable spokes to upgrade to 3910932/9c1a585/6eed1b9 while the
// channel sat at 0d399a6.
func channelFollowsBranchTip(channel string) bool {
	return channel != ReleaseChannelStable
}

// promotionGatedTarget is the target for a channel that does not follow its
// branch tip: the floating tag itself, fully verified — the digest resolved,
// so the image exists, and there is nothing newer the spoke may reach.
func promotionGatedTarget(channel, floatingSHA string) behindTarget {
	return behindTarget{SHA: shortSHA(floatingSHA), Ref: ":" + channel, Channel: true, FloatingSHA: shortSHA(floatingSHA), PromotionGated: true}
}

// channelTargetFloorTTL bounds how long a channel's monotonic target floor is
// remembered.
//
// The floor exists because target resolution is NOT monotonic on its own: when
// the per-SHA image walk cannot run (GHCR rate-limits the manifest HEAD, the
// GitHub commit listing fails), channelPublishedImageTarget falls back to the
// channel's floating tag, which can sit many commits BEHIND the newest image the
// hub already offered. On 2026-12-17 the :candidate target handed to a hive moved
// 6507313 -> 4cc2e77 -> 54f676e -> 1579abc inside 13 minutes, and 4cc2e77 is a
// strict ANCESTOR of 6507313: one failed verification moved the offered target
// backwards, and nothing in the resolution path objected. A floor remembered
// across resolutions is what makes "never offer an older build" a property of
// the resolver rather than a hope.
//
// It is TTL-bounded so a channel genuinely re-pointed at an older line (a
// release-manager rollback) is honoured again within the hour instead of pinning
// the fleet forward forever. A channel tag that itself moves BACKWARDS clears the
// floor immediately — see applyChannelTargetFloor.
const channelTargetFloorTTL = time.Hour

// channelTargetFloorEntry remembers the newest target a channel has offered.
// floating is the commit the channel tag carried at that moment; target is the
// commit the hub resolved. Keeping both is what lets the resolver tell "the
// channel was deliberately re-pointed backwards" (honour it) apart from "the
// resolution artefact got worse while the tag stayed put or advanced" (refuse).
type channelTargetFloorEntry struct {
	floating string
	target   string
	at       time.Time
}

var (
	channelTargetFloorMu sync.Mutex
	channelTargetFloor   = map[string]channelTargetFloorEntry{}
)

// channelTargetFloorKey is branch-scoped: the same channel name can track a
// different branch after a release-line move, and the two must not share a floor.
func channelTargetFloorKey(branch, channel string) string {
	return branch + "|" + channel
}

func resetChannelTargetFloorsForTest() {
	channelTargetFloorMu.Lock()
	channelTargetFloor = map[string]channelTargetFloorEntry{}
	channelTargetFloorMu.Unlock()
}

// channelCommitIndex is sha's position in a newest-first commit list, or -1 when
// it is not in the window. A smaller index is a NEWER commit.
func channelCommitIndex(commits []branchSHAInfo, sha string) int {
	if sha == "" {
		return -1
	}
	for i, c := range commits {
		if sameCommit(c.SHA, sha) {
			return i
		}
	}
	return -1
}

// applyChannelTargetFloor enforces monotonicity for one channel resolution.
//
// Rule, in order:
//  1. The channel tag itself moved to an older commit in the SAME branch
//     window: that is a deliberate channel rollback. Clear the floor and honour
//     the channel, because overriding it would fight the release process.
//  2. No floor yet (cold hub, or the floor aged out): record this answer.
//  3. The new target is provably newer (smaller index than the floor's), or the
//     floor's commit has left the window: advance the floor.
//  4. Anything else — an unverifiable fallback to the floating tag, an empty
//     listing, a target at a larger index — keeps the floor. Silence is not
//     evidence that a build is newer, and offering an older one is the failure
//     this function exists to prevent.
//
// The whole decision is one critical section, because this runs concurrently
// from heartbeat handlers: a read-decide-write spread over two lock acquisitions
// lets a goroutine that read a lower floor write it back after a newer one
// landed, which is the exact regression the floor exists to stop.
//
// A HOLD writes nothing. The stored entry keeps the floating commit and the
// timestamp it was recorded with, on purpose: overwriting `floating` would
// destroy the evidence the rollback branch above needs (a channel tag re-pointed
// backwards while the listing happened to be failing would look like a tag that
// never moved), and refreshing `at` would make the floor immortal, so a
// withdrawn build would be offered until the hub restarted. A confirmed or
// advanced target is written and does refresh `at`.
func applyChannelTargetFloor(branch, channel string, t behindTarget, commits []branchSHAInfo, logger *slog.Logger) behindTarget {
	if channel == "" || t.FloatingSHA == "" {
		return t
	}
	key := channelTargetFloorKey(branch, channel)
	now := time.Now()

	channelTargetFloorMu.Lock()
	defer channelTargetFloorMu.Unlock()

	prev, had := channelTargetFloor[key]
	if had && now.Sub(prev.at) > channelTargetFloorTTL {
		had = false
	}

	if had && prev.floating != "" && !sameCommit(prev.floating, t.FloatingSHA) {
		newFloatingIdx := channelCommitIndex(commits, t.FloatingSHA)
		oldFloatingIdx := channelCommitIndex(commits, prev.floating)
		if newFloatingIdx >= 0 && oldFloatingIdx >= 0 && newFloatingIdx > oldFloatingIdx {
			if logger != nil {
				logger.Warn("channel target: the channel tag was re-pointed at an OLDER build — honouring the channel's own rollback and clearing the monotonic floor",
					"branch", branch, "channel", channel,
					"previous_floating", prev.floating, "floating", t.FloatingSHA,
					"previous_target", prev.target, "target", t.SHA)
			}
			had = false
		}
	}

	if !had {
		channelTargetFloor[key] = channelTargetFloorEntry{floating: t.FloatingSHA, target: t.SHA, at: now}
		return t
	}
	if t.SHA != "" && sameCommit(t.SHA, prev.target) {
		channelTargetFloor[key] = channelTargetFloorEntry{floating: t.FloatingSHA, target: t.SHA, at: now}
		return t
	}

	newIdx := channelCommitIndex(commits, t.SHA)
	floorIdx := channelCommitIndex(commits, prev.target)
	if t.SHA != "" && newIdx >= 0 && (floorIdx < 0 || newIdx < floorIdx) {
		channelTargetFloor[key] = channelTargetFloorEntry{floating: t.FloatingSHA, target: t.SHA, at: now}
		return t
	}

	if logger != nil {
		logger.Warn("channel target: refusing to offer an older build — keeping the newest target this channel has already resolved",
			"branch", branch, "channel", channel,
			"kept_target", prev.target, "refused_target", t.SHA,
			"floating", t.FloatingSHA, "verification_unavailable", t.VerificationUnavailable,
			"reason", "the new answer is not provably newer (unverified fallback to the channel tag, or an older commit in the branch window)")
	}
	return behindTarget{
		SHA:                     prev.target,
		Ref:                     t.Ref,
		Channel:                 true,
		FloatingSHA:             t.FloatingSHA,
		VerificationUnavailable: t.VerificationUnavailable,
	}
}

// channelPublishedImageTarget resolves the newest build a channel can reach, and
// then floors it: see applyChannelTargetFloor. The floor is applied here, at the
// one seam every channel target flows through (the blocking resolver, the
// background refresh behind the non-blocking one, and reachableUpgradeTarget),
// so no caller can bypass monotonicity by racing a stale cache entry.
func channelPublishedImageTarget(branch, channel, floatingSHA string, logger *slog.Logger) behindTarget {
	if !channelFollowsBranchTip(channel) {
		// Promotion-gated channels move only by an explicit promotion; the
		// commit-position walk the floor orders by is not defined for them.
		return promotionGatedTarget(channel, floatingSHA)
	}
	target := behindTarget{SHA: shortSHA(floatingSHA), Ref: ":" + channel, Channel: true, FloatingSHA: shortSHA(floatingSHA)}
	if branch == "" || target.FloatingSHA == "" {
		return applyChannelTargetFloor(branch, channel, target, nil, logger)
	}
	commits := listChannelBranchCommits(branch, logger)
	if commits == nil {
		target.VerificationUnavailable = true
		return applyChannelTargetFloor(branch, channel, target, nil, logger)
	}

	var best branchSHAInfo
	bestPending := 0
	sawFloating := false
	for i, c := range commits {
		sha := shortSHA(c.SHA)
		if sha == "" {
			continue
		}
		exists, verified := channelSpokeImageTagExists(sha, logger)
		if !verified {
			target.VerificationUnavailable = true
			return applyChannelTargetFloor(branch, channel, target, commits, logger)
		}
		if exists && best.SHA == "" {
			best = branchSHAInfo{SHA: sha, Message: c.Message}
			bestPending = i
		}
		if sameCommit(sha, target.FloatingSHA) {
			sawFloating = true
			if best.SHA != "" {
				target.SHA = best.SHA
				target.PendingImageCommits = bestPending
				return applyChannelTargetFloor(branch, channel, target, commits, logger)
			}
		}
	}
	if sawFloating {
		if best.SHA != "" {
			target.SHA = best.SHA
			target.PendingImageCommits = bestPending
			return applyChannelTargetFloor(branch, channel, target, commits, logger)
		}
		target.SHA = ""
		return applyChannelTargetFloor(branch, channel, target, commits, logger)
	}
	target.VerificationUnavailable = true
	return applyChannelTargetFloor(branch, channel, target, commits, logger)
}

func channelPublishedImageTargetNonBlocking(branch, channel, floatingSHA string, logger *slog.Logger) behindTarget {
	if !channelFollowsBranchTip(channel) {
		return promotionGatedTarget(channel, floatingSHA)
	}
	target := behindTarget{SHA: shortSHA(floatingSHA), Ref: ":" + channel, Channel: true, FloatingSHA: shortSHA(floatingSHA)}
	if branch == "" || target.FloatingSHA == "" {
		return target
	}
	key := channelImageTargetKey{branch: branch, channel: channel, floatingSHA: target.FloatingSHA}
	now := time.Now()

	channelImageTargetMu.Lock()
	if cached, ok := channelImageTargetCache[key]; ok {
		if now.Sub(cached.at) < channelImageTargetTTL {
			channelImageTargetMu.Unlock()
			return cached.target
		}
		target = cached.target
	}
	if !channelImageTargetRefreshDisabled && !channelImageTargetInFlight[key] {
		channelImageTargetInFlight[key] = true
		go refreshChannelImageTarget(key, logger)
	}
	channelImageTargetMu.Unlock()

	target.VerificationUnavailable = true
	return target
}

func refreshChannelImageTarget(key channelImageTargetKey, logger *slog.Logger) {
	target := channelPublishedImageTarget(key.branch, key.channel, key.floatingSHA, logger)
	channelImageTargetMu.Lock()
	defer channelImageTargetMu.Unlock()
	delete(channelImageTargetInFlight, key)
	channelImageTargetCache[key] = channelImageTargetCached{target: target, at: time.Now()}
}
