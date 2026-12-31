package hub

import (
	"fmt"
	"hash/fnv"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

// Auto-upgrade scheduling modes. AutoUpgrade (bool) remains the on/off master
// switch; the mode only decides WHEN an enabled auto-upgrade is allowed to fire.
//
// The product intent is disruption minimisation: a stable, working hive should
// not be restarted at an arbitrary moment just because a new commit landed.
// "daily" confines the restart to one predictable moment per day, placed
// inside working hours so a bad roll is caught while someone is around.
const (
	// AutoUpgradeModeInstant upgrades as soon as the hive is seen behind latest.
	// It is only ever an explicit choice: an EMPTY mode resolves to daily, so
	// legacy records that carry only `auto_upgrade: true` are not restarted at
	// arbitrary hours (#11822).
	AutoUpgradeModeInstant = "instant"

	// AutoUpgradeModeDaily upgrades at most once per calendar day, during the
	// first poll cycle at or after autoUpgradeDailyHour local time in
	// autoUpgradeTimezone.
	AutoUpgradeModeDaily = "daily"

	// AutoUpgradeModeWeekly upgrades at most once per ISO week, during the
	// first poll cycle at or after autoUpgradeDailyHour on
	// autoUpgradeWeeklyDay (Tuesday) in autoUpgradeTimezone. The window stays
	// open for the REST of the week (same missed-window semantics as daily):
	// a hub that was down across Tuesday 1pm fires on the next cycle it sees
	// rather than leaving the hive knowingly behind for another week.
	AutoUpgradeModeWeekly = "weekly"

	// AutoUpgradeModeInterval upgrades at most once per minimum interval
	// (autoUpgradeInterval), whatever the clock says: no daily window, no
	// weekday, only the time since the hive's last automatic upgrade
	// (AutoUpgradeLastAt). Off by default — it is a fourth choice beside
	// instant, daily and weekly, never a normalisation target
	// (hivecommons/hive#28744). The hub's pause and the quiet-branch debounce
	// still apply on top, as they do for every mode.
	AutoUpgradeModeInterval = "interval"
)

// autoUpgradeWeeklyDay is the weekday the weekly window opens on. Tuesday is
// deliberate: Monday absorbs the weekend's backlog (a bad roll would land on
// the busiest triage day), and later in the week pushes a failed upgrade
// toward Friday. Like autoUpgradeDailyHour, this is a single constant rather
// than per-hive configuration, so every weekly hive moves together and no
// data migration is ever needed to change it.
const autoUpgradeWeeklyDay = time.Tuesday

// autoUpgradeDailyHour is the hour (24h clock, in autoUpgradeTimezone) at or
// after which a "daily" hive becomes eligible to upgrade. 13 = 1pm ET.
//
// This was 17 (5pm ET), picked as an "after hours" moment so an upgrade would
// not restart a hive mid-work. That reasoning had it backwards. The restart
// itself is not the expensive event — a FAILED restart is, and a failure at 5pm
// surfaces as the maintainer is stopping for the day, turning a bad upgrade
// into evening or overnight work. 1pm ET puts the window in the middle of the
// working day: the same once-a-day cadence and the same protection against
// arbitrary mid-work restarts, but with several staffed hours behind it in
// which to notice and fix a bad roll.
//
// Deliberately a SINGLE daily hour rather than an operator-selectable one. The
// hour is not persisted per hive (only the generic AutoUpgradeModeDaily string
// is — see AutoUpgradeMode in saas_provision.go), so every hive already on the
// daily schedule follows this constant and moves with it, no data migration
// required. Making the hour selectable would mean persisting it per hive, and
// would let hives drift back onto a late window and recreate the after-hours
// failure this constant exists to avoid.
const autoUpgradeDailyHour = 13

// autoUpgradeTimezone is the IANA zone the daily window is expressed in. It is
// deliberately a ZONE NAME and not a fixed UTC offset: America/New_York is
// UTC-5 (EST) for part of the year and UTC-4 (EDT) for the rest, so a
// hardcoded offset would fire an hour early or late for roughly half of every
// year and would drift across the DST transitions in March and November.
const autoUpgradeTimezone = "America/New_York"

// defaultAutoUpgradeInterval is the minimum number of hours between two
// automatic upgrades of the same interval-mode hive (hivecommons/hive#28744).
// Twelve sits between instant's six-hour cooldown and the daily window: close
// enough to latest that a fix rarely waits half a day, far enough apart that a
// run of releases collapses into one restart instead of several.
const defaultAutoUpgradeInterval = 12 * time.Hour

// autoUpgradeInterval resolves the live interval-mode minimum from
// HIVE_UPGRADE_INTERVAL_HOURS, read on every trigger tick. Same conventions as
// the other upgrade knobs: unset/0/unparseable uses the default, and a
// NEGATIVE value disables the minimum, restoring upgrade-on-every-target
// behaviour.
func autoUpgradeInterval() time.Duration {
	if v := strings.TrimSpace(os.Getenv("HIVE_UPGRADE_INTERVAL_HOURS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			if n < 0 {
				return 0
			}
			if n > 0 {
				return time.Duration(n) * time.Hour
			}
		}
	}
	return defaultAutoUpgradeInterval
}

