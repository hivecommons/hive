// Package retro implements a deterministic post-completion retro lane.
package retro

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/findingidentity"
	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/timeline"
)

const (
	Actor = "retro"

	DefaultScanIntervalS         = 60 * 60
	DefaultMaxFixAttempts        = 3
	DefaultMaxKicks              = 5
	DefaultLongStallDays         = 7
	defaultLongStallHours        = DefaultLongStallDays * 24
	metadataAnalyzedAt           = "retro_analyzed_at"
	metadataFindingType          = "finding_type"
	metadataAdvisoryAgent        = "advisory_agent"
	metadataSeverity             = "severity"
	metadataDetail               = "detail"
	metadataSourceBead           = "retro_source_bead"
	metadataSourceActor          = "retro_source_actor"
	metadataSourcePR             = "retro_source_pr"
	metadataSourceIssue          = "retro_source_issue"
	metadataPattern              = "retro_pattern"
	metadataRecordWallClock      = "retro_wall_clock"
	metadataAutonomyScopeType    = "autonomy_scope_type"
	metadataAutonomyScopeValue   = "autonomy_scope_value"
	metadataAutonomyLevel        = "autonomy_level"
	metadataAutonomyDirection    = "autonomy_direction"
	metadataAutonomyRun          = "autonomy_run"
	metadataAutonomyActor        = "autonomy_actor"
	metadataAutonomyRepo         = "autonomy_repo"
	metadataAutonomyChangeClass  = "autonomy_change_class"
	metadataAnalysisRootCause    = "retro_analysis_root_cause"
	metadataAnalysisImprovement  = "retro_analysis_improvement"
	metadataLessonSlug           = "retro_lesson_slug"
	PatternExcessiveFixAttempts  = "excessive_fix_attempts"
	PatternExcessiveKicks        = "excessive_kicks"
	PatternLongStall             = "long_stall"
	PatternDriftPause            = "drift_pause"
	PatternPlanAcceptedFirstPass = "plan_accepted_first_pass"
	PatternPRMergedNoRework      = "pr_merged_no_rework"
	PatternPRReworkedAfterReview = "pr_reworked_after_review"
	PatternRunRolledBack         = "run_rolled_back"
)

type Config struct {
	Enabled             bool
	ScanIntervalS       int
	MaxFixAttempts      int
	MaxKicks            int
	LongStallDays       int
	RecentClosedWindowS int
	AnalysisModel       string
	AnalysisEndpoint    string
	AnalysisAPIKey      string
	// LessonConfidenceStep and LessonConfidenceCap tune how far a recorded
	// repeat raises a retro lesson's stored confidence; zero uses the
	// knowledge package defaults.
	LessonConfidenceStep float64
	LessonConfidenceCap  float64
}

type Thresholds struct {
	MaxFixAttempts int
	MaxKicks       int
	LongStall      time.Duration
}

type RetroRecord struct {
	BeadID                      string
	Title                       string
	Type                        beads.BeadType
	Status                      beads.Status
	Actor                       string
	ExternalRef                 string
	IssueRef                    string
	PRRef                       string
	PRState                     string
	KicksReceived               int
	CIFailureCount              int
	FixAttempts                 int
	AdvisorArm                  string
	AdvisorDecisions            int
	AdvisorDelivered            int
	AdvisorHeldOut              int
	AdvisorRateLimited          int
	DriftPauses                 int
	PlanRevisionsBeforeApproval int
	PRReworkCommitsAfterReview  int
	RollbackEvents              int
	PlanRevisionsObserved       bool
	PRReworkObserved            bool
	RollbackEventsObserved      bool
	ScopeUser                   string
	ScopeRepo                   string
	ScopeChangeClass            string
	AutonomyLevel               string
	ClaimedAt                   time.Time
	ClosedAt                    time.Time
	ClaimToClose                time.Duration
}

type Finding struct {
	Pattern       string
	Title         string
	Detail        string
	Severity      string
	Files         []string
	SubjectDigest string
	Predicate     string
	Location      string
	Fields        map[string]string
}

type AttemptReader interface {
	Attempts(repo string, number int) int
}

// AdvisorDecision is one knowledge-advisor ranking decision, reduced to the
// counters the arm comparison needs: the decorator's mode (shadow|rank) and
// outcome (delivered|held-out|...). It carries no reason or pane text.
type AdvisorDecision struct {
	Kick    string
	Mode    string
	Outcome string
}

// AdvisorDecisionReader returns the advisor decisions made for the kicks of an
// issue, keyed by the same issue ref RetroRecord.IssueRef carries.
type AdvisorDecisionReader interface {
	AdvisorDecisions(issueRef string) []AdvisorDecision
}

const (
	AdvisorArmNone    = "none"
	AdvisorArmShadow  = "shadow"
	AdvisorArmDeliver = "deliver"
	AdvisorArmHoldout = "holdout"
	AdvisorArmMixed   = "mixed"
)

type KnowledgeSink interface {
	IngestRetroLesson(ctx context.Context, lesson knowledge.RetroLesson) (slug string, created bool, err error)
}

