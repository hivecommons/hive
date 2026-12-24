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
