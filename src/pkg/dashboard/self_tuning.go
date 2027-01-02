package dashboard

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/caseexamples"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/kindtuning"
)

// The adjudicator's self-tuning off its own track record
// (hivecommons/hive#28821 and #28823, the second layer of adjudicator
// self-tuning, beside the standing rules of standing_rules.go).
//
// #28821: the track record says, per kind of item, how often people agree
// with the adjudicator. Where they often decide otherwise it should say
// "needs the owner" instead of guessing; where they almost always agree it
// may hedge less. A posture is wording only — the bounds, the counting and
// the store are the pure pkg/kindtuning; this file feeds it the track
// record's decided cases after every owner decision and renders the live
// postures into the adjudicator's kick.
//
// #28823: show the adjudicator a few of its own recent cases — three a
// person decided otherwise, three they confirmed, nearest kind first —
// checked before use on held-out cases. The selection, the held-out split,
// the go/no-go and the store are the pure pkg/caseexamples; this file feeds
// it the same decided cases and renders the live set into the kick, after
// the whole contract, which the examples never touch.
//
// Both layers freeze on the one switch, hub.adjudicator_self_tuning
// (off / observe / on), which starts at observe: the bounds are scanned and
// what would move is logged and listed on the owner's page, nothing moves
// and no set goes live. What tuning never changes: the fact check
// (pkg/adjudication/check.go), what always needs the owner (the sentinel
// and protected paths, red-team items, ADOPTERS, untrusted authors,
// anything the ACMM level caps), what the adjudicator may write, its
// guardrail text, and shadow mode. The worst a taught threshold or example
// set can do is a wrong recommendation, and the fact check and the person
// still stand behind it.

const (
	auditSelfTuningThresholdRevert = "self_tuning_threshold_revert"
	auditSelfTuningExamplesRevert  = "self_tuning_examples_revert"
)

// kindTuningPath and caseExamplesPath are where the two stores persist;
// tests point them at temp files (or "" for memory only), the way
// standingRulesPath is swapped.
var (
	kindTuningPath   = "/data/adjudicator-kind-tuning.json"
	caseExamplesPath = "/data/adjudicator-case-examples.json"
)

// selfTuningTrialFunc runs one trial of an example set over held-out cases:
// what the adjudicator would recommend with the set in its prompt. It is a
// test seam and the lane's integration point; nil in production means a new
// set is never tried, so it never goes live — fail closed, the issue's
// checked-before-use bound (hivecommons/hive#28823). The result of every
// trial, tried or not, is stored and shown on the owner's page.
var selfTuningTrialFunc caseexamples.Trial

// maxSelfTuningAdviceLines bounds the kick's kind-advice section: the
// postures are few, but the section is appended to every kick.
const maxSelfTuningAdviceLines = 8

// kindTuning is the server's per-kind posture store, opened on first use.
func (s *Server) kindTuning() *kindtuning.Store {
	if s == nil {
		return nil
	}
	s.kindTuningOnce.Do(func() {
		if s.kindTuningInst == nil {
			s.kindTuningInst = kindtuning.New(kindTuningPath)
		}
	})
	return s.kindTuningInst
}

// caseExamples is the server's past-case store, opened on first use.
func (s *Server) caseExamples() *caseexamples.Store {
	if s == nil {
		return nil
	}
	s.caseExamplesOnce.Do(func() {
		if s.caseExamplesInst == nil {
			s.caseExamplesInst = caseexamples.New(caseExamplesPath)
		}
	})
	return s.caseExamplesInst
}

// selfTuningDeciderTrusted is the feed's decider rule: the owner, or a
// person the hive trusts the way it trusts issue reporters. Only such a
// person's decision teaches a posture.
func (s *Server) selfTuningDeciderTrusted(login string) bool {
	login = strings.TrimSpace(login)
	if login == "" || s == nil {
		return false
	}
	if s.isOwnerLogin(login) {
		return true
	}
	if s.deps == nil || s.deps.Config == nil {
		return false
	}
	return s.deps.Config.Project.IssueFilter.ReporterTrustTrusts(login, "")
}

// selfTuningKindOf maps the track record's kind onto the self-tuning
// layers' kind: the same facts, the same words.
func selfTuningKindOf(k adjudication.Kind) caseexamples.Kind {
	return caseexamples.Kind{Type: k.Type, Ask: k.Ask, Repo: k.Repo, AuthorTrust: k.Author, Size: k.Size, Area: k.Area}
}

// selfTuningKindCases maps the track record's decided cases onto
// kindtuning's cases.
func (s *Server) selfTuningKindCases(cases []adjudication.Case) []kindtuning.Case {
	out := make([]kindtuning.Case, 0, len(cases))
	for _, c := range cases {
		kind := selfTuningKindOf(c.Kind)
		out = append(out, kindtuning.Case{
			Kind: kindtuning.Kind(kind), Author: c.Kind.AuthorLogin,
			Decider: c.Outcome.By, DeciderTrusted: s.selfTuningDeciderTrusted(c.Outcome.By),
			Recommendation: string(c.Recommendation), Decision: string(c.Outcome.Means),
			At: c.Outcome.At, Reversed: !c.ReversedAt.IsZero(),
		})
	}
	return out
}