type Lane struct {
	stores        map[string]*beads.Store
	advisoryStore *beads.Store
	timeline      *timeline.Store
	attempts      AttemptReader
	advisor       AdvisorDecisionReader
	attribution   *AdvisorAttribution
	analyzer      *Analyzer
	knowledge     KnowledgeSink
	logger        *slog.Logger
	interval      time.Duration
	thresholds    Thresholds
	lastRun       time.Time
	recentWindow  time.Duration
	autonomy      *AutonomyPolicyEngine
	lessonStep    float64
	lessonCap     float64
}

func NewLane(stores map[string]*beads.Store, advisoryStore *beads.Store, tl *timeline.Store, attempts AttemptReader, cfg Config, logger *slog.Logger) *Lane {
	intervalS := cfg.ScanIntervalS
	if intervalS <= 0 {
		intervalS = DefaultScanIntervalS
	}
	if logger == nil {
		logger = slog.Default()
	}
	analyzer, err := NewAnalyzer(cfg.AnalysisEndpoint, cfg.AnalysisAPIKey, cfg.AnalysisModel)
	if err != nil {
		logger.Warn("retro: LLM analysis disabled", "error", err)
	}
	return &Lane{
		stores:        stores,
		advisoryStore: advisoryStore,
		timeline:      tl,
		attempts:      attempts,
		analyzer:      analyzer,
		logger:        logger,
		interval:      time.Duration(intervalS) * time.Second,
		thresholds:    thresholdsFromConfig(cfg),
		recentWindow:  time.Duration(cfg.RecentClosedWindowS) * time.Second,
		lessonStep:    cfg.LessonConfidenceStep,
		lessonCap:     cfg.LessonConfidenceCap,
		attribution:   NewAdvisorAttribution(stores, advisoryStore, tl, attempts, logger),
	}
}

func (l *Lane) SetAnalyzer(analyzer *Analyzer) {
	l.analyzer = analyzer
}

func (l *Lane) SetKnowledgeSink(sink KnowledgeSink) {
	l.knowledge = sink
}

func (l *Lane) SetAdvisorDecisions(reader AdvisorDecisionReader) {
	l.advisor = reader
	l.attribution.SetAdvisorDecisions(reader)
}

func (l *Lane) SetAutonomyPolicy(engine *AutonomyPolicyEngine) {
	l.autonomy = engine
}

func (l *Lane) Due(now time.Time) bool {
	return l.lastRun.IsZero() || now.Sub(l.lastRun) >= l.interval
}

func (l *Lane) Run(ctx context.Context) int {
	l.lastRun = time.Now()
	if l.advisoryStore == nil {
		return 0
	}
	created := 0
	for storeName, store := range l.stores {
		if ctx.Err() != nil {
			return created
		}
		if store == nil || store == l.advisoryStore {
			continue
		}
		for _, b := range store.AllClosed() {
			if ctx.Err() != nil {
				return created
			}
			if !l.eligible(b, l.lastRun) {
				continue
			}
			record := Reconstruct(b, l.timeline, l.attempts)
			if !record.HasAssociatedClosedPR() {
				continue
			}
			ApplyAdvisorDecisions(&record, l.advisor)
			findings := Detect(record, l.thresholds)
			analysis := l.analyze(ctx, record, findings)
			l.ingestLesson(ctx, record, analysis)
			for _, f := range findings {
				if l.createAdvisory(record, f, analysis) {
					created++
				}
			}
			if err := store.SetMetadata(b.ID, metadataAnalyzedAt, l.lastRun.UTC().Format(time.RFC3339)); err != nil {
				l.logger.Warn("retro: failed to mark bead analyzed", "store", storeName, "bead", b.ID, "error", err)
			}
		}
	}
	if l.autonomy != nil {
		l.autonomy.Evaluate()
	}
	return created
}

func (l *Lane) eligible(b *beads.Bead, now time.Time) bool {
	if b == nil || b.Type == beads.TypeAdvisory {
		return false
	}
	if b.Status != beads.StatusClosed && b.Status != beads.StatusDone {
		return false
	}
	if b.Metadata != nil {
		if _, ok := b.Metadata[metadataAnalyzedAt]; ok {
			return false
		}
	}
	if l.recentWindow > 0 {
		completed := completedAt(b)
		if !completed.IsZero() && now.Sub(completed) > l.recentWindow {
			return false
		}
	}
	return true
}

func completedAt(b *beads.Bead) time.Time {
	if b == nil {
		return time.Time{}
	}
	if b.ClosedAt != nil {
		return b.ClosedAt.Time
	}
	if t := parseTime(metaString(b, "closed_at")); !t.IsZero() {
		return t
	}
	if b.Status == beads.StatusDone || b.Status == beads.StatusClosed {
		return b.UpdatedAt.Time
	}
	return time.Time{}
}

func (l *Lane) analyze(ctx context.Context, r RetroRecord, findings []Finding) *Analysis {
	if len(findings) == 0 || l.analyzer == nil {
		return nil
	}
	analysis, err := l.analyzer.Analyze(ctx, r, findings)
	if err != nil {
		l.logger.Warn("retro: LLM analysis skipped", "source_bead", r.BeadID, "error", err)
		return nil
	}
	return &analysis
}

