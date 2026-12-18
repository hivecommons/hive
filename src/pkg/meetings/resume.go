package meetings

import (
	"context"
	"errors"
	"time"
)

// Resuming a meeting Quorum lost (live meeting test: a quorum restart killed
// the child mid-meeting, the stream returned ErrStreamGone, and the record
// was simply marked quorum_lost_meeting, so the meeting was over). The
// event stream already reconnects while Quorum still knows the meeting; this
// file handles the case where it no longer does: hive joins the same
// platform meeting again, bounded, posts one line to the room, and follows
// the new native id. When no bounded attempt succeeds the record says the
// meeting is resumable, so an operator or the panel can retry it.

// Resume defaults.
const (
	// DefaultResumeAttempts bounds the rejoin tries after Quorum lost the
	// meeting.
	DefaultResumeAttempts = 3
	// DefaultResumeBackoff is the first wait between tries; it doubles.
	DefaultResumeBackoff = 2 * time.Second
	// ResumedText is the one line the room hears after a rejoin.
	ResumedText = "I lost the connection for a moment - I'm back."
)

// resumable reports whether the meeting records enough platform identity to
// join it again.
func resumable(mt Meeting) bool {
	if mt.Platform == PlatformDiscord {
		return mt.GuildID != "" && mt.ChannelID != ""
	}
	return mt.URL != ""
}

// rejoin tries to put hive back in the same platform meeting after Quorum
// lost nativeID. It returns the refreshed record and whether it succeeded.
// It is bounded: attempts tries, each with the manager's call timeout and an
// exponential backoff between them, all inside ctx.
func (m *Manager) rejoin(ctx context.Context, id string) (Meeting, bool) {
	mt, err := m.opts.Store.Get(id)
	if err != nil || mt.State.Terminal() && !mt.Resumable {
		return mt, false
	}
	if !resumable(mt) {
		m.markLost(id, false, nil)
		return mt, false
	}
	// A newer meeting may have taken the channel since Quorum lost this one.
	release, err := m.claimChannel(mt, nil)
	if err != nil {
		m.markLost(id, true, err)
		mt, _ = m.opts.Store.Get(id)
		return mt, false
	}
	defer release()
	attempts := m.opts.ResumeAttempts
	if attempts <= 0 {
		attempts = DefaultResumeAttempts
	}
	backoff := m.opts.ResumeBackoff
	if backoff <= 0 {
		backoff = DefaultResumeBackoff
	}
	args := JoinArgs{
		URL: mt.URL, DisplayName: m.opts.BotName, Platform: mt.Platform,
		GuildID: mt.GuildID, ChannelID: mt.ChannelID,
		Voice: mt.VoiceCapable, VoiceID: m.opts.VoiceID,
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if ctx.Err() != nil {
			break
		}
		cctx, cancel := context.WithTimeout(ctx, m.opts.CallTimeout)
		res, err := m.opts.Quorum.Join(cctx, args)
		cancel()
		if err == nil {
			return m.resumed(mt, res), true
		}
		lastErr = err
		if errors.Is(err, ErrJoinSuperseded) || IsCode(err, CodeBlocked) {
			break
		}
		m.log.Warn("[meetings] rejoining a meeting quorum lost failed", "meeting", id, "attempt", i+1, "error", err)
		if i == attempts-1 {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff << i):
		}
	}
	m.markLost(id, true, lastErr)
	mt, _ = m.opts.Store.Get(id)
	return mt, false
}

// resumed records a successful rejoin: the new native id, a clean stream,
// and the room notice.
func (m *Manager) resumed(mt Meeting, res JoinResult) Meeting {
	now := m.opts.Now()
	out, err := m.update(mt.ID, nil, func(cur *Meeting) {
		cur.NativeID = res.MeetingID
		cur.StreamResumed++
		cur.StateReason, cur.StateMessage = "", ""
		cur.Resumable = false
		// A new Quorum meeting starts a new sequence space and a new
		// session clock: the old replay cursor and consent fence would
		// drop every new line.
		cur.LastSeq, cur.ConsentSeq, cur.ConsentSpeechEnd = 0, 0, 0
		if knownStates[res.State] && !res.State.Terminal() {
			cur.State = res.State
		} else {
			cur.State = StateJoining
		}
		if cur.LiveAt == nil {
			cur.LiveAt = &now
		}
	})
	if err != nil {
		m.log.Warn("[meetings] recording a resumed meeting failed", "meeting", mt.ID, "error", err)
		return mt
	}
	m.notifyResumed(out)
	return out
}

// markLost marks a meeting Quorum lost. Resumable is set when it has a
// platform identity and a later retry could still rejoin it; cause, the
// last rejoin error when there was one, becomes its StateMessage.
func (m *Manager) markLost(id string, resumableNow bool, cause error) {
	_, err := m.update(id, nil, func(mt *Meeting) {
		if mt.State.Terminal() {
			return
		}
		mt.StreamLost++
		mt.State, mt.StateReason = StateFailed, ReasonQuorumLost
		mt.StateMessage = ""
		if cause != nil {
			mt.StateMessage = stateMessage(cause)
		}
		mt.Resumable = resumableNow
		mt.EndedAt = timePtr(m.opts.Now())
	})
	if err != nil {
		m.log.Warn("[meetings] marking a lost meeting failed", "meeting", id, "error", err)
	}
}

// notifyResumed posts the one-line notice that hive is back. It never
// posts before the consent notice went out.
func (m *Manager) notifyResumed(mt Meeting) {
	if mt.ConsentPostedAt == nil || mt.NativeID == "" {
		return
	}
	cctx, cancel := context.WithTimeout(m.ctx, m.opts.CallTimeout)
	defer cancel()
	if err := m.opts.Quorum.ChatPost(cctx, mt.NativeID, ResumedText); err != nil {
		m.log.Info("[meetings] posting the resumed-meeting notice failed", "meeting", mt.ID, "error", err)
	}
}
