package dashboard

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// hivecommons/hive#23264: the persist-failure warning must carry the
// underlying error in its message so the fleet self-report can classify it.
func TestHandleKnowledgeState_PersistFailureLogsCause(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	var logs bytes.Buffer
	h := &ContributeWSHub{logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))}
	c := &ContributorConnection{profile: &ContributorProfile{GitHubUsername: "ghost"}}
	s := &wsSession{h: h, contributor: c}
	loaded := true

	s.handleKnowledgeState(WSMessage{KnowledgeLoaded: &loaded})

	out := logs.String()
	if !strings.Contains(out, "failed to persist contributor knowledge state: ") || !strings.Contains(out, "ghost.json") {
		t.Fatalf("warning lacks the underlying error in its message: %s", out)
	}
}