func (l *Lane) ingestLesson(ctx context.Context, r RetroRecord, analysis *Analysis) {
	if analysis == nil || !analysis.Generalizable || l.knowledge == nil {
		return
	}
	slug, created, err := l.knowledge.IngestRetroLesson(ctx, knowledge.RetroLesson{
		Lesson:         analysis.GeneralizableLesson,
		SourceBead:     r.BeadID,
		SourcePR:       r.PRRef,
		SourceDate:     r.ClosedAt,
		ConfidenceStep: l.lessonStep,
		ConfidenceCap:  l.lessonCap,
	})
	if err != nil {
		l.logger.Warn("retro: lesson ingestion skipped", "source_bead", r.BeadID, "error", err)
		return
	}
	if created {
		l.logger.Info("retro: lesson ingested", "source_bead", r.BeadID, "slug", slug)
	}
}

func (l *Lane) createAdvisory(r RetroRecord, f Finding, analysis *Analysis) bool {
	findingKey := retroFindingKey(f)
	if !isAutonomyPolicyPattern(f.Pattern) && l.openDuplicateFinding(f) {
		return false
	}
	b, err := l.advisoryStore.Create(f.Title, beads.TypeAdvisory, severityToPriority(f.Severity), Actor, r.PRRef)
	if err != nil {
		l.logger.Warn("retro: failed to create advisory bead", "pattern", f.Pattern, "source_bead", r.BeadID, "error", err)
		return false
	}
	meta := map[string]string{
		metadataSeverity:        f.Severity,
		metadataFindingType:     "retro",
		metadataAdvisoryAgent:   Actor,
		metadataDetail:          f.Detail,
		metadataSourceBead:      r.BeadID,
		metadataSourceActor:     r.Actor,
		metadataSourcePR:        r.PRRef,
		metadataSourceIssue:     r.IssueRef,
		metadataPattern:         f.Pattern,
		metadataRecordWallClock: r.ClaimToClose.String(),
	}
	for k, v := range f.Fields {
		meta[k] = v
	}
	if findingKey != "" {
		meta[findingidentity.MetaKey] = findingKey
	}
	if f.SubjectDigest != "" {
		meta[findingidentity.MetaSubjectDigest] = f.SubjectDigest
	}
	if f.Predicate != "" {
		meta[findingidentity.MetaPredicate] = f.Predicate
	}
	if f.Location != "" {
		meta[findingidentity.MetaLocation] = f.Location
	}
	if len(f.Files) > 0 {
		meta["file_set"] = strings.Join(normalizeDuplicateFiles(f.Files), ",")
	}
	if analysis != nil {
		meta[metadataAnalysisRootCause] = analysis.RootCauseHypothesis
		meta[metadataAnalysisImprovement] = analysis.ProcessImprovement
	}
	for k, v := range meta {
		if v != "" {
			_ = l.advisoryStore.SetMetadata(b.ID, k, v)
		}
	}
	if analysis != nil {
		_ = l.advisoryStore.Update(b.ID, func(bd *beads.Bead) {
			bd.Notes = advisoryNotes(f, analysis)
		})
	}
	return true
}

func advisoryNotes(f Finding, analysis *Analysis) string {
	var b strings.Builder
	b.WriteString(f.Detail)
	if analysis == nil {
		return b.String()
	}
	b.WriteString("\n\nModel-generated retro analysis:\n")
	b.WriteString("- Root-cause hypothesis: ")
	b.WriteString(analysis.RootCauseHypothesis)
	b.WriteString("\n- Actionable process improvement: ")
	b.WriteString(analysis.ProcessImprovement)
	return b.String()
}

func (l *Lane) openDuplicate(title string, files ...[]string) bool {
	return l.openDuplicateWithKey(title, "", files...)
}

func (l *Lane) openDuplicateFinding(f Finding) bool {
	return l.openDuplicateWithKey(f.Title, retroFindingKey(f), f.Files)
}

func (l *Lane) openDuplicateWithKey(title, findingKey string, files ...[]string) bool {
	wantFiles := []string(nil)
	if len(files) > 0 {
		wantFiles = normalizeDuplicateFiles(files[0])
	}
	wantTitle := normalizeDuplicateTitle(title)
	findingKey = strings.TrimSpace(findingKey)
	for _, b := range l.advisoryStore.List(beads.ListFilter{}) {
		if b.Type != beads.TypeAdvisory || b.Status == beads.StatusClosed || b.Status == beads.StatusDone {
			continue
		}
		if findingKey != "" {
			existingKey := existingFindingKey(b)
			if existingKey == findingKey {
				return true
			}
			if existingKey != "" {
				continue
			}
		}
		if len(wantFiles) == 0 {
			if b.Title == title {
				return true
			}
			continue
		}
		if normalizeDuplicateTitle(b.Title) == wantTitle && sameDuplicateFiles(wantFiles, splitDuplicateFiles(metaString(b, "file_set"))) {
			return true
		}
	}
	return false
}

func retroFindingKey(f Finding) string {
	if key := findingidentity.KeyFromFields(f.Fields); key != "" {
		return key
	}
	return findingidentity.Key(findingidentity.Record{
		SubjectDigest: f.SubjectDigest,
		Predicate:     f.Predicate,
		Location:      f.Location,
	})
}