// autoUpgradeIntervalInWords says a remaining duration in whole hours and
// minutes, for a hold reason an operator can read.
func autoUpgradeIntervalInWords(d time.Duration) string {
	d = d.Truncate(time.Minute)
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

// autoUpgradeDateFormat is the calendar-day key stored per hive. Day identity
// is evaluated in autoUpgradeTimezone, not UTC, so "at most once per day" means
// once per ET day as the operator experiences it.
const autoUpgradeDateFormat = "2006-01-02"

const candidateRespectAutoUpgradeScheduleEnv = "HIVE_CANDIDATE_RESPECT_AUTO_UPGRADE_SCHEDULE"

// validAutoUpgradeModes is the allowlist the API validates against. Unknown
// values are rejected with 400 rather than silently falling back, so a typo in
// an API client never quietly changes a hive's upgrade cadence.
var validAutoUpgradeModes = map[string]bool{
	AutoUpgradeModeInstant:  true,
	AutoUpgradeModeDaily:    true,
	AutoUpgradeModeWeekly:   true,
	AutoUpgradeModeInterval: true,
}

// isValidAutoUpgradeMode reports whether mode is acceptable on the API. The
// empty string is allowed and means "daily" (see normalizeAutoUpgradeMode) so
// that older clients which send only auto_upgrade keep working.
func isValidAutoUpgradeMode(mode string) bool {
	return mode == "" || validAutoUpgradeModes[mode]
}

// normalizeAutoUpgradeMode maps a stored/legacy value onto a concrete mode.
// Empty or whitespace-only (a legacy record, or a client that never sent the
// field) is daily (#11822). Unrecognised non-empty values stay instant: the API
// rejects them, so one can only come from a corrupted record, and failing
// toward upgrading sooner matches the timezone-unavailable fallback.
func normalizeAutoUpgradeMode(mode string) string {
	switch mode {
	case AutoUpgradeModeDaily, AutoUpgradeModeWeekly, AutoUpgradeModeInterval:
		return mode
	}
	if strings.TrimSpace(mode) == "" {
		return AutoUpgradeModeDaily
	}
	return AutoUpgradeModeInstant
}

// autoUpgradeLocation resolves autoUpgradeTimezone once and caches the result.
// If the zone cannot be loaded the error is cached too, and callers fail SAFE
// by treating the hive as instant: a hive that upgrades sooner than the
// operator asked is a far better failure than one that silently never upgrades
// again. With the embedded tzdata import above this path should be
// unreachable, but it is kept because failing closed here would be invisible.
var (
	autoUpgradeLocOnce sync.Once
	autoUpgradeLoc     *time.Location
	autoUpgradeLocErr  error
)

func autoUpgradeLocation() (*time.Location, error) {
	autoUpgradeLocOnce.Do(func() {
		autoUpgradeLoc, autoUpgradeLocErr = time.LoadLocation(autoUpgradeTimezone)
	})
	return autoUpgradeLoc, autoUpgradeLocErr
}

// autoUpgradeDecision is the result of evaluating one hive's schedule for one
// poll cycle. FireDate is the calendar-day key to persist once the upgrade has
// actually been triggered; it is empty when Allowed is false.
type autoUpgradeDecision struct {
	Allowed bool
	// FireDate is the ET calendar day the upgrade is being attributed to.
	// Persisting it is what makes a 13:02 cycle and a 13:04 cycle collapse
	// into a single upgrade for the day.
	FireDate string
	// Reason is a short, log-friendly explanation. Always populated.
	Reason string
}

// shouldAutoUpgradeNow decides whether an auto-upgrade-enabled hive may fire on
// this poll cycle.
//
// mode is the hive's stored AutoUpgradeMode (empty = instant, i.e. legacy).
// lastFiredDate is the hive's stored AutoUpgradeLastFired, an ET calendar day
// in autoUpgradeDateFormat, or empty if it has never fired on a schedule.
// now is injected so the behaviour is testable without touching the wall clock.
//
// Missed windows deliberately do NOT accumulate. If the hub is down across
// 13:00 and comes back at 21:30, the hive upgrades on the next cycle it sees
// (it is still behind, and the day's window has passed) and then resumes the
// normal daily cadence. The alternative — waiting a further ~20 hours for the
// next 13:00 — would leave a hive knowingly behind for a full extra day, which
// defeats the point of having auto-upgrade enabled at all. Only ONE upgrade is
// ever owed, because the gate is "have we fired today", not a queue of windows.
func shouldAutoUpgradeNow(mode, lastFiredDate string, now time.Time) autoUpgradeDecision {
	return shouldAutoUpgradeNowSince(mode, lastFiredDate, time.Time{}, now)
}

// shouldAutoUpgradeNowSince also knows when an automatic upgrade last went out
// for this hive, which interval mode gates on (the calendar-day key cannot
// express "eleven hours ago"). A zero lastAt means never (or unknown to the
// caller), which interval mode treats as eligible, matching the cooldown's
// own reading of a first upgrade.
func shouldAutoUpgradeNowSince(mode, lastFiredDate string, lastAt time.Time, now time.Time) autoUpgradeDecision {
	norm := normalizeAutoUpgradeMode(mode)
	if norm == AutoUpgradeModeInstant {
		// Instant hives are ungated and never record a fire date.
		return autoUpgradeDecision{Allowed: true, Reason: "instant mode"}
	}
	if norm == AutoUpgradeModeInterval {
		if remaining := autoUpgradeCooldownRemaining(lastAt, autoUpgradeInterval(), now); remaining > 0 {
			return autoUpgradeDecision{Reason: "inside the minimum interval (" + autoUpgradeIntervalInWords(remaining) + " remains)"}
		}
		// No fire date: the gate is AutoUpgradeLastAt, recorded by
		// recordAutoUpgradeFired when the upgrade actually goes out.
		return autoUpgradeDecision{Allowed: true, Reason: "interval elapsed"}
	}

	loc, err := autoUpgradeLocation()
	if err != nil {
		// Fail safe: behave as instant rather than never upgrading.
		return autoUpgradeDecision{Allowed: true, Reason: "timezone unavailable — falling back to instant"}
	}

	local := now.In(loc)
	today := local.Format(autoUpgradeDateFormat)

	if norm == AutoUpgradeModeWeekly {
		// "Have we fired this ISO week" is the gate, evaluated in ET. The
		// stored fire date is a concrete calendar day, so a hive switched
		// from daily to weekly mid-week keeps a meaningful record.
		if lastFiredDate != "" {
			if fired, perr := time.ParseInLocation(autoUpgradeDateFormat, lastFiredDate, loc); perr == nil {
				fy, fw := fired.ISOWeek()
				ny, nw := local.ISOWeek()
				if fy == ny && fw == nw {
					return autoUpgradeDecision{Reason: "already upgraded this week"}
				}
			}
			// An unparseable record is treated as "never fired" — firing a
			// week early is a far better failure than never firing again.
		}
		// ISO day-of-week (Mon=1 … Sun=7): the window opens Tuesday at
		// autoUpgradeDailyHour and stays open through Sunday, so a hub that
		// missed the Tuesday hour still fires later the same week.
		dayISO := int(local.Weekday())
		if dayISO == 0 {
			dayISO = 7
		}
		openDay := int(autoUpgradeWeeklyDay)
		if dayISO < openDay || (dayISO == openDay && local.Hour() < autoUpgradeDailyHour) {
			return autoUpgradeDecision{Reason: "before the weekly window"}
		}
		return autoUpgradeDecision{Allowed: true, FireDate: today, Reason: "weekly window open"}
	}

	if lastFiredDate == today {
		return autoUpgradeDecision{Reason: "already upgraded today"}
	}
	if local.Hour() < autoUpgradeDailyHour {
		return autoUpgradeDecision{Reason: "before the daily window"}
	}
	return autoUpgradeDecision{Allowed: true, FireDate: today, Reason: "daily window open"}
}

func shouldAutoUpgradeNowForChannel(mode, lastFiredDate, channel string, now time.Time) autoUpgradeDecision {
	return shouldAutoUpgradeNowForChannelSince(mode, lastFiredDate, time.Time{}, channel, now)
}

// shouldAutoUpgradeNowForChannelSince is shouldAutoUpgradeNowForChannel with
// the last automatic upgrade's timestamp, which interval mode gates on.
func shouldAutoUpgradeNowForChannelSince(mode, lastFiredDate string, lastAt time.Time, channel string, now time.Time) autoUpgradeDecision {
	if channel == ReleaseChannelCandidate && !candidateAutoUpgradeScheduleOverride() {
		return autoUpgradeDecision{Allowed: true, Reason: "candidate channel tracks each published image"}
	}
	return shouldAutoUpgradeNowSince(mode, lastFiredDate, lastAt, now)
}

// autoUpgradeScheduleCandidateBypass names the effective schedule of a
// candidate-channel hive whose stored daily/weekly mode is not being honored.
const autoUpgradeScheduleCandidateBypass = "candidate-bypass"

// effectiveAutoUpgradeSchedule reports the schedule actually in force for a
// hive. It returns the normalized configured mode unless the candidate bypass
// applies, in which case it returns autoUpgradeScheduleCandidateBypass. The
// dashboard and the audit log read this instead of re-deriving the env logic.
func effectiveAutoUpgradeSchedule(mode, channel string) string {
	if channel == ReleaseChannelCandidate && !candidateAutoUpgradeScheduleOverride() {
		return autoUpgradeScheduleCandidateBypass
	}
	return normalizeAutoUpgradeMode(mode)
}

func candidateAutoUpgradeScheduleOverride() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(candidateRespectAutoUpgradeScheduleEnv))) {
	case "0", "false", "no", "off":
		return false
	default:
		// The dashboard renders a candidate hive's stored daily/weekly mode as
		// the operator-visible cadence. Respect that cadence unless a deployment
		// explicitly opts back into candidate-continuous tracking.
		return true
	}
}

