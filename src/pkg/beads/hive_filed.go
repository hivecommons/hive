package beads

import "time"

// Hive provenance (hivecommons/hive#20485).
//
// The hive writes some beads under an agent's actor (supervisor fault beads,
// advisories it files for the agent). Kick outcomes must not count those as
// the agent's work. Instead of each reader keeping a list of every writer's
// own marker, a hive-side writer stamps the bead where it writes it:
//
//   - MarkHiveFiled after Create sets filed_by=hive, so the whole bead
//     (create and close) is the hive's.
//   - CloseHiveFiled closes a bead with closed_by=hive, so only that close is
//     the hive's; the create still counts for whoever filed it.

const (
	// HiveFiledKey is the metadata key that records who filed a bead.
	HiveFiledKey = "filed_by"
	// HiveClosedKey is the metadata key that records who closed a bead.
	HiveClosedKey = "closed_by"
	// HiveProvenance is the value of HiveFiledKey and HiveClosedKey for a
	// write the hive made itself.
	HiveProvenance = "hive"
	// closeReasonKey matches the key CloseAll and the advisory heal paths
	// write, so every close reason reads the same way.
	closeReasonKey = "close_reason"
)

// MarkHiveFiled stamps filed_by=hive on a bead the hive created.
func (s *Store) MarkHiveFiled(id string) error {
	return s.SetMetadata(id, HiveFiledKey, HiveProvenance)
}

// CloseHiveFiled closes a bead as the hive, stamping closed_by=hive and, when
// reason is not empty, close_reason, in the same write as the close.
func (s *Store) CloseHiveFiled(id, reason string) error {
	return s.Update(id, func(b *Bead) {
		now := flexTime{time.Now().UTC()}
		b.Status = StatusClosed
		b.ClosedAt = &now
		if b.Metadata == nil {
			b.Metadata = make(map[string]interface{})
		}
		b.Metadata[HiveClosedKey] = HiveProvenance
		if reason != "" {
			b.Metadata[closeReasonKey] = reason
		}
	})
}

// IsHiveFiled reports a bead stamped filed_by=hive.
func (b *Bead) IsHiveFiled() bool {
	return b != nil && b.Meta(HiveFiledKey) == HiveProvenance
}

// IsHiveClosed reports a bead closed by CloseHiveFiled.
func (b *Bead) IsHiveClosed() bool {
	return b != nil && b.Meta(HiveClosedKey) == HiveProvenance
}
