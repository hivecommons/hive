package askpolicy

import (
	"context"
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The two decision parks are stage labels, so their spellings are derived
// from the stage table (pkg/stagelabels owns the family; the consumer
// contract test pins the derivation) the way pkg/claims derives its claim
// labels.
var (
	// LabelPRDecision records that a pull request asks (AskPRSecurity,
	// AskPRUntrustedAuthor, AskPRHiveMayNotMerge): stage/085-needs-decision.
	LabelPRDecision = stagelabels.NeedsDecision.Label()
	// LabelIssueDecision records that an issue asks (AskIssueChoice):
	// stage/045-needs-decision.
	LabelIssueDecision = stagelabels.IssueNeedsDecision.Label()
)

// The labels that park an item on a person, and the one that records the
// stuck state. They are the durable record on GitHub of an Outcome.
const (
	// LabelNeedsHuman is no longer written by the hive. A person may add it:
	// it is then that person's hold.
	LabelNeedsHuman = "needs-human"
	// LabelLegacyDecision is the retired spelling of the two decision labels.
	LabelLegacyDecision = "needs-decision"
	// LabelStuck records the stuck state, so no lane offers the item again in
	// a loop. A new push, a person's comment or the row's menu lifts it.
	LabelStuck = "hive/stuck"
	// LabelAdjudicating records that a pull request was handed to the
	// adjudicator, which has not ruled yet. It is not the stuck state: nobody
	// is told (hivecommons/hive#27747).
	LabelAdjudicating = "hive/adjudicating"
)

// ParkLabels is every label that parks an item on a person.
var ParkLabels = []string{LabelPRDecision, LabelIssueDecision, LabelNeedsHuman, LabelLegacyDecision}

// IsParkLabel reports whether label parks an item on a person.
func IsParkLabel(label string) bool {
	label = strings.ToLower(strings.TrimSpace(label))
	for _, park := range ParkLabels {
		if label == park {
			return true
		}
	}
	return false
}

// SplitParkLabels separates the park labels in labels from the rest, keeping
// each side's order.
func SplitParkLabels(labels []string) (park, rest []string) {
	for _, label := range labels {
		if IsParkLabel(label) {
			park = append(park, label)
		} else {
			rest = append(rest, label)
		}
	}
	return park, rest
}

// RecordLabel is the label that records an ask on an item of kind.
func RecordLabel(kind ItemKind) string {
	if kind == KindPR {
		return LabelPRDecision
	}
	return LabelIssueDecision
}

// Grant is the proof, carried in a context, that a park write came through
// the rule. Only the park gate (github.Client.ParkForPerson) and the stage
// label writer, which copies a stage the rule already admitted, make one.
type Grant struct {
	// Ask is the decision the park records. nil on a grant for a person's
	// own request (a maintainer's command or button that parks an item).
	Ask *Ask
	// Source names who granted it, for the audit log.
	Source string
}

type grantKey struct{}

// WithGrant returns ctx carrying g.
func WithGrant(ctx context.Context, g Grant) context.Context {
	return context.WithValue(ctx, grantKey{}, g)
}

// GrantFrom reports the grant ctx carries.
func GrantFrom(ctx context.Context) (Grant, bool) {
	if ctx == nil {
		return Grant{}, false
	}
	g, ok := ctx.Value(grantKey{}).(Grant)
	return g, ok
}

// The grant sources.
const (
	// GrantSourceRule: Decide returned an ask.
	GrantSourceRule = "rule"
	// GrantSourcePerson: a person asked for the park themselves.
	GrantSourcePerson = "person"
	// GrantSourceStageWriter: the stage label writer copying a derived stage.
	GrantSourceStageWriter = "stage-writer"
	// GrantSourceMigration: a migration re-spelling a park that already stands.
	GrantSourceMigration = "migration"
)

// Refusal is the record of a park the rule did not admit.
type Refusal struct {
	// Producer names the code that wanted the park.
	Producer string `json:"producer"`
	// Labels are the park labels it wanted.
	Labels []string `json:"labels,omitempty"`
	// Outcome is what the rule says the item is doing instead.
	Outcome Outcome `json:"outcome"`
}

// Intent is what a producer states when it thinks a person is needed: who it
// is, what it knows about the item, and what the hive already did about it.
// A producer that exists because steps ran out states them in Tried
// (StepsSpent), and the item is then stuck rather than quietly released.
type Intent struct {
	// Producer names the calling code, for the audit log: "stall-fallback".
	Producer string
	Facts    Facts
	Tried    Tried
}

type intentKey struct{}

// WithIntent states a producer's facts in the context of a label write that
// reaches the park gate through a wrapper (a store, a forge writer, a
// router). The gate asks the rule with them and writes the park label only
// when the rule admits it.
func WithIntent(ctx context.Context, intent Intent) context.Context {
	return context.WithValue(ctx, intentKey{}, intent)
}

// IntentFrom reports the intent ctx carries.
func IntentFrom(ctx context.Context) (Intent, bool) {
	if ctx == nil {
		return Intent{}, false
	}
	intent, ok := ctx.Value(intentKey{}).(Intent)
	return intent, ok
}