// defaultUpgradeWaveSize bounds concurrent auto-upgrades per cluster (the
// "wave"). At fleet scale an unbounded rollout is an image-pull and PVC IO
// storm. The hive image is ~7 GB, and on 2026-12-01 a burst of concurrent
// pulls on one cluster timed out ~62 container creates (#20919), so the
// default is deliberately small: a few pods at a time still converges a
// cluster within the scheduled window because upgrade starts are also spread
// across it (see autoUpgradeStaggerRemaining).
const defaultUpgradeWaveSize = 4

// upgradeWaveSize returns the per-cluster concurrent upgrade bound. The
// dashboard-saved Scale Controls value wins; HIVE_UPGRADE_WAVE_SIZE is the
// initial default. Read every trigger tick, so a saved change is live.
func upgradeWaveSize() int {
	return settingOrEnv(getScaleSettings().UpgradeWaveSize, "HIVE_UPGRADE_WAVE_SIZE", defaultUpgradeWaveSize)
}

// defaultUpgradeSpreadMinutes is how wide the per-hive stagger inside the
// daily/weekly window is (#20919). Without it every scheduled hive became
// eligible in the same poll cycle once autoUpgradeDailyHour passed. Two hours
// keeps every start inside staffed working hours (13:00 to 15:00 ET).
const defaultUpgradeSpreadMinutes = 120