func existingFindingKey(b *beads.Bead) string {
	if b == nil {
		return ""
	}
	if key := strings.TrimSpace(metaString(b, findingidentity.MetaKey)); key != "" {
		return key
	}
	return findingidentity.KeyFromFields(map[string]string{
		findingidentity.MetaSubjectDigest: metaString(b, findingidentity.MetaSubjectDigest),
		findingidentity.MetaPredicate:     metaString(b, findingidentity.MetaPredicate),
		findingidentity.MetaLocation:      metaString(b, findingidentity.MetaLocation),
		"audit_subject_digest":            metaString(b, "audit_subject_digest"),
		"audit_predicate":                 metaString(b, "audit_predicate"),
		"audit_content_hash":              metaString(b, "audit_content_hash"),
		"content_hash":                    metaString(b, "content_hash"),
		"path":                            metaString(b, "path"),
		"file":                            metaString(b, "file"),
		"normalized_location":             metaString(b, "normalized_location"),
	})
}

func normalizeDuplicateTitle(title string) string {
	return strings.Join(strings.Fields(strings.ToLower(title)), " ")
}

func normalizeDuplicateFiles(files []string) []string {
	out := append([]string(nil), files...)
	sort.Strings(out)
	return out
}

func splitDuplicateFiles(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return normalizeDuplicateFiles(strings.Split(raw, ","))
}

