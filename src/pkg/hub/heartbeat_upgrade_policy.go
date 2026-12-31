package hub

import "time"

// heartbeatUpgradePolicy builds the descriptive HeartbeatUpgradePolicy for one
// spoke (#7262). It is a pure projection of the state the heartbeat handler
// already resolved for its UpgradeTo decision — the SaaS record, the spoke's
// own auto_upgrade flag, the kill switch and the reachable target — so the
// spoke's dashboard cannot disagree with the hub card about who upgrades the
// hive, on what cadence, or how far behind it is.
//
// Returns nil when the hub has no upgrade opinion about the hive: no SaaS
// record and the spoke does not self-upgrade. That keeps the wire format
// unchanged for bare spokes and lets the spoke fall back to its local view.
func (s *HubServer) heartbeatUpgradePolicy(payload *HeartbeatPayload, saasHive *SaaSHive, spokeManaged, paused bool, branch, armedTarget string) *HeartbeatUpgradePolicy {
	if saasHive == nil && !spokeManaged {
		return nil
	}
	hubManaged := saasHive != nil && saasHive.AutoUpgrade
	trackedChannel := ""
	schedule := ""
	if saasHive != nil {
		trackedChannel = saasHive.TrackedChannel
		if hubManaged {
			schedule = normalizeAutoUpgradeMode(saasHive.AutoUpgradeMode)
		}
	}
	if spokeManaged && schedule == "" {
		// A self-upgrading spoke acts on the first UpgradeTo it sees.
		schedule = AutoUpgradeModeInstant
	}
	reach := s.reachableUpgradeTarget(branch, payload.ImageRef, trackedChannel)
	policy := &HeartbeatUpgradePolicy{
		HubManaged:     hubManaged,
		SpokeManaged:   spokeManaged,
		Schedule:       schedule,
		Paused:         paused,
		Branch:         branch,
		Channel:        reach.Channel,
		TargetSHA:      reach.SHA,
		TargetResolved: reach.Resolved,
		ArmedTarget:    armedTarget,
	}
	// Digest-verifiable deployment (#26127): tell the spoke's own version
	// badge whether the digest it reported running matches the digest its
	// tracked channel resolves to. Read from the resolved channel cache
	// (peekChannelTargets), never a fresh GHCR round-trip — the heartbeat
	// path must not block on a registry. Empty verdict for every unknown
	// state, so an old hub or an unresolved channel renders as nothing.
	if payload != nil {
		var pin *DigestPin
		if saasHive != nil {
			pin = saasHive.DigestPin
		}
		policy.ChannelDigestVerdict, policy.ChannelDigestReason =
			channelDigestVerdict(trackedChannel, payload.ImageDigest, pin, peekChannelTargets())
	}
	if reach.Channel == ReleaseChannelStable && reach.Resolved {
		policy.NextUpdateAt, policy.NextUpdateStatus = s.stableNextPromotion(peekChannelTargets())
	}
	if reach.Channel == ReleaseChannelCandidate && !candidateAutoUpgradeScheduleOverride() {
		policy.NextUpdateAt = ""
		policy.NextUpdateStatus = "candidate-continuous"
	} else if schedule == AutoUpgradeModeDaily || schedule == AutoUpgradeModeWeekly {
		policy.ScheduleHour = autoUpgradeDailyHour
		policy.ScheduleTimezone = autoUpgradeTimezone
		lastFired := ""
		if saasHive != nil {
			lastFired = saasHive.AutoUpgradeLastFired
		}
		// NextWindowAt is always the hive's own window regardless of channel —
		// NextUpdateAt on the stable channel is the promotion ETA instead, which
		// is what made "overdue since" read as a mystery time (#14856).
		now := time.Now()
		policy.NextWindowAt = nextScheduledAutoUpgradeAt(schedule, lastFired, now)
		if hubManaged {
			if _, moved := hiveUpgradeSchedule(saasHive, reach.Channel, now); moved != nil {
				policy.NextWindowAt = moved.At.UTC().Format(time.RFC3339)
			}
		}
		if policy.NextUpdateAt == "" && reach.Channel != ReleaseChannelStable {
			policy.NextUpdateAt = policy.NextWindowAt
		}
	}
	if payload != nil && s.upgradeHistory != nil {
		policy.UpgradeHistory = s.upgradeHistory.recent(payload.HiveID)
	}
	if schedule == AutoUpgradeModeWeekly {
		policy.ScheduleWeekday = autoUpgradeWeeklyDay.String()
	}
	if hubManaged && (schedule == AutoUpgradeModeDaily || schedule == AutoUpgradeModeWeekly) && saasHive.AutoUpgradeHoldReason != "" &&
		(saasHive.AutoUpgradeReschedule == nil || saasHive.AutoUpgradeReschedule.today(time.Now())) {
		policy.ScheduledHoldReason = saasHive.AutoUpgradeHoldReason
		if !saasHive.AutoUpgradeHoldAt.IsZero() {
			policy.ScheduledHoldAt = saasHive.AutoUpgradeHoldAt.UTC().Format(time.RFC3339)
		}
	}
	if hubManaged && autoUpgradeCooldownApplies(saasHive.AutoUpgradeMode, reach.Channel) {
		if cooldown := autoUpgradeCooldown(); cooldown > 0 {
			policy.CooldownSeconds = int(cooldown / time.Second)
			if autoUpgradeCooldownRemaining(saasHive.AutoUpgradeLastAt, cooldown, time.Now()) > 0 {
				policy.NextEligibleAt = saasHive.AutoUpgradeLastAt.Add(cooldown).UTC().Format(time.RFC3339)
			}
		}
	}
	// Interval mode's minimum is its own gate, not the instant cooldown, but
	// it travels on the same fields so the spoke can show when the hive is
	// next eligible without a second wire format (#28744).
	if hubManaged && schedule == AutoUpgradeModeInterval {
		if minimum := autoUpgradeInterval(); minimum > 0 {
			policy.CooldownSeconds = int(minimum / time.Second)
			if autoUpgradeCooldownRemaining(saasHive.AutoUpgradeLastAt, minimum, time.Now()) > 0 {
				policy.NextEligibleAt = saasHive.AutoUpgradeLastAt.Add(minimum).UTC().Format(time.RFC3339)
			}
		}
	}
	return policy
}

