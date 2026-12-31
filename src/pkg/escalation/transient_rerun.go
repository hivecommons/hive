package escalation

// Transient-triage re-run (projectbluefin/common#1647).
//
// When an agent diagnoses a red check as infrastructure, not the change (a
// runner's apt mirror dropping the connection, a lost runner), the repair is
// a re-run of the failed jobs, not a commit. Before this the fix loop kept
// kicking the owning agent: each kick was a delivered re-dispatch, the agent
// answered each one with the same "infrastructure, not this change" comment,
// and the sixth kick escalated the PR to a person. A lane then pushed an
// empty "retrigger CI" commit, which re-arms review fences and can dismiss
// approvals.
//
// The agent's triage reaches the hive as the `hive-ci-transient` marker
// (github.PullRequest.TransientCITriaged). ObserveRed records the head it
// covers; while a re-run of that head is owed, the fix-kick paths stand down
// (TransientRerunOwed) and the eval cycle re-runs the failed jobs once
// (RecordTransientRerun). The re-run gives the failing checks new run ids, so
// the markers go stale by themselves: a head that is red again afterwards is
// back in the ordinary fix loop, with its usual budget and escalation.

// noteOptionalTransientLocked records the triaged head of a PR whose only red
// checks are ones the base does not require. Such a PR is Pending, not Red: it
// starts no staleness clock, spends no budget and is never escalated, but its
// triaged head still owes the one re-run (hivecommons/hive#29147). s.mu is held.
func (s *Store) noteOptionalTransientLocked(key string, o Observation) {
	if !o.Pending || !o.TransientTriaged || o.HeadSHA == "" {
		return
	}
	e := s.entries[key]
	if e == nil {
		e = &Entry{Machinery: MachineryVersion, AwaitingDecision: o.AwaitingDecision}
		s.entries[key] = e
	}
	e.TransientTriagedSHA, e.UpdatedAt = o.HeadSHA, s.now()
}

// TransientRerunOwed reports that the PR's red head is transient-triaged and
// the hive has not yet re-run its failed jobs. headSHA "" means the head the
// ledger last saw red (the merge watcher's hook knows only the PR number).
// A re-run that was only asked of the repository's own workflow
// (RecordTransientRerunRequested) stays owed until the failing checks have run
// again. An escalated PR is a person's, so nothing is owed on it.
func (s *Store) TransientRerunOwed(repo string, number int, headSHA string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil || e.Escalated || e.ReporterTrustReason != "" {
		return false
	}
	if headSHA == "" {
		headSHA = e.CurRedSHA
	}
	return headSHA != "" && e.TransientTriagedSHA == headSHA &&
		(e.TransientRerunSHA != headSHA || e.TransientRerunSkipped == transientRerunRequested)
}

// transientRerunRequested is kept in TransientRerunSkipped while a re-run was
// asked of the repository's own workflow and the triage still covers the head,
// so the failed checks have not run again. ObserveRed clears it once they have.
const transientRerunRequested = "rerun-requested"

// RecordTransientRerunRequested records that the head's re-run was asked of the
// repository's own workflow, which may refuse or lose the request
// (hivecommons/hive#28257). It reports whether this is the first request for
// the head, so the caller audits it once. The check and the write are one
// locked step, so two callers cannot both read the head as unrequested.
func (s *Store) RecordTransientRerunRequested(repo string, number int, headSHA string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	first := e == nil || e.TransientRerunSHA != headSHA || e.TransientRerunSkipped != transientRerunRequested
	if first && headSHA != "" {
		s.recordTransientRerunOutcomeLocked(Key(repo, number), headSHA, transientRerunRequested)
	}
	return first
}

// noteTransientRerunAnswered ends the requested state: the head is green, or
// its triage no longer covers the failing checks because they ran again.
func (e *Entry) noteTransientRerunAnswered() {
	if e.TransientRerunSkipped == transientRerunRequested {
		e.TransientRerunSkipped = ""
	}
}

// TransientRerunForbidden is the skip reason recorded when GitHub refused the
// head's re-run because the hive's App may not re-run Actions jobs, and the
// repository's own workflow could not be asked for it or did not answer
// (github.CIRerunSkippedForbidden).
const TransientRerunForbidden = "rerun-forbidden"

// TransientRerunRefused reports that the PR's red head is still
// transient-triaged and the hive may not re-run its failed jobs. No fixer can
// repair that head: only a person's re-run can. headSHA "" means the head the
// ledger last saw red. A re-run gives the checks new run ids, so the triage
// goes stale and this turns false by itself.
func (s *Store) TransientRerunRefused(repo string, number int, headSHA string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil {
		return false
	}
	if headSHA == "" {
		headSHA = e.CurRedSHA
	}
	return e.TransientTriagedSHA == headSHA && e.transientRerunForbidden(headSHA)
}

// transientRerunForbidden reports that headSHA's one re-run was spent on a
// refusal by GitHub.
func (e *Entry) transientRerunForbidden(headSHA string) bool {
	return headSHA != "" && e.TransientRerunSHA == headSHA && e.TransientRerunSkipped == TransientRerunForbidden
}

// RecordTransientRerun marks the head's one transient re-run as spent. The
// caller records it once the attempt is settled: re-run, refused by the
// write-back gate or by GitHub, or nothing left to re-run. An attempt that
// failed for a reason a later pass can clear (an API error) is not recorded.
func (s *Store) RecordTransientRerun(repo string, number int, headSHA string) {
	s.RecordTransientRerunOutcome(repo, number, headSHA, "")
}

// RecordTransientRerunOutcome is RecordTransientRerun that also keeps why the
// spent re-run re-ran nothing (skipped; "" when the failed jobs were re-run),
// so the dependency-bot hand-off can tell a person whether the re-run
// happened (TransientRerunOutcome).
func (s *Store) RecordTransientRerunOutcome(repo string, number int, headSHA, skipped string) {
	if headSHA == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordTransientRerunOutcomeLocked(Key(repo, number), headSHA, skipped)
}

// recordTransientRerunOutcomeLocked is RecordTransientRerunOutcome with s.mu
// already held, so a caller can pair the write with its own read of the entry.
func (s *Store) recordTransientRerunOutcomeLocked(key string, headSHA, skipped string) {
	e := s.entries[key]
	if e == nil {
		e = &Entry{Machinery: MachineryVersion}
		s.entries[key] = e
	}
	e.TransientRerunSHA = headSHA
	e.TransientRerunSkipped = skipped
	e.UpdatedAt = s.now()
	s.saveLocked()
}

// TransientRerunOutcome reports whether the head's one transient re-run is
// spent and, if it is, why it re-ran nothing ("" when the failed jobs were
// re-run, or asked for: TransientRerunOwed is then true as well until they ran).
func (s *Store) TransientRerunOutcome(repo string, number int, headSHA string) (spent bool, skipped string) {
	if headSHA == "" {
		return false, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil || e.TransientRerunSHA != headSHA {
		return false, ""
	}
	if e.TransientRerunSkipped == transientRerunRequested {
		return true, ""
	}
	return true, e.TransientRerunSkipped
}
