package scheduler

import (
	"maps"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const supervisorFallbackCadence = 6 * time.Hour

// KickProductionPeriod accounts for the supervisor's fallback so the
// watchdog does not treat deliberate idle time as missing production.
func (s *Scheduler) KickProductionPeriod(agent string, period time.Duration) time.Duration {
	if s.agentRole(agent) == "supervisor" {
		return max(period, supervisorFallbackCadence)
	}
	return period
}

type supervisorKick struct {
	faults      map[string]struct{}
	deliveredAt time.Time
}

func (s *Scheduler) supervisorLaneIdle(target string, faults map[string]struct{}) bool {
	s.mu.RLock()
	last, ok := s.supervisorLastKicks[target]
	s.mu.RUnlock()
	return ok && time.Since(last.deliveredAt) < supervisorFallbackCadence && maps.Equal(last.faults, faults)
}

// RecordSupervisorKick remembers the fault set observed when building a
// scheduled supervisor kick, but only after delivery. Withheld and failed
// kicks must not suppress another attempt to report the same faults.
func (s *Scheduler) RecordSupervisorKick(msg KickMessage, deliveredAt time.Time) {
	if msg.supervisorFaults == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.supervisorLastKicks == nil {
		s.supervisorLastKicks = make(map[string]supervisorKick)
	}
	target := config.CadenceTargetKey(msg.Agent, msg.Repo)
	s.supervisorLastKicks[target] = supervisorKick{faults: msg.supervisorFaults, deliveredAt: deliveredAt}
}