func sameDuplicateFiles(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func Reconstruct(b *beads.Bead, tl *timeline.Store, attempts AttemptReader) RetroRecord {
	if b == nil {
		return RetroRecord{}
	}
	r := RetroRecord{
		BeadID:      b.ID,
		Title:       b.Title,
		Type:        b.Type,
		Status:      b.Status,
		Actor:       b.Actor,
		ExternalRef: b.ExternalRef,
		IssueRef:    firstNonEmpty(metaString(b, "issue_ref"), canonicalIssueRef(b.ExternalRef)),
		PRRef:       firstNonEmpty(metaString(b, "pr_ref"), metaString(b, "pull_request"), metaString(b, "github_pr")),
		PRState:     strings.ToLower(firstNonEmpty(metaString(b, "pr_state"), metaString(b, "pull_request_state"))),
		ClaimedAt:   parseTime(firstNonEmpty(metaString(b, "claimed_at"), metaString(b, "claim_at"), metaString(b, "started_at"))),
		ClosedAt:    closedAt(b),
	}
	if r.IssueRef == "" {
		r.IssueRef = canonicalIssueRef(r.PRRef)
	}
	applyNumericMetadata(b, &r)
	applyTimeline(tl, &r)
	applyPRMetadata(b, &r)
	if attempts != nil {
		if repo, number, ok := splitPRRef(r.PRRef); ok {
			if n := attempts.Attempts(repo, number); n > r.FixAttempts {
				r.FixAttempts = n
			}
		}
	}
	if r.CIFailureCount < r.FixAttempts {
		r.CIFailureCount = r.FixAttempts
	}
	applyAutonomyScopeMetadata(b, &r)
	if r.ClaimedAt.IsZero() {
		r.ClaimedAt = b.CreatedAt.Time
	}
	if !r.ClaimedAt.IsZero() && !r.ClosedAt.IsZero() && r.ClosedAt.After(r.ClaimedAt) {
		r.ClaimToClose = r.ClosedAt.Sub(r.ClaimedAt)
	}
	return r
}

// AdvisorOutcomeRateLimited is the decision outcome recorded when the model
// endpoint answered 429 (hivecommons/hive#18151). The agent received nothing
// and no budget was spent, so it is counted but assigns no arm: it is neither
// a delivery nor a holdout.
const AdvisorOutcomeRateLimited = "rate-limited"

// ApplyAdvisorDecisions fills the advisor arm counters from the decisions
// recorded for the record's issue. Holdout kicks are held-out, shadow-mode
// kicks are the shadow arm, every other rank-mode decision is the deliver arm
// except rate-limited ones, which are counted and excluded; kicks in more than
// one arm make the bead mixed.
func ApplyAdvisorDecisions(r *RetroRecord, reader AdvisorDecisionReader) {
	applyAdvisorDecisionRefs(r, reader, "", r.IssueRef, r.PRRef)
}

// applyAdvisorDecisionRefs is ApplyAdvisorDecisions over an explicit set of
// the bead's refs: its issue and its PR, since a kick may prime either.
func applyAdvisorDecisionRefs(r *RetroRecord, reader AdvisorDecisionReader, agent string, refs ...string) {
	r.AdvisorArm = AdvisorArmNone
	r.AdvisorDecisions, r.AdvisorDelivered, r.AdvisorHeldOut, r.AdvisorRateLimited = 0, 0, 0, 0
	arms := map[string]bool{}
	for _, d := range advisorDecisionsFor(reader, agent, refs) {
		r.AdvisorDecisions++
		switch d.Outcome {
		case AdvisorOutcomeRateLimited:
			r.AdvisorRateLimited++
		case "held-out":
			r.AdvisorHeldOut++
			arms[AdvisorArmHoldout] = true
		case "delivered", "fallback-matcher":
			r.AdvisorDelivered++
			arms[armOfMode(d.Mode)] = true
		default:
			arms[armOfMode(d.Mode)] = true
		}
	}
	switch len(arms) {
	case 0:
	case 1:
		for arm := range arms {
			r.AdvisorArm = arm
		}
	default:
		r.AdvisorArm = AdvisorArmMixed
	}
}

func armOfMode(mode string) string {
	if mode == "shadow" {
		return AdvisorArmShadow
	}
	return AdvisorArmDeliver
}

// ArmSummary is the per-arm outcome comparison: bead count and the mean of the
// counters the retro lane already reconstructs.
type ArmSummary struct {
	Arm                string
	Beads              int
	MeanFixAttempts    float64
	MeanCIFailureCount float64
	MeanKicksReceived  float64
	// MeanClaimToCloseHours is the mean claim-to-close duration in hours over
	// the arm's beads that carry one (ClaimToCloseSamples of Beads). Unlike
	// the fix-attempt and kick counters, which need PR metadata or a timeline
	// journey, every closed bead carries it, so it stays comparable when the
	// other means read zero (hivecommons/hive#28619).
	MeanClaimToCloseHours float64
	ClaimToCloseSamples   int
}

// SummarizeArms groups records by advisor arm and averages their counters. It
// makes no model call. Arms are ordered none, shadow, deliver, holdout, mixed.
func SummarizeArms(records []RetroRecord) []ArmSummary {
	type acc struct {
		n, fix, ci, kicks, durN int
		dur                     time.Duration
	}
	byArm := map[string]*acc{}
	for _, r := range records {
		arm := firstNonEmpty(r.AdvisorArm, AdvisorArmNone)
		a := byArm[arm]
		if a == nil {
			a = &acc{}
			byArm[arm] = a
		}
		a.n++
		a.fix += r.FixAttempts
		a.ci += r.CIFailureCount
		a.kicks += r.KicksReceived
		if r.ClaimToClose > 0 {
			a.durN++
			a.dur += r.ClaimToClose
		}
	}
	var out []ArmSummary
	for _, arm := range []string{AdvisorArmNone, AdvisorArmShadow, AdvisorArmDeliver, AdvisorArmHoldout, AdvisorArmMixed} {
		a := byArm[arm]
		if a == nil {
			continue
		}
		n := float64(a.n)
		row := ArmSummary{Arm: arm, Beads: a.n, MeanFixAttempts: float64(a.fix) / n, MeanCIFailureCount: float64(a.ci) / n, MeanKicksReceived: float64(a.kicks) / n, ClaimToCloseSamples: a.durN}
		if a.durN > 0 {
			row.MeanClaimToCloseHours = a.dur.Hours() / float64(a.durN)
		}
		out = append(out, row)
	}
	return out
}

// AdvisorArmSummary reports the per-arm comparison over every closed work
// bead, with zero model calls.
func (l *Lane) AdvisorArmSummary() []ArmSummary {
	return l.AdvisorArmReport().Arms
}

// AdvisorArmReport is AdvisorArmSummary plus the coverage counters.
func (l *Lane) AdvisorArmReport() AdvisorArmReport {
	return l.attribution.Report()
}

func (r RetroRecord) HasAssociatedClosedPR() bool {
	if r.PRRef == "" {
		return false
	}
	state := strings.ToLower(r.PRState)
	return state == "merged" || state == "closed" || state == "close" || state == "done"
}

func Detect(r RetroRecord, t Thresholds) []Finding {
	t = thresholdsWithDefaults(t)
	var findings []Finding
	if r.FixAttempts >= t.MaxFixAttempts {
		findings = append(findings, Finding{Pattern: PatternExcessiveFixAttempts, Severity: "medium", Title: fmt.Sprintf("Retro: %s needed %d fix attempts", r.BeadID, r.FixAttempts), Detail: fmt.Sprintf("PR %s required %d failed CI/fix attempt(s), meeting the threshold of %d.", r.PRRef, r.FixAttempts, t.MaxFixAttempts)})
	}
	if r.KicksReceived >= t.MaxKicks {
		findings = append(findings, Finding{Pattern: PatternExcessiveKicks, Severity: "low", Title: fmt.Sprintf("Retro: %s needed %d kicks before completion", r.BeadID, r.KicksReceived), Detail: fmt.Sprintf("Bead %s received %d kicks before completion, meeting the threshold of %d.", r.BeadID, r.KicksReceived, t.MaxKicks)})
	}
	if r.ClaimToClose > t.LongStall {
		findings = append(findings, Finding{Pattern: PatternLongStall, Severity: "medium", Title: fmt.Sprintf("Retro: %s stalled for %s", r.BeadID, roundDuration(r.ClaimToClose)), Detail: fmt.Sprintf("Bead %s took %s from claim to close, exceeding %s.", r.BeadID, roundDuration(r.ClaimToClose), roundDuration(t.LongStall))})
	}
	if r.DriftPauses > 0 {
		findings = append(findings, Finding{Pattern: PatternDriftPause, Severity: "medium", Title: fmt.Sprintf("Retro: %s had trajectory drift pause", r.BeadID), Detail: fmt.Sprintf("Trajectory review paused or flagged drift %d time(s) during PR %s.", r.DriftPauses, r.PRRef)})
	}
	if r.PlanRevisionsObserved && r.PlanRevisionsBeforeApproval == 0 {
		scopeType, scopeValue := autonomyScope(r)
		level := autonomyLevel(r, "next ACMM level")
		findings = append(findings, Finding{
			Pattern:  PatternPlanAcceptedFirstPass,
			Severity: "low",
			Title:    fmt.Sprintf("autonomy signal: %s qualifies for %s (first-pass plan)", scopeValue, level),
			Detail:   fmt.Sprintf("Plan for %s was accepted on the first pass with no revisions before approval.", r.BeadID),
			Fields:   autonomyFields(r, scopeType, scopeValue, level, "qualifies"),
		})
	}
	if r.PRReworkObserved && strings.ToLower(r.PRState) == "merged" && r.PRReworkCommitsAfterReview == 0 {
		scopeType, scopeValue := autonomyScope(r)
		level := autonomyLevel(r, "next ACMM level")
		findings = append(findings, Finding{
			Pattern:  PatternPRMergedNoRework,
			Severity: "low",
			Title:    fmt.Sprintf("autonomy signal: %s qualifies for %s (no-rework PR)", scopeValue, level),
			Detail:   fmt.Sprintf("PR %s merged without review-driven rework commits.", r.PRRef),
			Fields:   autonomyFields(r, scopeType, scopeValue, level, "qualifies"),
		})
	}
	if r.PRReworkObserved && r.PRReworkCommitsAfterReview > 0 {
		scopeType, scopeValue := autonomyScope(r)
		level := autonomyLevel(r, "current ACMM level")
		findings = append(findings, Finding{
			Pattern:  PatternPRReworkedAfterReview,
			Severity: "medium",
			Title:    fmt.Sprintf("autonomy signal: %s should lose %s (review rework)", scopeValue, level),
			Detail:   fmt.Sprintf("PR %s required %d review-driven rework commit(s).", r.PRRef, r.PRReworkCommitsAfterReview),
			Fields:   autonomyFields(r, scopeType, scopeValue, level, "should lose"),
		})
	}
	if r.RollbackEvents > 0 {
		scopeType, scopeValue := autonomyScope(r)
		level := autonomyLevel(r, "current ACMM level")
		findings = append(findings, Finding{
			Pattern:  PatternRunRolledBack,
			Severity: "medium",
			Title:    fmt.Sprintf("autonomy signal: %s should lose %s (rollback)", scopeValue, level),
			Detail:   fmt.Sprintf("Run %s recorded %d rollback event(s).", r.BeadID, r.RollbackEvents),
			Fields:   autonomyFields(r, scopeType, scopeValue, level, "should lose"),
		})
	}
	return findings
}

func thresholdsFromConfig(c Config) Thresholds {
	longStallDays := c.LongStallDays
	if longStallDays <= 0 {
		longStallDays = DefaultLongStallDays
	}
	return thresholdsWithDefaults(Thresholds{MaxFixAttempts: c.MaxFixAttempts, MaxKicks: c.MaxKicks, LongStall: time.Duration(longStallDays) * 24 * time.Hour})
}

func thresholdsWithDefaults(t Thresholds) Thresholds {
	if t.MaxFixAttempts <= 0 {
		t.MaxFixAttempts = DefaultMaxFixAttempts
	}
	if t.MaxKicks <= 0 {
		t.MaxKicks = DefaultMaxKicks
	}
	if t.LongStall <= 0 {
		t.LongStall = defaultLongStallHours * time.Hour
	}
	return t
}

func applyNumericMetadata(b *beads.Bead, r *RetroRecord) {
	r.KicksReceived = maxInt(r.KicksReceived, metaInt(b, "kicks_received"), metaInt(b, "kick_count"), metaInt(b, "kicks"))
	r.CIFailureCount = maxInt(r.CIFailureCount, metaInt(b, "ci_failure_count"), metaInt(b, "ci_failures"), metaInt(b, "failing_checks"))
	r.FixAttempts = maxInt(r.FixAttempts, metaInt(b, "fix_attempts"), metaInt(b, "failed_fix_attempts"))
	r.DriftPauses = maxInt(r.DriftPauses, metaInt(b, "drift_pauses"), metaInt(b, "trajectory_pauses"), metaInt(b, "trajectory_drift_pauses"))
	if n, ok := firstMetaInt(b, "plan_revisions_before_approval", "plan_revisions", "approval_revisions"); ok {
		r.PlanRevisionsBeforeApproval = n
		r.PlanRevisionsObserved = true
	}
	if n, ok := firstMetaInt(b, "pr_rework_commits_after_review", "pr_rework_commits", "rework_commits_after_review"); ok {
		r.PRReworkCommitsAfterReview = n
		r.PRReworkObserved = true
	}
	if n, ok := firstMetaInt(b, "rollback_events", "rollbacks", "rollback_count"); ok {
		r.RollbackEvents = n
		r.RollbackEventsObserved = true
	}
}

func applyAutonomyScopeMetadata(b *beads.Bead, r *RetroRecord) {
	r.ScopeUser = firstNonEmpty(r.ScopeUser, metaString(b, "scope_user"), metaString(b, "user"), metaString(b, "owner"))
	r.ScopeRepo = firstNonEmpty(r.ScopeRepo, metaString(b, "scope_repo"), metaString(b, "repo"), repoPart(r.PRRef), repoPart(r.IssueRef))
	r.ScopeChangeClass = firstNonEmpty(r.ScopeChangeClass, metaString(b, "scope_change_class"), metaString(b, "change_class"), metaString(b, "risk_tier"), metaString(b, "tier"))
	r.AutonomyLevel = firstNonEmpty(r.AutonomyLevel, metaString(b, "autonomy_level"), metaString(b, "target_level"), metaString(b, "acmm_level"))
}

func applyPRMetadata(b *beads.Bead, r *RetroRecord) {
	if r.PRRef == "" {
		repo := firstNonEmpty(metaString(b, "pr_repo"), repoPart(r.IssueRef))
		if n := metaInt(b, "pr_number"); repo != "" && n > 0 {
			r.PRRef = fmt.Sprintf("%s#%d", repo, n)
		}
	}
	if r.PRState == "" {
		if metaBool(b, "pr_merged") || metaString(b, "merged_at") != "" {
			r.PRState = "merged"
		} else if metaString(b, "pr_closed_at") != "" || metaString(b, "closed_pr_at") != "" {
			r.PRState = "closed"
		}
	}
}

// applyTimeline folds the item's lifecycle journey into the record. The
// timeline store dedupes events by (ref, kind) — one Stage per kind with a
// Count — so cardinality (kicks received, drift pauses) comes from
// Stage.Count, not from iterating raw events (#5656).
func applyTimeline(tl *timeline.Store, r *RetroRecord) {
	if tl == nil || r.IssueRef == "" {
		return
	}
	j, ok := tl.Journey(r.IssueRef)
	if !ok {
		return
	}
	if st := j.Stages[timeline.KindKicked]; st != nil {
		r.KicksReceived += st.Count
		if r.ClaimedAt.IsZero() {
			r.ClaimedAt = time.UnixMilli(st.FirstAt)
		}
	}
	for _, kind := range []timeline.Kind{timeline.KindPROpened, timeline.KindMerged} {
		st := j.Stages[kind]
		if st == nil {
			continue
		}
		if r.PRRef == "" {
			r.PRRef = firstNonEmpty(stageAttr(st, "pr_ref"), stageAttr(st, "pr"), prRefFromAttrs(st.Attrs, r.IssueRef))
		}
		if kind == timeline.KindMerged {
			r.PRState = "merged"
		}
	}
	// Attr-carried state and drift pauses can ride on any stage; scan them in
	// LastAt order so the most recent stage's pr_state wins deterministically.
	for _, kind := range stagesByLastAt(j) {
		st := j.Stages[kind]
		if isDriftPauseStage(kind, st) {
			r.DriftPauses += st.Count
		}
		applyAutonomyStageAttrs(st, r)
		if state := strings.ToLower(firstNonEmpty(stageAttr(st, "pr_state"), stageAttr(st, "state"))); state == "closed" || state == "merged" {
			r.PRState = state
		}
	}
}

func applyAutonomyStageAttrs(st *timeline.Stage, r *RetroRecord) {
	if st == nil {
		return
	}
	if n, ok := firstAttrInt(st, "plan_revisions_before_approval", "plan_revisions", "approval_revisions"); ok {
		r.PlanRevisionsBeforeApproval = n
		r.PlanRevisionsObserved = true
	}
	if n, ok := firstAttrInt(st, "pr_rework_commits_after_review", "pr_rework_commits", "rework_commits_after_review"); ok {
		r.PRReworkCommitsAfterReview = n
		r.PRReworkObserved = true
	}
	if n, ok := firstAttrInt(st, "rollback_events", "rollbacks", "rollback_count"); ok {
		r.RollbackEvents = n
		r.RollbackEventsObserved = true
	}
	r.ScopeUser = firstNonEmpty(r.ScopeUser, stageAttr(st, "scope_user"), stageAttr(st, "user"))
	r.ScopeRepo = firstNonEmpty(r.ScopeRepo, stageAttr(st, "scope_repo"), stageAttr(st, "repo"))
	r.ScopeChangeClass = firstNonEmpty(r.ScopeChangeClass, stageAttr(st, "scope_change_class"), stageAttr(st, "change_class"), stageAttr(st, "risk_tier"), stageAttr(st, "tier"))
	r.AutonomyLevel = firstNonEmpty(r.AutonomyLevel, stageAttr(st, "autonomy_level"), stageAttr(st, "target_level"), stageAttr(st, "acmm_level"))
}

func autonomyScope(r RetroRecord) (string, string) {
	if r.ScopeUser != "" {
		return "user", r.ScopeUser
	}
	if r.ScopeRepo != "" {
		return "repo", r.ScopeRepo
	}
	if r.ScopeChangeClass != "" {
		return "change_class", r.ScopeChangeClass
	}
	if r.Actor != "" {
		return "user", r.Actor
	}
	return "run", r.BeadID
}

func autonomyLevel(r RetroRecord, fallback string) string {
	if r.AutonomyLevel != "" {
		return r.AutonomyLevel
	}
	return fallback
}

func autonomyFields(r RetroRecord, scopeType, scopeValue, level, direction string) map[string]string {
	return map[string]string{
		metadataAutonomyScopeType:   scopeType,
		metadataAutonomyScopeValue:  scopeValue,
		metadataAutonomyLevel:       level,
		metadataAutonomyDirection:   direction,
		metadataAutonomyRun:         r.BeadID,
		metadataAutonomyActor:       r.Actor,
		metadataAutonomyRepo:        r.ScopeRepo,
		metadataAutonomyChangeClass: r.ScopeChangeClass,
	}
}

// stagesByLastAt returns the journey's stage kinds ordered oldest→newest by
// LastAt (ties by kind) so "latest wins" scans are deterministic.
func stagesByLastAt(j timeline.Journey) []timeline.Kind {
	kinds := make([]timeline.Kind, 0, len(j.Stages))
	for k := range j.Stages {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(a, b int) bool {
		sa, sb := j.Stages[kinds[a]], j.Stages[kinds[b]]
		if sa.LastAt != sb.LastAt {
			return sa.LastAt < sb.LastAt
		}
		return kinds[a] < kinds[b]
	})
	return kinds
}

func stageAttr(st *timeline.Stage, key string) string {
	if st == nil || st.Attrs == nil {
		return ""
	}
	return st.Attrs[key]
}

func isDriftPauseStage(kind timeline.Kind, st *timeline.Stage) bool {
	if st == nil {
		return false
	}
	return isDriftPause(timeline.Event{Kind: kind, Agent: st.Agent, Attrs: st.Attrs})
}

func isDriftPause(e timeline.Event) bool {
	text := strings.ToLower(strings.Join([]string{string(e.Kind), e.Agent, attr(e, "action"), attr(e, "trigger"), attr(e, "reason")}, " "))
	return strings.Contains(text, "trajectory") && (strings.Contains(text, "drift") || strings.Contains(text, "pause"))
}

func attr(e timeline.Event, key string) string {
	if e.Attrs == nil {
		return ""
	}
	return e.Attrs[key]
}

func prRefFromAttrs(attrs map[string]string, issueRef string) string {
	if len(attrs) == 0 {
		return ""
	}
	repo := firstNonEmpty(attrs["pr_repo"], repoPart(issueRef))
	if repo == "" {
		return ""
	}
	for _, key := range []string{"pr_number", "number", "pr"} {
		if n, err := strconv.Atoi(strings.TrimPrefix(attrs[key], "#")); err == nil && n > 0 {
			return fmt.Sprintf("%s#%d", repo, n)
		}
	}
	return ""
}

func closedAt(b *beads.Bead) time.Time {
	return completedAt(b)
}

func canonicalIssueRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if strings.Count(ref, "#") == 1 && !strings.HasPrefix(ref, "#") {
		return ref
	}
	return ""
}

