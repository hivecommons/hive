package meetings

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// readOnlyMeetings makes every stored meeting record unwritable.
func readOnlyMeetings(t *testing.T, s *Store) {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(s.dir, "*"))
	if err != nil {
		t.Error(err)
	}
	for _, dir := range dirs {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Error(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, storeDirMode) })
	}
}

type unwritableJoin struct {
	*fakeQuorum
	before func()
}

func (q unwritableJoin) Join(context.Context, JoinArgs) (JoinResult, error) {
	q.before()
	return JoinResult{}, errors.New("join refused")
}

func TestDroppedSaveErrorsAreLogged(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	setup := func(t *testing.T, q Quorum) (*Manager, *bytes.Buffer) {
		m := newTestManager(t, q, 0)
		var buf bytes.Buffer
		m.log = slog.New(slog.NewTextHandler(&buf, nil))
		return m, &buf
	}
	posted := time.Now().Add(-time.Hour)
	live := Meeting{ID: "m1", State: StateLive, ConsentPostedAt: &posted}
	wantLog := func(t *testing.T, buf *bytes.Buffer, msg string) {
		t.Helper()
		if !strings.Contains(buf.String(), msg) {
			t.Errorf("log %q does not contain %q", buf.String(), msg)
		}
	}

	t.Run("finish", func(t *testing.T) {
		m, buf := setup(t, newFakeQuorum())
		if err := m.opts.Store.Save(live); err != nil {
			t.Fatal(err)
		}
		readOnlyMeetings(t, m.opts.Store)
		_, _ = m.finish(live.ID, StateEnded, ReasonHiveLeave, nil)
		wantLog(t, buf, "saving a meeting update")
	})

	t.Run("replay cursor", func(t *testing.T) {
		m, buf := setup(t, newFakeQuorum())
		if err := m.opts.Store.Save(live); err != nil {
			t.Fatal(err)
		}
		// The transcript must exist so that appending still works.
		if err := m.opts.Store.AppendTranscript(live.ID, Event{Type: EventChat, Seq: 1}); err != nil {
			t.Fatal(err)
		}
		readOnlyMeetings(t, m.opts.Store)
		m.handleLine(context.Background(), live.ID, Event{Type: EventChat, Seq: 2, Text: "hello"})
		wantLog(t, buf, "saving the replay cursor")
	})

	t.Run("failed join", func(t *testing.T) {
		q := &unwritableJoin{fakeQuorum: newFakeQuorum()}
		m, buf := setup(t, q)
		q.before = func() { readOnlyMeetings(t, m.opts.Store) }
		_, _ = m.start(context.Background(), Meeting{ID: "m1", CreatedAt: posted}, JoinArgs{})
		wantLog(t, buf, "saving a failed join")
	})
}
