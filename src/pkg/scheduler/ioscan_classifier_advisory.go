package scheduler

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/ioscan"
)

const (
	// classifierVerdictTTL bounds how long a block/redact verdict for an
	// identical text is reused without a fresh model call.
	classifierVerdictTTL = time.Hour
	// classifierVerdictMax caps the verdict cache; at the cap it is reset.
	classifierVerdictMax = 512
	// classifierHashPrefixLen is the hex length of the snippet hash shown on
	// the advisory: enough to identify the input, never the text itself.
	classifierHashPrefixLen = 12
)

// ClassifierAdvisory is one classifier block/redact/warn finding. Key is
// stable for the same rule, action, source and input text, so a sink can
// fold a repeat onto the advisory it already holds instead of filing anew.
type ClassifierAdvisory struct {
	Title    string
	Detail   string
	Agent    string
	Key      string
	Action   string
	Rule     string
	Category string
	Score    float64
	// Source is the thread ("owner/repo#N") the text came from, when known.
	Source string
	// Author is the login that wrote the text, when known.
	Author string
	// Surface is where the text sat (issue body, comment, ...).
	Surface string
	// TextHash identifies the withheld text without carrying it.
	TextHash string
}

// ClassifierAdvisoryFunc records a classifier finding. When none is set the
// scheduler falls back to the plain AdvisoryFunc.
type ClassifierAdvisoryFunc func(ClassifierAdvisory)

// SetClassifierAdvisoryFunc attaches the deduping sink for classifier findings.
func (s *Scheduler) SetClassifierAdvisoryFunc(f ClassifierAdvisoryFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.classifierAdvisoryFunc = f
}

func (s *Scheduler) classifierAdvisorySink() ClassifierAdvisoryFunc {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.classifierAdvisoryFunc
}

func classifierTextHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// classifierAdvisoryKey is the dedupe key: rule + action + source + text hash.
func classifierAdvisoryKey(src ioscan.Source, action ioscan.ClassifierAction, textHash string) string {
	id := src.Thread
	if id == "" {
		id = src.Author + "|" + string(src.Surface)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{ioscan.SemanticClassifierRule, string(action), id, textHash}, "\x00")))
	return hex.EncodeToString(sum[:])
}

// classifierVerdictEntry is a remembered block/redact score for one text.
type classifierVerdictEntry struct {
	score ioscan.InjectionScore
	at    time.Time
}

type classifierVerdictCache struct {
	mu      sync.Mutex
	entries map[string]classifierVerdictEntry
}

func (c *classifierVerdictCache) get(textHash string, now time.Time) (ioscan.InjectionScore, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[textHash]
	if !ok || now.Sub(e.at) > classifierVerdictTTL {
		delete(c.entries, textHash)
		return ioscan.InjectionScore{}, false
	}
	return e.score, true
}

func (c *classifierVerdictCache) put(textHash string, score ioscan.InjectionScore, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= classifierVerdictMax {
		c.entries = make(map[string]classifierVerdictEntry)
	}
	c.entries[textHash] = classifierVerdictEntry{score: score, at: now}
}

// recordClassifierFinding files the advisory for a classifier action on text
// from src, through the deduping sink when one is wired.
func (s *Scheduler) recordClassifierFinding(src ioscan.Source, textHash string, score ioscan.InjectionScore, action ioscan.ClassifierAction) {
	sink := s.classifierAdvisorySink()
	if sink == nil {
		s.recordClassifierAdvisory(score, action)
		return
	}
	title := "Semantic prompt injection classifier " + string(action)
	if src.Thread != "" {
		title += " on " + src.Thread
	}
	hashShort := textHash
	if len(hashShort) > classifierHashPrefixLen {
		hashShort = hashShort[:classifierHashPrefixLen]
	}
	detail := fmt.Sprintf("rule=%s, score=%.2f, category=%s, action=%s, source=%s, author=%s, surface=%s, text_sha256=%s",
		ioscan.SemanticClassifierRule, score.Score, score.Category, action, src.Thread, src.Author, src.Surface, hashShort)
	if r := strings.TrimSpace(score.Rationale); r != "" {
		detail += ", rationale=" + r
	}
	sink(ClassifierAdvisory{
		Title:    title,
		Detail:   detail,
		Agent:    ioscanAuditUser,
		Key:      classifierAdvisoryKey(src, action, textHash),
		Action:   string(action),
		Rule:     ioscan.SemanticClassifierRule,
		Category: score.Category,
		Score:    score.Score,
		Source:   src.Thread,
		Author:   src.Author,
		Surface:  string(src.Surface),
		TextHash: hashShort,
	})
}
