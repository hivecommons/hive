package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// upgradeReschedule replaces one ET day's start slot, not the recurring schedule.
type upgradeReschedule struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
}

func (r *upgradeReschedule) today(now time.Time) bool {
	if r == nil {
		return false
	}
	loc, err := autoUpgradeLocation()
	return err == nil && r.At.In(loc).Format(autoUpgradeDateFormat) == now.In(loc).Format(autoUpgradeDateFormat)
}

func (r *upgradeReschedule) holdReason() string {
	loc, err := autoUpgradeLocation()
	if err != nil {
		return "rescheduled by " + r.By
	}
	return "rescheduled to " + r.At.In(loc).Format("15:04") + " ET today by " + r.By
}

// scheduledWindowToday checks whether today belongs to an unspent window,
// independent of the hour; on weekly schedules Monday is not part of it.
func scheduledWindowToday(mode, lastFired, channel string, now time.Time) autoUpgradeDecision {
	loc, err := autoUpgradeLocation()
	if err != nil {
		return autoUpgradeDecision{}
	}
	return shouldAutoUpgradeNowForChannel(mode, lastFired, channel, scheduledWindowForLocalDay(now.In(loc)))
}

func hiveUpgradeSchedule(h *SaaSHive, channel string, now time.Time) (autoUpgradeDecision, *upgradeReschedule) {
	decision := shouldAutoUpgradeNowForChannelSince(h.AutoUpgradeMode, h.AutoUpgradeLastFired, h.AutoUpgradeLastAt, channel, now)
	if r := h.AutoUpgradeReschedule; r.today(now) {
		if today := scheduledWindowToday(h.AutoUpgradeMode, h.AutoUpgradeLastFired, channel, now); today.FireDate != "" {
			if now.Before(r.At) {
				return autoUpgradeDecision{Reason: r.holdReason()}, r
			}
			today.Reason = "one-off scheduled time reached"
			return today, r
		}
	}
	return decision, nil
}

func (h *SaaSHive) clearUpgradeHold() {
	h.AutoUpgradeHoldReason = ""
	h.AutoUpgradeHoldAt = time.Time{}
}

// consumeManualUpgradeWindow spends an open scheduled window when the operator
// queues an upgrade. The caller holds upgradeScheduleMu through arming.
func (s *HubServer) consumeManualUpgradeWindow(h *SaaSHive, channel, actor string) error {
	if !h.AutoUpgrade {
		return nil
	}
	now := autoUpgradeHoldNow()
	// A manual upgrade can replace the normal open window even if it was
	// moved later today. An override can also open the window early.
	decision := shouldAutoUpgradeNowForChannelSince(h.AutoUpgradeMode, h.AutoUpgradeLastFired, h.AutoUpgradeLastAt, channel, now)
	if decision.FireDate == "" {
		decision, _ = hiveUpgradeSchedule(h, channel, now)
	}
	if decision.FireDate == "" {
		return nil
	}
	return s.consumeUpgradeWindow(h, decision.FireDate, actor, now)
}

// consumeUpgradeWindow persists the fire before delivery, under upgradeScheduleMu.
// A failed write must not arm a roll that the next poll would see as still owed.
func (s *HubServer) consumeUpgradeWindow(h *SaaSHive, date, actor string, now time.Time) error {
	stored := loadSaaSHive(h.ID)
	if stored == nil {
		return fmt.Errorf("hive %s no longer exists", h.ID)
	}
	stored.AutoUpgradeLastFired = date
	stored.clearUpgradeHold()
	r := stored.AutoUpgradeReschedule
	stored.AutoUpgradeReschedule = nil
	if err := saveSaaSHive(stored); err != nil {
		return err
	}
	if r.today(now) {
		s.auditUpgradeReschedule(h.ID, "fired", actor, r)
	}
	h.clearUpgradeHold()
	return nil
}

func (s *HubServer) auditUpgradeReschedule(id, action, actor string, r *upgradeReschedule) {
	s.logger.Info("audit: one-off upgrade schedule "+action, "hive_id", id, "by", actor, "scheduled_at", r.At, "scheduled_by", r.By)
}

type scheduledUpgradeResult struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

func writeScheduledUpgradeResult(w http.ResponseWriter, code int, result scheduledUpgradeResult) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(result)
}