func nextScheduledAutoUpgradeAt(mode, lastFiredDate string, now time.Time) string {
	norm := normalizeAutoUpgradeMode(mode)
	if norm != AutoUpgradeModeDaily && norm != AutoUpgradeModeWeekly {
		return ""
	}
	loc, err := autoUpgradeLocation()
	if err != nil {
		return ""
	}
	local := now.In(loc)
	next := scheduledWindowForLocalDay(local)
	if norm == AutoUpgradeModeWeekly {
		next = scheduledWeeklyWindow(local)
		if firedThisISOWeek(lastFiredDate, local, loc) {
			next = next.AddDate(0, 0, 7)
		}
		return next.UTC().Format(time.RFC3339)
	}
	if lastFiredDate == local.Format(autoUpgradeDateFormat) {
		next = next.AddDate(0, 0, 1)
	}
	return next.UTC().Format(time.RFC3339)
}

func scheduledWindowForLocalDay(local time.Time) time.Time {
	return time.Date(local.Year(), local.Month(), local.Day(), autoUpgradeDailyHour, 0, 0, 0, local.Location())
}

func scheduledWeeklyWindow(local time.Time) time.Time {
	dayISO := int(local.Weekday())
	if dayISO == 0 {
		dayISO = 7
	}
	openDay := int(autoUpgradeWeeklyDay)
	delta := openDay - dayISO
	windowDay := local.AddDate(0, 0, delta)
	return scheduledWindowForLocalDay(windowDay)
}

func firedThisISOWeek(lastFiredDate string, local time.Time, loc *time.Location) bool {
	if lastFiredDate == "" {
		return false
	}
	fired, err := time.ParseInLocation(autoUpgradeDateFormat, lastFiredDate, loc)
	if err != nil {
		return false
	}
	fy, fw := fired.ISOWeek()
	ny, nw := local.ISOWeek()
	return fy == ny && fw == nw
}
