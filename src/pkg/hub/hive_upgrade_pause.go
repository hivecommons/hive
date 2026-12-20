package hub

import (
	"encoding/json"
	"net/http"
	"time"
)

// maxUpgradePauseMinutes bounds a per-hive pause, so a forgotten one ends.
const maxUpgradePauseMinutes = 7 * 24 * 60

// hiveUpgradePause holds one hive's automatic upgrades until a set time. It is
// separate from the fleet-wide kill switch in upgrade_pause.go.
type hiveUpgradePause struct {
	Until time.Time `json:"until"`
	By    string    `json:"by"`
}

func (p *hiveUpgradePause) active(now time.Time) bool {
	return p != nil && now.Before(p.Until)
}

func (p *hiveUpgradePause) holdReason() string {
	until := p.Until.UTC().Format("2006-01-02 15:04") + " UTC"
	if loc, err := autoUpgradeLocation(); err == nil {
		until = p.Until.In(loc).Format("2006-01-02 15:04") + " ET"
	}
	return "paused by " + p.By + " until " + until
}

// handleHiveUpgradePause sets (PUT) or ends (DELETE) one hive's pause.
func (s *HubServer) handleHiveUpgradePause(w http.ResponseWriter, r *http.Request) {
	s.upgradeScheduleMu.Lock()
	defer s.upgradeScheduleMu.Unlock()
	h, user := s.ownedUpgradeSchedule(w, r)
	if h == nil {
		return
	}
	now := autoUpgradeHoldNow()
	result := scheduledUpgradeResult{"resumed", "Automatic upgrades resumed"}
	if r.Method == http.MethodDelete {
		if !h.AutoUpgradePause.active(now) {
			writeScheduledUpgradeResult(w, http.StatusOK, scheduledUpgradeResult{"unchanged", "Automatic upgrades are not paused"})
			return
		}
		h.AutoUpgradePause = nil
	} else {
		var body struct {
			Minutes int `json:"minutes"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil || body.Minutes < 1 || body.Minutes > maxUpgradePauseMinutes {
			writeScheduledUpgradeResult(w, http.StatusBadRequest, scheduledUpgradeResult{"blocked", "Enter a pause between 1 minute and 7 days"})
			return
		}
		if !h.AutoUpgrade {
			writeScheduledUpgradeResult(w, http.StatusConflict, scheduledUpgradeResult{"blocked", "Automatic upgrades are off for this hive"})
			return
		}
		h.AutoUpgradePause = &hiveUpgradePause{Until: now.Add(time.Duration(body.Minutes) * time.Minute), By: user}
		result = scheduledUpgradeResult{"paused", "Automatic upgrades " + h.AutoUpgradePause.holdReason()}
	}
	h.clearUpgradeHold()
	if err := saveSaaSHive(h); err != nil {
		s.logger.Warn("could not save hive upgrade pause", "hive_id", h.ID, "error", err)
		writeScheduledUpgradeResult(w, http.StatusInternalServerError, scheduledUpgradeResult{"blocked", "Could not save the upgrade pause"})
		return
	}
	s.logger.Info("audit: hive upgrade pause "+result.Status, "hive_id", h.ID, "by", user, "detail", result.Message)
	writeScheduledUpgradeResult(w, http.StatusOK, result)
}