func (s *HubServer) ownedUpgradeSchedule(w http.ResponseWriter, r *http.Request) (*SaaSHive, string) {
	h := loadSaaSHive(r.PathValue("id"))
	username := s.getAuthUser(r)
	if username == "" {
		// Reached only on routes behind requireAuthOrSpokeSelfService.
		username, _ = s.trustedSpokeSelfServiceUser(r, r.PathValue("id"))
	}
	if h == nil {
		writeScheduledUpgradeResult(w, http.StatusNotFound, scheduledUpgradeResult{"blocked", "Hive not found"})
		return nil, ""
	}
	if !userIsHiveOwner(username, h) {
		writeScheduledUpgradeResult(w, http.StatusForbidden, scheduledUpgradeResult{"blocked", "Only the owner or a hub admin can change the scheduled upgrade"})
		return nil, ""
	}
	return h, username
}

func (s *HubServer) handleStartScheduledUpgrade(w http.ResponseWriter, r *http.Request) {
	s.upgradeScheduleMu.Lock()
	defer s.upgradeScheduleMu.Unlock()
	h, user := s.ownedUpgradeSchedule(w, r)
	if h == nil {
		return
	}
	result := s.reconcileAutoUpgrades(h.ID, user)
	code := http.StatusOK
	if result.Status == "blocked" {
		code = http.StatusConflict
	}
	writeScheduledUpgradeResult(w, code, result)
}

const rescheduleDateTimeFormat = "2006-01-02T15:04"

func (s *HubServer) handleRescheduleUpgrade(w http.ResponseWriter, r *http.Request) {
	s.upgradeScheduleMu.Lock()
	defer s.upgradeScheduleMu.Unlock()
	h, user := s.ownedUpgradeSchedule(w, r)
	if h == nil {
		return
	}
	now := autoUpgradeHoldNow()
	var action string
	var audit *upgradeReschedule
	if r.Method == http.MethodDelete {
		audit = h.AutoUpgradeReschedule
		if audit == nil {
			writeScheduledUpgradeResult(w, http.StatusOK, scheduledUpgradeResult{"unchanged", "No one-off time to cancel"})
			return
		}
		h.AutoUpgradeReschedule = nil
		action = "cancelled"
	} else {
		var body struct {
			At string `json:"at"`
		}
		loc, err := autoUpgradeLocation()
		if err != nil {
			writeScheduledUpgradeResult(w, http.StatusServiceUnavailable, scheduledUpgradeResult{"blocked", "Eastern time is unavailable"})
			return
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
			writeScheduledUpgradeResult(w, http.StatusBadRequest, scheduledUpgradeResult{"blocked", "Enter a valid time later today in Eastern time"})
			return
		}
		at, err := time.ParseInLocation(rescheduleDateTimeFormat, body.At, loc)
		if err != nil || at.Format(rescheduleDateTimeFormat) != body.At || !at.After(now) || at.Format(autoUpgradeDateFormat) != now.In(loc).Format(autoUpgradeDateFormat) {
			writeScheduledUpgradeResult(w, http.StatusBadRequest, scheduledUpgradeResult{"blocked", "Enter a valid time later today in Eastern time"})
			return
		}
		var imageRef string
		s.mu.RLock()
		for _, entry := range s.registry.Hives {
			if entry.ID == h.ID {
				imageRef = entry.ImageRef
				break
			}
		}
		s.mu.RUnlock()
		channel := spokeReleaseChannel(imageRef, h.TrackedChannel)
		if !h.AutoUpgrade || scheduledWindowToday(h.AutoUpgradeMode, h.AutoUpgradeLastFired, channel, now).FireDate == "" {
			writeScheduledUpgradeResult(w, http.StatusConflict, scheduledUpgradeResult{"blocked", "No scheduled upgrade window to move today"})
			return
		}
		audit = &upgradeReschedule{At: at, By: user}
		h.AutoUpgradeReschedule = audit
		action = "set"
	}
	h.clearUpgradeHold()
	if err := saveSaaSHive(h); err != nil {
		s.logger.Warn("could not save one-off upgrade schedule", "hive_id", h.ID, "error", err)
		writeScheduledUpgradeResult(w, http.StatusInternalServerError, scheduledUpgradeResult{"blocked", "Could not save the upgrade schedule"})
		return
	}
	s.auditUpgradeReschedule(h.ID, action, user, audit)
	if action == "set" {
		writeScheduledUpgradeResult(w, http.StatusOK, scheduledUpgradeResult{"rescheduled", audit.holdReason()})
	} else {
		writeScheduledUpgradeResult(w, http.StatusOK, scheduledUpgradeResult{"cancelled", "Normal upgrade time restored"})
	}
}
