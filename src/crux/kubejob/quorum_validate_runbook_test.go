package kubejob

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/internal/testutil"
)

// The Quorum pod validation runbook (#27251, slice 6) is
// src/deploy/quorum-pod-validate.sh plus the stub model it deploys
// (src/deploy/quorum-stub-model.mjs), documented in
// src/docs/quorum-pod-validation.md. These tests hold the three together:
// the stub must really serve the routes the runbook's hive and Quorum are
// pointed at, the script must carry the objects and names the doc promises,
// and the port and labels the script hardcodes must match the ones the pod
// runner in this package sends, so the runbook cannot silently drift from
// the code it validates.

const (
	validateScript = "../../deploy/quorum-pod-validate.sh"
	stubScript     = "../../deploy/quorum-stub-model.mjs"
	validationDoc  = "../../docs/quorum-pod-validation.md"
	// discordSecretSentence is the exact line the owner's direction pinned
	// for the missing-token stop, and the doc's block quote.
	discordSecretSentence = "Create a Discord test bot and put its token in the test hive's Secret, as the runbook says."
	discordSecretName     = "hive-quorum-discord-token"
	discordSecretKey      = "token"
)

func readRunbookFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

// TestQuorumStubModelServesRunbookRoutes runs the stub model the runbook
// deploys and checks every route the runbook's configuration reaches: the
// meetings model (chat completions, whose content must parse as the persona
// answer shape), the TTS service (raw 24 kHz s16le PCM) and the transcription
// service (a fixed line that addresses Betty, so a spoken reply follows). A
// change to the stub that breaks any of these fails the runbook's
// fake-meeting and Discord checks on a cluster; this test fails first, in CI.
func TestQuorumStubModelServesRunbookRoutes(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	// A free port for the stub: bind :0, close, and reuse. The stub reports
	// nothing, so a race here only risks a flake, which the wait below
	// absorbs.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()

	cmd := exec.Command(node, stubScript)
	cmd.Env = append(os.Environ(), "PORT="+port)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the stub model: %v", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}()

	base := "http://127.0.0.1:" + port
	client := &http.Client{Timeout: 5 * time.Second}

	// Wait for the listener on the observable condition, not a fixed sleep
	// (the sleep ratchet forbids adding one).
	var lastErr error
	testutil.EventuallyEveryFunc(t, 10*time.Second, 100*time.Millisecond, func() bool {
		resp, err := client.Get(base + "/healthz")
		if err != nil {
			lastErr = err
			return false
		}
		resp.Body.Close()
		return true
	}, func() string {
		return fmt.Sprintf("stub model did not answer /healthz: %v", lastErr)
	})

	post := func(path string) *http.Response {
		t.Helper()
		resp, err := client.Post(base+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s: status %d", path, resp.StatusCode)
		}
		return resp
	}

	// The meetings model: an OpenAI-compatible chat completion whose content
	// is the persona answer shape (pkg/meetings/betty ParseAnswer reads
	// {"answer", "confidence", ...} out of it).
	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(post("/v1/chat/completions").Body).Decode(&completion); err != nil {
		t.Fatalf("decoding the chat completion: %v", err)
	}
	if len(completion.Choices) != 1 {
		t.Fatalf("chat completion has %d choices, want 1", len(completion.Choices))
	}
	var answer struct {
		Answer     string  `json:"answer"`
		Confidence float64 `json:"confidence"`
	}
	if err := json.Unmarshal([]byte(completion.Choices[0].Message.Content), &answer); err != nil {
		t.Fatalf("the stub's content is not the persona answer shape: %v (content %q)", err, completion.Choices[0].Message.Content)
	}
	if strings.TrimSpace(answer.Answer) == "" {
		t.Fatal("the stub's persona answer is empty; Betty would not speak")
	}
	if answer.Confidence < 0 || answer.Confidence > 1 {
		t.Fatalf("the stub's answer confidence %v is outside [0,1]", answer.Confidence)
	}

	// The TTS service: quorum asks for response_format pcm and reads raw
	// 24 kHz s16le mono samples, so the body must be non-empty, even-length
	// and a plausible clip length.
	pcm, err := io.ReadAll(post("/v1/audio/speech").Body)
	if err != nil {
		t.Fatalf("reading the speech body: %v", err)
	}
	if len(pcm) == 0 || len(pcm)%2 != 0 {
		t.Fatalf("the speech body is %d bytes; want non-empty and even (s16le)", len(pcm))
	}
	if seconds := float64(len(pcm)) / 2 / 24000; seconds < 0.2 || seconds > 5 {
		t.Fatalf("the speech clip is %.2fs; want between 0.2s and 5s", seconds)
	}

	// The transcription service: a fixed line that addresses Betty, so the
	// runbook's Discord listen check produces a reply.
	var transcription struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(post("/v1/audio/transcriptions").Body).Decode(&transcription); err != nil {
		t.Fatalf("decoding the transcription: %v", err)
	}
	if !strings.Contains(strings.ToLower(transcription.Text), "betty") {
		t.Fatalf("the stub's transcription %q does not address Betty, so no spoken reply would follow", transcription.Text)
	}

	// The stats endpoint the Discord step reads to prove the listen and
	// speak paths were really served.
	resp, err := client.Get(base + "/stats")
	if err != nil {
		t.Fatalf("GET /stats: %v", err)
	}
	defer resp.Body.Close()
	var stats struct {
		Chat           int `json:"chat"`
		Speech         int `json:"speech"`
		Transcriptions int `json:"transcriptions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&stats); err != nil {
		t.Fatalf("decoding /stats: %v", err)
	}
	if stats.Chat == 0 || stats.Speech == 0 || stats.Transcriptions == 0 {
		t.Fatalf("/stats did not count the requests above: %+v", stats)
	}
}

// TestQuorumValidationScriptHoldsTheRunbookContract checks the script and
// the doc against each other and against the constants this package sends:
// the Discord Secret's name and key, the exact missing-token sentence the
// owner pinned, the port the NetworkPolicies admit, and the reserved labels
// the kick-label check reads. The script itself needs a cluster, so what CI
// can hold is that it parses and that the names it hardcodes stay the ones
// the code sends.
func TestQuorumValidationScriptHoldsTheRunbookContract(t *testing.T) {
	script := readRunbookFile(t, validateScript)
	doc := readRunbookFile(t, validationDoc)

	// The script must parse: bash -n reads it without running anything.
	if bash, err := exec.LookPath("bash"); err == nil {
		if out, err := exec.Command(bash, "-n", validateScript).CombinedOutput(); err != nil {
			t.Errorf("quorum-pod-validate.sh does not parse: %v: %s", err, out)
		}
	} else {
		t.Log("bash not on PATH; skipped the script syntax check")
	}

	// The Discord Secret: same name in the script and the doc, and the exact
	// sentence for a missing Secret, which the script prints and the doc
	// quotes.
	if !strings.Contains(script, discordSecretName) {
		t.Errorf("the script does not name the Discord Secret %s", discordSecretName)
	}
	if !strings.Contains(doc, discordSecretName) {
		t.Errorf("the runbook doc does not name the Discord Secret %s", discordSecretName)
	}
	if !strings.Contains(script, discordSecretSentence) {
		t.Errorf("the script does not print the pinned missing-token sentence %q", discordSecretSentence)
	}
	if !strings.Contains(doc, discordSecretSentence) {
		t.Errorf("the runbook doc does not quote the missing-token sentence %q", discordSecretSentence)
	}
	if !strings.Contains(script, `secretKeyRef":{"name":"`+discordSecretName+`","key":"`+discordSecretKey+`"}`) {
		t.Errorf("the script does not wire the Secret %s key %s into the hive Deployment", discordSecretName, discordSecretKey)
	}

	// The port the script's NetworkPolicies admit must be the one the pod
	// runner dials (QuorumPodPort), or the runbook would block the very
	// traffic it validates.
	if !strings.Contains(script, fmt.Sprintf("port: %d", QuorumPodPort)) {
		t.Errorf("the script's NetworkPolicies do not admit port %d (QuorumPodPort)", QuorumPodPort)
	}

	// The default-deny must leave the test hive a route to the API server
	// (it creates the Quorum Job and its Secret and reads their pods through
	// it), or every row fails on any cluster whose CNI enforces
	// NetworkPolicy. The rule is derived from the kubernetes Endpoints
	// because a hosted control plane's API server is no pod a selector
	// could name.
	if !strings.Contains(script, "kubectl get endpoints kubernetes") {
		t.Error("the script's hive-egress policy has no API-server rule derived from the kubernetes Endpoints")
	}

	// The Discord step's join-request poll reads GET /api/meetings, whose
	// handler wraps the list in an envelope ({"meetings": ...}, see
	// handleMeetingsList in pkg/dashboard). A poll that iterates the
	// envelope itself errors under jq's 2>/dev/null and never finds the
	// request.
	if !strings.Contains(script, `.meetings[] | select(.state == "requested" and .platform == "discord")`) {
		t.Error("the Discord step's join-request poll does not select the meetings out of the list envelope")
	}

	// The reserved role label the script's policies, selectors and kick
	// manifests use must be the one the Quorum Job's pods carry.
	roleSelector := quorumRoleLabel + "=" + quorumRoleValue
	if !strings.Contains(script, roleSelector) {
		t.Errorf("the script does not select pods by %s", roleSelector)
	}

	// The kick-label check's Job must be admissible for the plain case:
	// automountServiceAccountToken false and hive's managed-by label, both
	// of which the admission policy requires, or the check would fail for a
	// reason that has nothing to do with the role label. The manifest is a
	// heredoc: skip past its <<EOF opener before cutting at the terminator,
	// or the slice ends before the manifest's first line.
	kick := script[strings.Index(script, "kick-role.yaml"):]
	if open := strings.Index(kick, "<<EOF"); open >= 0 {
		kick = kick[open+len("<<EOF"):]
	}
	if end := strings.Index(kick, "\nEOF"); end >= 0 {
		kick = kick[:end]
	}
	for _, want := range []string{
		"automountServiceAccountToken: false",
		managedByLabel + ": " + managedByValue,
		quorumRoleLabel + ": " + quorumRoleValue,
	} {
		if !strings.Contains(kick, want) {
			t.Errorf("the kick-label check's Job manifest lacks %q", want)
		}
	}

	// The script points the test hive at the stub Service; the doc must name
	// the script and the stub so an operator can find both.
	if !strings.Contains(script, "http://quorum-stub:8000/v1") {
		t.Error("the script's meetings model endpoint is not the stub Service")
	}
	if !strings.Contains(doc, "quorum-pod-validate.sh") || !strings.Contains(doc, "quorum-stub-model.mjs") {
		t.Error("the doc does not name the validation script and the stub model")
	}
}
