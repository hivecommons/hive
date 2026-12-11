package hub

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// RFC #22969 S-35: skin release channels, the soak promotion job, the
// heartbeat skin_updates callback and spoke apply reports.
//
// Channels mirror src/docs/release-channels.md: edge holds every version that
// passed publish screening; candidate is author-marked (or admin-marked);
// stable is reached only by the hourly promotion job after a 72-hour soak
// with no new reports and no spoke apply failures. The job has an admin pause
// like the image stable row.

const (
	// skinPromotionInterval is how often the soak promotion job runs.
	skinPromotionInterval = time.Hour
	// skinPromotionPauseEnv is the admin kill switch for the promotion job.
	skinPromotionPauseEnv = "HIVE_HUB_SKIN_PROMOTION_PAUSED"
	// skinHeartbeatMaxSkins caps how many installed skins one heartbeat may
	// report (the RFC's ≤ 32 entries).
	skinHeartbeatMaxSkins = 32
	// skinApplyReasonMax bounds one apply-failure reason code.
	skinApplyReasonMax = 128
)

// skinPromotionPaused reports the admin pause flag.
func skinPromotionPaused() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(skinPromotionPauseEnv)))
	return v == "1" || v == "true" || v == "yes"
}

// StartSkinSoakPromotion runs the hourly soak promotion until ctx is
// cancelled. Started from StartBackgroundPollers. A paused job keeps ticking
// (so unpausing applies within the hour) but promotes nothing.
func (s *HubServer) StartSkinSoakPromotion(ctx context.Context) {
	ticker := time.NewTicker(skinPromotionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if skinPromotionPaused() {
				continue
			}
			promoted, err := s.skinMarketplace().SoakPromotions(time.Now().UTC())
			if err != nil {
				s.logger.Warn("skin soak promotion failed", "error", err)
				continue
			}
			for _, p := range promoted {
				s.logger.Info("skin promoted to stable", "key", p.Key, "promotedAt", p.PromotedAt)
			}
		}
	}
}

// sanitizeHeartbeatSkins re-validates the spoke's skin report: well-formed
// ids, versions and channels only, at most skinHeartbeatMaxSkins entries.
// Anything else is dropped, never trusted — the beat authenticates the hive,
// not the contents of this field.
func sanitizeHeartbeatSkins(reports []HeartbeatSkinReport) []HeartbeatSkinReport {
	if len(reports) == 0 {
		return nil
	}
	if len(reports) > skinHeartbeatMaxSkins {
		reports = reports[:skinHeartbeatMaxSkins]
	}
	out := make([]HeartbeatSkinReport, 0, len(reports))
	seen := map[string]bool{}
	for _, r := range reports {
		if _, _, err := splitSkinID(r.ID); err != nil || seen[r.ID] || !skinVersionRe.MatchString(r.Version) {
			continue
		}
		channel := r.Channel
		if _, ok := skinChannelRank[channel]; !ok {
			channel = ""
		}
		if r.ActiveHives < 0 {
			r.ActiveHives = 0
		}
		r.Channel = channel
		seen[r.ID] = true
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// noteHeartbeatSkins folds one spoke's skin report into the catalogue (active
// usage, which is also what install counts are made of) and answers the
// skin_updates callback: for every reported skin, the newest version
// published on the spoke's channel or better that the spoke does not have
// yet. Verification happens on the spoke; the hub only points at versions.
func (s *HubServer) noteHeartbeatSkins(hiveID string, reports []HeartbeatSkinReport, applies []HeartbeatSkinApply, now time.Time) []HeartbeatSkinUpdate {
	reports = sanitizeHeartbeatSkins(reports)
	if len(reports) == 0 && len(applies) == 0 {
		return nil
	}
	active := make([]skinInstallReport, 0, len(reports))
	for _, r := range reports {
		active = append(active, skinInstallReport{ID: r.ID, Version: r.Version})
	}
	applyReports := sanitizeHeartbeatSkinApplies(applies)
	if err := s.skinMarketplace().RecordInstalls(hiveID, nil, active, applyReports, now); err != nil && s.logger != nil {
		// Recording usage is best-effort on the beat path; a failure must
		// never break the heartbeat itself.
		s.logger.Warn("skin marketplace: heartbeat usage record failed", "hive", hiveID, "error", err)
	}
	if len(reports) == 0 {
		return nil
	}
	idx, _, _, err := s.skinMarketplace().Index()
	if err != nil {
		return nil
	}
	var updates []HeartbeatSkinUpdate
	for _, r := range reports {
		rank, known := skinChannelRank[r.Channel]
		if !known {
			// Unknown channel: treat as stable, the safest read — the spoke
			// only gets versions that soaked.
			rank = skinChannelRank[skinChannelStable]
		}
		var best *skinIndexEntry
		for i := range idx.Entries {
			e := &idx.Entries[i]
			if e.ID != r.ID || e.Yanked || e.Hidden {
				continue
			}
			if skin.CompareVersions(e.Version, r.Version) <= 0 {
				continue
			}
			if skinBestChannelRank(e.Channels) > rank {
				continue
			}
			if best == nil || skin.CompareVersions(e.Version, best.Version) > 0 {
				best = e
			}
		}
		if best == nil {
			continue
		}
		channel := skinChannelStable
		if rank != skinChannelRank[skinChannelStable] {
			channel = skinMostStableChannel(best.Channels)
		}
		updates = append(updates, HeartbeatSkinUpdate{
			ID: best.ID, Version: best.Version, Channel: channel,
			Digest: best.Digest, Tier: best.Tier,
		})
		if len(updates) >= skinUpdatesMaxPerBeat {
			break
		}
	}
	return updates
}

// skinBestChannelRank is the most stable channel a version is in (lower is
// more stable), or the edge rank for an unlisted channel.
func skinBestChannelRank(channels []string) int {
	best := skinChannelRank[skinChannelEdge]
	for _, c := range channels {
		if r, ok := skinChannelRank[c]; ok && r < best {
			best = r
		}
	}
	return best
}

// skinMostStableChannel names the most stable channel a version is in.
func skinMostStableChannel(channels []string) string {
	order := []string{skinChannelStable, skinChannelCandidate, skinChannelEdge}
	for _, want := range order {
		for _, c := range channels {
			if c == want {
				return want
			}
		}
	}
	return skinChannelEdge
}

// sanitizeHeartbeatSkinApplies re-validates apply reports: well-formed ids
// and versions only, the reason clamped to a plain bounded code.
func sanitizeHeartbeatSkinApplies(applies []HeartbeatSkinApply) []skinApplyReport {
	if len(applies) == 0 {
		return nil
	}
	if len(applies) > skinHeartbeatMaxSkins {
		applies = applies[:skinHeartbeatMaxSkins]
	}
	out := make([]skinApplyReport, 0, len(applies))
	for _, a := range applies {
		if _, _, err := splitSkinID(a.ID); err != nil || !skinVersionRe.MatchString(a.Version) {
			continue
		}
		reason := strings.TrimSpace(a.Reason)
		if len(reason) > skinApplyReasonMax {
			reason = reason[:skinApplyReasonMax]
		}
		out = append(out, skinApplyReport{ID: a.ID, Version: a.Version, OK: a.OK, Reason: reason})
	}
	return out
}
