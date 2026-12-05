package live

import (
	"context"
	"time"
)

// The live chat progress indicator (operator request): while Betty's deep
// dive runs, one chat line says she is looking and its dots advance on an
// interval, instead of her saying a long "I will go look" sentence. When
// the answer is ready the line is edited to the answer (chat) or to "Done."
// (spoken answer, failure), then the animation stops. A platform that
// cannot edit (Vexa) or a Quorum without chat.edit keeps the static
// "Looking." line; the answer is never lost to a failed edit.
const (
	// DefaultProgressEditEvery spaces the dot edits: at least two seconds
	// apart, so the platform is never hammered.
	DefaultProgressEditEvery = 2 * time.Second
	// DefaultProgressMaxDuration bounds the animation: past it the line is
	// left as "Done." and the answer, when it comes, is posted normally.
	DefaultProgressMaxDuration = 30 * time.Second
	// progressMaxDots is how many dots the line advances to; it does not
	// keep cycling, so no edit is repeated for no change.
	progressMaxDots = 3
	// progressPostTimeout bounds the line's first post; progressEditTimeout
	// bounds one edit, kept under progressReplaceTimeout so the session
	// knows the answer edit's verdict before it posts the answer itself.
	progressPostTimeout    = 10 * time.Second
	progressEditTimeout    = 4 * time.Second
	progressReplaceTimeout = 5 * time.Second
)

// progressStop ends the animation: replace the line with text (chat
// answer), or edit it to "Done." when text is empty (spoken answer,
// failure, timeout).
type progressStop struct {
	text    string
	replace bool
}

// researchProgress is one deep dive's live chat line.
type researchProgress struct {
	rid string
	// stop and ack carry the end of the animation and the result of a
	// replace edit; both are buffered so the session never blocks on a
	// slow meeting.
	stop chan progressStop
	ack  chan bool
	done chan struct{}
}

// startProgress posts and animates the live progress line for a deep dive
// that was just dispatched. It runs on the session goroutine.
func (s *session) startProgress(ctx context.Context, it *ResearchItem) {
	if !it.Betty || s.persona == nil || s.progress == nil {
		return
	}
	poster, ok := s.r.opts.Meetings.(ProgressPoster)
	if !ok {
		return
	}
	editor, ok := s.r.opts.Meetings.(ChatEditor)
	if !ok {
		return
	}
	if _, exists := s.progress[it.RID]; exists {
		return
	}
	p := &researchProgress{
		rid:  it.RID,
		stop: make(chan progressStop, 1),
		ack:  make(chan bool, 1),
		done: make(chan struct{}),
	}
	s.progress[it.RID] = p
	// The animation lives as long as the meeting, not as long as the call
	// that dispatched the research (an approval request returns at once).
	if s.ctx != nil {
		ctx = s.ctx
	}
	go s.animateProgress(ctx, p, poster, editor)
}

// stopProgress ends a deep dive's animation without replacing the line: it
// stays as "Done." (best effort). It runs on the session goroutine.
func (s *session) stopProgress(rid string) {
	p := s.progress[rid]
	if p == nil {
		return
	}
	delete(s.progress, rid)
	select {
	case p.stop <- progressStop{}:
	default:
	}
}

// replaceProgress ends a chat deep dive's animation by editing the line to
// the answer. It reports whether the edit landed; on false the caller posts
// the answer as a new line, so an edit that is unavailable or fails never
// loses the answer. It runs on the session goroutine and waits at most
// progressReplaceTimeout.
func (s *session) replaceProgress(ctx context.Context, rid, text string) bool {
	p := s.progress[rid]
	if p == nil {
		return false
	}
	delete(s.progress, rid)
	select {
	case p.stop <- progressStop{text: text, replace: true}:
	default:
		return false
	}
	timer := time.NewTimer(progressReplaceTimeout)
	defer timer.Stop()
	select {
	case ok := <-p.ack:
		return ok
	case <-p.done:
		// The animator acks before it closes done, so both can be ready
		// here: read the verdict first, or a landed edit is posted twice.
		select {
		case ok := <-p.ack:
			return ok
		default:
			// The animation had already stopped (no message id, edit
			// unsupported, or it failed): post the answer normally.
			return false
		}
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}
}

// animateProgress owns one progress line: it posts it, advances its dots,
// and edits it once more when the session stops it. It touches no session
// state, so it is safe off the session goroutine.
func (s *session) animateProgress(ctx context.Context, p *researchProgress, poster ProgressPoster, editor ChatEditor) {
	defer close(p.done)
	postCtx, cancel := context.WithTimeout(ctx, progressPostTimeout)
	id, err := poster.PostChatWithID(postCtx, s.id, s.persona.ProgressText(1))
	cancel()
	if err != nil {
		// A Quorum without chat.post message ids still posts the line;
		// there is just nothing to animate.
		fallback, cancel := context.WithTimeout(ctx, progressPostTimeout)
		_ = s.r.opts.Meetings.PostChat(fallback, s.id, s.persona.ProgressText(1))
		cancel()
		return
	}
	if id == "" {
		// The platform posted the line but has no message id (Vexa): keep
		// the static line.
		return
	}
	ticker := time.NewTicker(s.r.opts.ProgressEditEvery)
	defer ticker.Stop()
	deadline := time.NewTimer(s.r.opts.ProgressMaxDuration)
	defer deadline.Stop()
	dots := 1
	edit := func(text string) error {
		cctx, cancel := context.WithTimeout(ctx, progressEditTimeout)
		defer cancel()
		return editor.ChatEdit(cctx, s.id, id, text)
	}
	for {
		if ctx.Err() != nil {
			// The meeting ended: never edit after it.
			return
		}
		select {
		case <-ctx.Done():
			return
		case st := <-p.stop:
			text := s.persona.ProgressDoneText()
			if st.replace && st.text != "" {
				text = st.text
			}
			ok := edit(text) == nil
			if st.replace {
				select {
				case p.ack <- ok:
				default:
				}
			}
			return
		case <-ticker.C:
			if dots >= progressMaxDots {
				continue
			}
			dots++
			if err := edit(s.persona.ProgressText(dots)); err != nil {
				// Editing is not working (permissions, a platform change):
				// leave the static line and stop the animation.
				s.log().Warn("[meetings] progress line edit failed; leaving it static", "rid", p.rid, "error", err)
				return
			}
		case <-deadline.C:
			_ = edit(s.persona.ProgressDoneText())
			return
		}
	}
}