// maxUpgradeSpread keeps hour+offset on the same ET calendar day, so the
// "at most once per day" key and the missed-window semantics are unchanged.
const maxUpgradeSpread = time.Duration(24-autoUpgradeDailyHour)*time.Hour - time.Minute

// upgradeSpread returns the stagger width for scheduled auto-upgrades. Same
// precedence as upgradeWaveSize: the dashboard-saved Scale Controls value
// wins, then HIVE_UPGRADE_SPREAD_MINUTES, then the built-in default. Clamped
// to maxUpgradeSpread.
func upgradeSpread() time.Duration {
	d := time.Duration(settingOrEnv(getScaleSettings().UpgradeSpreadMinutes, "HIVE_UPGRADE_SPREAD_MINUTES", defaultUpgradeSpreadMinutes)) * time.Minute
	if d > maxUpgradeSpread {
		d = maxUpgradeSpread
	}
	return d
}

// autoUpgradeStaggerOffset is a hive's deterministic offset inside the
// window: a hash of its id modulo the spread, at one-second resolution. It
// depends only on the id and the spread, so a hive keeps the same start time
// across hub restarts and no per-hive state has to be persisted.
func autoUpgradeStaggerOffset(hiveID string, spread time.Duration) time.Duration {
	secs := int64(spread / time.Second)
	if secs <= 0 {
		return 0
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(hiveID))
	return time.Duration(int64(h.Sum32())%secs) * time.Second
}

