package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
)

// spoolHarness is a verdict harness whose reviewer kick runs in a sandbox:
// its requests reach the relay only through a registered sandbox review
// spool (hivecommons/hive#20308).
type spoolHarness struct {
	*verdictHarness
	spool     string
	manifest  string
	key       string
	authzSeen []string
}

const spoolReviewer = "reviewer"

func newSpoolHarness(t *testing.T) *spoolHarness {
	t.Helper()
	h := &spoolHarness{verdictHarness: newVerdictHarness(t)}
	work := t.TempDir()
	t.Setenv("HIVE_WORK_DIR", work)
	manifests := crux.SandboxReviewSpoolsDir(work)
	if err := os.MkdirAll(manifests, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(manifests, 0o700); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	h.spool = filepath.Join(workspace, filepath.FromSlash(crux.SandboxReviewSpoolRelPath))
	if err := os.MkdirAll(h.spool, 0o770); err != nil {
		t.Fatal(err)
	}
	h.key = crux.SandboxReviewMAC("test-key", []byte(spoolReviewer))
	m := crux.SandboxReviewSpool{Agent: spoolReviewer, Spool: h.spool, Key: h.key, StartedAt: time.Now().UTC()}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	h.manifest = filepath.Join(manifests, spoolReviewer+"-1.json")
	if err := os.WriteFile(h.manifest, b, 0o600); err != nil {
		t.Fatal(err)
	}
	// A staged spool file is hive's, so the authorizer gets fileUID 0, as
	// on the GitHub review watcher.
	h.relay.reviewAuthz = func(agent string, fileUID int) error {
		h.authzSeen = append(h.authzSeen, agent)
		if agent != spoolReviewer || fileUID != 0 {
			return errors.New("not this agent's request")
		}
		return nil
	}
	return h
}

// writeSpooled writes req into the spool as hive-review does in a sandbox:
// the request JSON in an envelope MACed with key under kind.
func (h *spoolHarness) writeSpooled(t *testing.T, name, kind, key string, req any) string {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	env := crux.SandboxReviewEnvelope{Kind: kind, Request: string(raw), MAC: crux.SandboxSpoolMAC(key, kind, raw)}
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.spool, name)
	if err := os.WriteFile(path, b, 0o660); err != nil {
		t.Fatal(err)
	}
	return path
}

// A spooled record_verdict on a forge-only hive is admitted as the
// manifest's agent, recorded, and its result is mirrored back to the spool.
func TestForgeRelayServesSpooledVerdict(t *testing.T) {
	h := newSpoolHarness(t)
	req := h.verdictRequest(t, "someone-else") // the manifest's agent wins
	path := h.writeSpooled(t, "v.json", "", h.key, req)
	h.relay.scanOnce(context.Background())

	var rr github.ReviewResponse
	readRelayResult(t, path, &rr)
	if !rr.OK || rr.State != github.ReviewEventRecordVerdict || rr.Number != 7 {
		t.Fatalf("mirrored result = %+v, want OK record_verdict", rr)
	}
	assertExists(t, path, false)
	if len(h.authzSeen) != 1 || h.authzSeen[0] != spoolReviewer {
		t.Errorf("authorized as %v, want only the manifest's agent %q", h.authzSeen, spoolReviewer)
	}
	got := h.reports(t)
	if len(got) != 1 || got[0].HeadSHA != forgeVerdictHead {
		t.Fatalf("recorded reports = %+v, want one for the forge head", got)
	}
	if len(h.writer.comments)+len(h.writer.specs)+len(h.writer.labels) != 0 {
		t.Errorf("a spooled record_verdict wrote to the forge: %+v", h.writer)
	}
}

// A spooled request without this run's MAC is set aside and never staged,
// and a replay of an accepted request is refused, as on GitHub.
func TestForgeRelayRefusesBadSpoolMAC(t *testing.T) {
	t.Run("wrong key", func(t *testing.T) {
		h := newSpoolHarness(t)
		path := h.writeSpooled(t, "v.json", "", "another-runs-key-0123456789abcdef", h.verdictRequest(t, spoolReviewer))
		h.relay.scanOnce(context.Background())
		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if rr.OK || !strings.Contains(rr.Error, "MAC") {
			t.Fatalf("result = %+v, want a MAC refusal", rr)
		}
		assertExists(t, path+".rejected", true)
		if len(h.authzSeen) != 0 || len(h.reports(t)) != 0 {
			t.Fatalf("a mis-signed request reached admission (authz %v)", h.authzSeen)
		}
	})
	t.Run("replay", func(t *testing.T) {
		h := newSpoolHarness(t)
		req := h.verdictRequest(t, spoolReviewer)
		h.writeSpooled(t, "v.json", "", h.key, req)
		h.relay.scanOnce(context.Background())
		replay := h.writeSpooled(t, "v2.json", "", h.key, req)
		h.relay.scanOnce(context.Background())
		var rr github.ReviewResponse
		readRelayResult(t, replay, &rr)
		if rr.OK || !strings.Contains(rr.Error, "replay") {
			t.Fatalf("result = %+v, want a replay refusal", rr)
		}
		if len(h.authzSeen) != 1 {
			t.Errorf("authorized %d requests, want only the first", len(h.authzSeen))
		}
	})
}

// A manifest the relay cannot trust (a group-writable one) is never read, so
// nothing in its spool is served.
func TestForgeRelayIgnoresUntrustedSpoolManifest(t *testing.T) {
	h := newSpoolHarness(t)
	if err := os.Chmod(h.manifest, 0o620); err != nil {
		t.Fatal(err)
	}
	path := h.writeSpooled(t, "v.json", "", h.key, h.verdictRequest(t, spoolReviewer))
	h.relay.scanOnce(context.Background())
	assertExists(t, path, true)
	if len(h.authzSeen) != 0 || len(h.reports(t)) != 0 {
		t.Fatalf("a request under an untrusted manifest was served (authz %v)", h.authzSeen)
	}
}

// A spooled review event that posts to the forge is served like one in the
// review dir (#22074), attributed to the manifest's agent; the other spool
// kinds are still refused with a reason, so the sandbox does not wait on
// them.
func TestForgeRelayRefusesSpooledWriteEventsAndKinds(t *testing.T) {
	h := newSpoolHarness(t)
	h.openedPR(t)
	approve := h.writeSpooled(t, "a.json", "", h.key, github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "approve", Body: "clean", Agent: spoolReviewer})
	issue := h.writeSpooled(t, "i.json", crux.SandboxSpoolKindIssue, h.key, github.IssueRequest{Repo: "acme/widgets", Title: "t", Body: "b", Agent: spoolReviewer})
	h.relay.scanOnce(context.Background())

	var rr github.ReviewResponse
	readRelayResult(t, approve, &rr)
	if !rr.OK || rr.State != "approved" {
		t.Errorf("approve result = %+v, want a posted approval", rr)
	}
	if len(h.writer.reviews) != 1 || h.writer.reviews[0].event != forge.ReviewEventApprove {
		t.Errorf("posted reviews = %+v, want one approval", h.writer.reviews)
	}
	var ir github.IssueResponse
	readRelayResult(t, issue, &ir)
	if ir.OK || ir.Error != github.SandboxSpoolKindUnsupported {
		t.Errorf("issue result = %+v, want %q", ir, github.SandboxSpoolKindUnsupported)
	}
	if len(h.writer.comments)+len(h.writer.specs)+len(h.writer.labels) != 0 {
		t.Errorf("an unserved spool kind wrote to the forge: %+v", h.writer)
	}
}