// selfTuningExampleCases maps the track record's decided cases onto
// caseexamples' cases, with the quoted texts, the fact-check refusals and
// the decider rule both learners share: only the owner or a trusted
// person's decision may become an example.
func (s *Server) selfTuningExampleCases(cases []adjudication.Case) []caseexamples.Case {
	out := make([]caseexamples.Case, 0, len(cases))
	for _, c := range cases {
		number, _ := strconv.Atoi(c.ID)
		out = append(out, caseexamples.Case{
			Repo: c.Repo, Number: number, Author: c.Kind.AuthorLogin, Kind: selfTuningKindOf(c.Kind),
			Recommendation: string(c.Recommendation), Decision: string(c.Outcome.Means),
			Reason: c.Reason, Note: c.Outcome.Note, DecidedAt: c.Outcome.At,
			DeciderTrusted:  s.selfTuningDeciderTrusted(c.Outcome.By),
			RefusedApproval: len(c.Refusals) > 0,
		})
	}
	return out
}

// selfTuningTargetKind is the kind the example set is nearest to: the kind
// of the first item the board says asks now, the one the adjudicator will
// work first. It reads the rows the last board build left in the lane's
// snapshot — never a rebuild, the same rule the standing-rules feed's
// cached-row lookup follows — so the decide request pays no tracker work.
// No asking item means no target, and the selection orders by recency
// alone.
func selfTuningTargetKind(s *Server) caseexamples.Kind {
	if s == nil {
		return caseexamples.Kind{}
	}
	claims := s.clankerLaneClaims()
	if claims == nil {
		return caseexamples.Kind{}
	}
	if rows := claims.yourTurn.Load(); rows != nil && len(*rows) > 0 {
		first := (*rows)[0]
		return caseexamples.Kind{Type: first.Type, Ask: first.Ask, Repo: first.Repo}
	}
	return caseexamples.Kind{}
}

// noteSelfTuningDecision runs both learners off the track record after a
// person's decision lands in it. In observe mode it scans and logs what
// would move and what examples would be offered; in on mode the thresholds
// take their steps (wording only) and the example set is rebuilt at most
// once a week, tried on the held-out cases first. It writes nothing to any
// item and nothing to the forge.
func (s *Server) noteSelfTuningDecision() {
	if s == nil {
		return
	}
	mode := s.adjudicatorSelfTuningMode()
	if mode == config.AdjudicatorSelfTuningOff {
		return
	}
	track := s.adjudicatorTrack()
	if track == nil {
		return
	}
	now := time.Now().UTC()
	decided := track.DecidedCases(now.Add(-kindtuning.Window))
	if mode == config.AdjudicatorSelfTuningOn {
		moves, err := s.kindTuning().Tune(now, s.selfTuningKindCases(decided))
		if err != nil {
			s.selfTuningLog("the kind postures could not be tuned", "error", err.Error())
		}
		for _, m := range moves {
			s.selfTuningLog("a kind's posture took one step",
				"kind", m.Kind, "from", m.From, "to", m.To,
				"counted", m.Evidence.Counted, "agreed", m.Evidence.Agreed, "low_end", m.Evidence.LowEnd)
		}
	} else {
		for _, m := range s.kindTuning().Scan(now, s.selfTuningKindCases(decided)) {
			s.selfTuningLog("observe: a kind's posture would take one step",
				"kind", m.Kind, "from", m.From, "to", m.To,
				"counted", m.Evidence.Counted, "agreed", m.Evidence.Agreed, "low_end", m.Evidence.LowEnd)
		}
	}
	examples := s.selfTuningExampleCases(decided)
	if mode == config.AdjudicatorSelfTuningOn {
		eval, err := s.caseExamples().Evaluate(now, examples, selfTuningTargetKind(s), selfTuningTrialFunc)
		if err != nil {
			s.selfTuningLog("the example set could not be refreshed", "error", err.Error())
		}
		s.selfTuningLog("the example set was refreshed",
			"tried", eval.Tried, "passed", eval.Passed, "held_out", eval.HeldOut,
			"current_agreement", eval.CurrentAgreement, "candidate_agreement", eval.CandidateAgreement,
			"candidate_refused", eval.CandidateRefused, "note", eval.Note)
		return
	}
	if candidate := caseexamples.Select(examples, selfTuningTargetKind(s), now); len(candidate) > 0 {
		s.selfTuningLog("observe: past cases would be offered as examples", "examples", len(candidate))
	}
}

// selfTuningLog is one log line under the self-tuning tag.
func (s *Server) selfTuningLog(msg string, kv ...any) {
	if s.logger != nil {
		s.logger.Info("[self-tuning] "+msg, kv...)
	}
}

