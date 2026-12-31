package hub

// One roll per upgrade for a release-channel follower (#17978, #26212).
//
// The hub and the spoke agree on one rule: the spoke lands every instructed
// upgrade on the target's immutable per-SHA image — a roll on the moving
// channel tag re-resolves it on every kubelet retry, so tag churn faster than
// a pull cycle livelocked rollouts (#26212) — and the hub leaves a pin
// matching the target it sent alone rather than switching it straight back to
// a channel that may still be behind. UpgradeChannelTag still tells the spoke
// when its channel tag carries the target (older spokes roll once on the tag,
// #17978); the next upgrade is the same one-roll SHA → SHA patch.

// noteChannelUpgradeSent records that target is going on the wire as UpgradeTo
// for hiveID and returns the UpgradeChannelTag to send with it.
func (s *HubServer) noteChannelUpgradeSent(hiveID string, reach upgradeReachability, target string) string {
	s.mu.Lock()
	if reach.Channel == "" || target == "" {
		delete(s.heartbeatChannelPinSent, hiveID)
	} else {
		if s.heartbeatChannelPinSent == nil {
			s.heartbeatChannelPinSent = make(map[string]string)
		}
		// Recorded whatever the hint says: a spoke too old to read the hint
		// pins anyway, and must not be switched straight back either.
		s.heartbeatChannelPinSent[hiveID] = target
	}
	s.mu.Unlock()
	return channelTagCarryingTarget(reach, target, s.logger)
}

// channelPinSentMatches reports whether reportedTag is the SHA tag of the
// target last sent to this channel follower, i.e. a pin the hub asked for.
// A follower reporting its channel tag again drops the record.
func (s *HubServer) channelPinSentMatches(hiveID, trackedChannel, reportedTag string) bool {
	if reportedTag == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sent, ok := s.heartbeatChannelPinSent[hiveID]
	if !ok {
		return false
	}
	if reportedTag == trackedChannel {
		delete(s.heartbeatChannelPinSent, hiveID)
		return false
	}
	return imageTagSHAPattern.MatchString(reportedTag) && sameCommit(reportedTag, sent)
}

// runningChannelDigest reports whether a follower pinned to a per-SHA tag runs
// the digest its tracked channel tag currently resolves to. Switching such a
// follower onto the channel tag would restart it onto the very image it already
// runs, a second rollout for one upgrade request (#28958). The sent-pin record
// that guards this is in memory and is lost on a hub restart, so the digest is
// the durable check. Only a per-SHA tag counts: a branch tag such as v4-latest
// is a real switch the operator asked for. An unknown digest on either side is
// not a match, so older spokes keep re-arming as before.
func runningChannelDigest(channel, reportedTag, reportedDigest string) bool {
	if reportedDigest == "" || !imageTagSHAPattern.MatchString(reportedTag) {
		return false
	}
	want := channelTargetDigest(channel)
	return want != "" && want == reportedDigest
}