func splitPRRef(ref string) (string, int, bool) {
	parts := strings.Split(strings.TrimSpace(ref), "#")
	if len(parts) != 2 || parts[0] == "" {
		return "", 0, false
	}
	n, err := strconv.Atoi(parts[1])
	return parts[0], n, err == nil && n > 0
}

func repoPart(ref string) string {
	if repo, _, ok := splitPRRef(ref); ok {
		return repo
	}
	return ""
}

func metaString(b *beads.Bead, key string) string {
	if b == nil || b.Metadata == nil {
		return ""
	}
	v, ok := b.Metadata[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case fmt.Stringer:
		return strings.TrimSpace(x.String())
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", x))
	}
}

func metaInt(b *beads.Bead, key string) int {
	s := metaString(b, key)
	if s == "" {
		return 0
	}
	n, _ := strconv.Atoi(s)
	return n
}

func firstMetaInt(b *beads.Bead, keys ...string) (int, bool) {
	for _, key := range keys {
		raw := metaString(b, key)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			continue
		}
		return n, true
	}
	return 0, false
}

func firstAttrInt(st *timeline.Stage, keys ...string) (int, bool) {
	for _, key := range keys {
		raw := stageAttr(st, key)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			continue
		}
		return n, true
	}
	return 0, false
}

func metaBool(b *beads.Bead, key string) bool {
	s := strings.ToLower(metaString(b, key))
	return s == "true" || s == "yes" || s == "1"
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04Z", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func severityToPriority(sev string) beads.Priority {
	switch strings.ToLower(sev) {
	case "critical":
		return beads.PriorityCritical
	case "high":
		return beads.PriorityHigh
	case "medium":
		return beads.PriorityMedium
	case "low":
		return beads.PriorityLow
	default:
		return beads.PriorityMinor
	}
}

func roundDuration(d time.Duration) time.Duration {
	if d < time.Hour {
		return d.Round(time.Minute)
	}
	return d.Round(time.Hour)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func maxInt(vals ...int) int {
	m := 0
	for _, v := range vals {
		if v > m {
			m = v
		}
	}
	return m
}

var _ AttemptReader = (*escalation.Store)(nil)