// autoUpgradeStaggerRemaining reports how long a daily/weekly hive whose
// window is otherwise open must still wait for its own start slot
// (autoUpgradeDailyHour plus its offset). It only ever delays within the
// window's OPENING day: a daily hive seen after its slot, or a weekly hive on
// any later day of the week, gets 0, so a hub that was down across the window
// still fires on the next cycle it sees (the missed-window semantics of
// shouldAutoUpgradeNow). Instant hives are never staggered.
func autoUpgradeStaggerRemaining(hiveID, mode string, now time.Time, spread time.Duration) time.Duration {
	norm := normalizeAutoUpgradeMode(mode)
	if norm == AutoUpgradeModeInstant || norm == AutoUpgradeModeInterval {
		// Interval hives have no window to stagger inside: their gate is the
		// time since their own last upgrade, not a shared hour of the day.
		return 0
	}
	loc, err := autoUpgradeLocation()
	if err != nil {
		return 0
	}
	local := now.In(loc)
	if norm == AutoUpgradeModeWeekly && local.Weekday() != autoUpgradeWeeklyDay {
		return 0
	}
	y, m, d := local.Date()
	slot := time.Date(y, m, d, autoUpgradeDailyHour, 0, 0, 0, loc).Add(autoUpgradeStaggerOffset(hiveID, spread))
	if local.Before(slot) {
		return slot.Sub(local)
	}
	return 0
}

// isPlaceholderSlot reports whether a hive is an unclaimed placeholder slot.
// Nobody is using one, so it is upgraded after every claimed hive on the
// cluster and never takes a wave slot ahead of a customer.
func isPlaceholderSlot(h *SaaSHive) bool {
	return h != nil && h.Status == statusAvailable
}

// autoUpgradeHoldNow timestamps holds and evaluates the Eastern schedule.
// Tests can open a daily or weekly window deterministically.
var autoUpgradeHoldNow = time.Now

// scheduledUpgradeWindowOpen reports whether a daily/weekly hive's window is
// open right now, i.e. the schedule itself would let it upgrade this cycle.
// Instant hives have no window and report false.
func scheduledUpgradeWindowOpen(mode, lastFiredDate string, now time.Time) bool {
	return shouldAutoUpgradeNow(mode, lastFiredDate, now).FireDate != ""
}

// noteScheduledUpgradeHold persists why a scheduled hive was not upgraded while
// its window was open (#11196), or clears the record when reason is "". The
// heartbeat relays it to the spoke so its dashboard can say WHY the 13:00
// window passed without an upgrade instead of only showing the last one. It
// writes only when the reason changes, so a hold that persists across poll
// cycles costs one save, not one per cycle. Same re-read-before-save pattern as
// recordAutoUpgradeFired; a save failure is logged, not fatal.
func (s *HubServer) noteScheduledUpgradeHold(h *SaaSHive, reason string, now time.Time) {
	if h == nil || h.AutoUpgradeHoldReason == reason {
		return
	}
	at := time.Time{}
	if reason != "" {
		at = now.UTC()
		s.logger.Info("scheduled auto-upgrade held while its window is open",
			"hive_id", h.ID, "mode", normalizeAutoUpgradeMode(h.AutoUpgradeMode), "reason", reason)
	}
	h.AutoUpgradeHoldReason = reason
	h.AutoUpgradeHoldAt = at
	stored := loadSaaSHive(h.ID)
	if stored == nil {
		stored = h
	}
	stored.AutoUpgradeHoldReason = reason
	stored.AutoUpgradeHoldAt = at
	if err := saveSaaSHive(stored); err != nil {
		s.logger.Warn("failed to persist scheduled auto-upgrade hold reason",
			"hive_id", h.ID, "error", err)
	}
}
