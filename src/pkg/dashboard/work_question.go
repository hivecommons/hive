package dashboard

import (
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// The work question: before the no-evidence rule (claims_evidence.go) takes a
// quiet task away, the hive asks the worker's relay what it is doing. The relay
// answers with facts. What GitHub confirms (a new commit, a test run that is
// still going) buys workAnswerProofExtra; a screen that is still changing buys
// workAnswerActiveExtra once. No answer, or an answer with nothing new, releases
// the claim as before. A relay without capWorkQuestionV1 is never asked.
const (
	// capWorkQuestionV1: the relay answers work_question with work_answer.
	capWorkQuestionV1     = "work_question_v1"
	workAnswerWait        = 5 * time.Minute
	workAnswerProofExtra  = 30 * time.Minute
	workAnswerActiveExtra = 15 * time.Minute
	workAnswerActiveIdle  = 10 * time.Minute
	// workQuestionLimit is how long a claim may stay with no public sign of
	// work, whatever the relay answers.
	workQuestionLimit = 3 * time.Hour
	workNoteMaxLen    = 300
	workNoteKeep      = 24 * time.Hour
	// workQuestionRESTCaller tags the reads that check an answer.
	workQuestionRESTCaller = "hive:claims_work_question"
)

// workAnswer is what a relay reports about its running task.
type workAnswer struct {
	// IdleS is how long ago the agent's screen last changed; nil is unknown.
	IdleS  *int   `json:"idle_s,omitempty"`
	Commit string `json:"commit,omitempty"`
	RunURL string `json:"run_url,omitempty"`
	// Note is the agent's own line on what is left. Untrusted text.
	Note string `json:"note,omitempty"`
}

// workQuestion is the state of one claim's questions.
type workQuestion struct {
	TaskID     string
	FirstAsked time.Time
	// Asked is zero when no question is open.
	Asked time.Time
	// Until is when the time an answer bought runs out.
	Until      time.Time
	Answer     *workAnswer
	SeenCommit string
	ActiveUsed bool
	Note       string
}

type workNote struct {
	Text string
	At   time.Time
}

// workQuestionState is the hub's memory of open questions, by workSignKey, and
// of the last note per issue, by claim key. A hub restart forgets both.
type workQuestionState struct {
	mu        sync.Mutex
	questions map[string]*workQuestion
	notes     map[string]workNote
	// send replaces the relay socket in tests.
	send func(*ContributorConnection, WSMessage) error
}

func relayAnswersWorkQuestion(c *ContributorConnection) bool {
	return c != nil && c.capabilities != nil && c.capabilities.DeclaresCapability(capWorkQuestionV1)
}

func (h *ContributeWSHub) keepForWorkAnswer(c claims.Claim, targets []evidencelessTarget, window time.Duration, now time.Time) bool {
	return false
}

func (s *wsSession) handleWorkAnswer(msg WSMessage) {}

func (h *ContributeWSHub) forgetWorkQuestion(c claims.Claim) {}

func (h *ContributeWSHub) keepWorkNote(c claims.Claim, now time.Time) {}

func (h *ContributeWSHub) pruneWorkQuestions(live []claims.Claim, now time.Time) {}

func (h *ContributeWSHub) workNotePromptSection(c *ContributorConnection, key string, now time.Time) string {
	return ""
}