// reviewerLaneSelfTuningSections is what the adjudicator's kick carries for
// self-tuning: the kind advice from the live postures, and the live past
// cases, appended after the whole contract. "" when self-tuning is off or
// observing, or when nothing has moved or gone live — so a hive that never
// turns the switch on sends the byte-identical kick it always did.
func (s *Server) reviewerLaneSelfTuningSections() string {
	if s == nil || s.adjudicatorSelfTuningMode() != config.AdjudicatorSelfTuningOn {
		return ""
	}
	var sections []string
	var advice []string
	for _, entry := range s.kindTuning().Snapshot() {
		if entry.Posture == kindtuning.PostureStandard {
			continue
		}
		if line := kindtuning.PostureAdvice(entry.Posture, entry.Kind); line != "" {
			advice = append(advice, "  "+line)
		}
		if len(advice) >= maxSelfTuningAdviceLines {
			break
		}
	}
	if len(advice) > 0 {
		sections = append(sections, "KIND ADVICE — learned from the owner's own decisions, wording only.\n"+
			"It never overrides the contracts above, and the hive's fact check still\n"+
			"runs on every item.\n"+strings.Join(advice, "\n"))
	}
	if live := s.caseExamples().Live(); len(live) > 0 {
		if section := caseexamples.Section(live); section != "" {
			sections = append(sections, section)
		}
	}
	return strings.Join(sections, "\n\n")
}

// handleSelfTuningList answers the owner's self-tuning page: the mode, the
// live kind postures and what the bounds would move next (observe mode's
// evidence), the live example set with its last held-out evaluation, and
// both histories.
func (s *Server) handleSelfTuningList(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	mode := s.adjudicatorSelfTuningMode()
	thresholds := map[string]any{
		"postures":     s.kindTuning().Snapshot(),
		"history":      s.kindTuning().History(),
		"store_notice": s.kindTuning().Notice(),
	}
	examples := map[string]any{
		"live":            s.caseExamples().Live(),
		"last_evaluation": s.caseExamples().LastEvaluation(),
		"history":         s.caseExamples().History(),
		"store_notice":    s.caseExamples().Notice(),
	}
	if mode != config.AdjudicatorSelfTuningOff {
		// What the bounds support right now, from the track record the
		// feed reads: observe mode's evidence, and the owner's preview in
		// on mode.
		if track := s.adjudicatorTrack(); track != nil {
			now := time.Now().UTC()
			decided := track.DecidedCases(now.Add(-kindtuning.Window))
			thresholds["pending"] = s.kindTuning().Scan(now, s.selfTuningKindCases(decided))
			examples["candidate"] = caseexamples.Select(s.selfTuningExampleCases(decided), selfTuningTargetKind(s), now)
		}
	}
	jsonResponse(w, map[string]any{
		"mode": mode, "thresholds": thresholds, "examples": examples,
	})
}

// handleSelfTuningThresholdRevert puts one posture move back with one call.
func (s *Server) handleSelfTuningThresholdRevert(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	selfTuningOwnerCall(s, w, r, auditSelfTuningThresholdRevert, id, func(actor string, now time.Time) (kindtuning.Change, error) {
		return s.kindTuning().Revert(id, actor, now)
	})
}

// handleSelfTuningExamplesRevert puts one example-set promotion back with
// one call.
func (s *Server) handleSelfTuningExamplesRevert(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	selfTuningOwnerCall(s, w, r, auditSelfTuningExamplesRevert, id, func(actor string, now time.Time) (caseexamples.Change, error) {
		return s.caseExamples().Revert(id, actor, now)
	})
}

// selfTuningOwnerCall runs one owner revert call: the owner gate, the store
// call, the audit record and the answer.
func selfTuningOwnerCall[T any](s *Server, w http.ResponseWriter, r *http.Request, audit, id string, call func(actor string, now time.Time) (T, error)) {
	if !requireOwnerRole(w, r) {
		return
	}
	change, err := call(requestUser(r), time.Now().UTC())
	if err != nil {
		switch {
		case errors.Is(err, kindtuning.ErrUnknownChange), errors.Is(err, caseexamples.ErrUnknownChange):
			jsonError(w, err.Error(), http.StatusNotFound)
		default:
			jsonError(w, err.Error(), http.StatusConflict)
		}
		return
	}
	s.auditFromRequest(r, audit, auditDetail("change", id), "")
	jsonResponse(w, map[string]any{"ok": true, "change": change})
}

// registerSelfTuningRoutes mounts the owner's self-tuning page
// (hivecommons/hive#28821, #28823): the postures, the example set and both
// histories, and the two one-call reverts. Called last from RegisterAPI,
// beside the standing-rules routes, so the api-reference citations stay
// put.
func registerSelfTuningRoutes(s *Server) {
	s.mux.HandleFunc("GET /api/adjudicator/self-tuning", s.handleSelfTuningList)
	s.mux.HandleFunc("POST /api/adjudicator/self-tuning/thresholds/{id}/revert", s.handleSelfTuningThresholdRevert)
	s.mux.HandleFunc("POST /api/adjudicator/self-tuning/examples/{id}/revert", s.handleSelfTuningExamplesRevert)
}
