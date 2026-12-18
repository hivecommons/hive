package hivectl

import (
	"math"

	"github.com/hivecommons/hive/pkg/tokens"
)

// Cost on terminal audit rows (#24846 H18).
//
// The relay records the token counts its agent reported (never a price; the
// hub's price table is the one source, #22331) and the model. hivectl prices
// them when it reads the row, so a table update reprices old rows. A row that
// cannot be priced says why instead of showing $0.

const (
	// CostStatusPriced is a list price for the exact model.
	CostStatusPriced = "priced"
	// CostStatusEstimated is a coarse tier price for a model the table lacks.
	CostStatusEstimated = "estimated"
	// CostStatusUnknown carries no cost_usd, and a cost_reason.
	CostStatusUnknown = "unknown"

	// CostPriceSourceLocal marks a task that ran on the contributor's own
	// model server: a real zero, not a tier estimate (#25051 H19).
	CostPriceSourceLocal = "local"

	CostReasonNoUsage        = "no_usage"
	CostReasonNoModel        = "no_model"
	CostReasonModelUnpriced  = "model_unpriced"
	CostReasonMultiRoleUsage = "multi_role_usage"

	// auditUsageExecutor is the role priced at the row's model. The other
	// roles (prewalk, advisor) can run a different model the row does not name.
	auditUsageExecutor = "executor"

	costDecimals = 1e6
)

// AuditUsage is one role's token counts, as the relay recorded them.
type AuditUsage struct {
	InputTokens      int64 `json:"input_tokens,omitempty"`
	OutputTokens     int64 `json:"output_tokens,omitempty"`
	CacheReadTokens  int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
}

func (u AuditUsage) counted() bool {
	return u.InputTokens > 0 || u.OutputTokens > 0 || u.CacheReadTokens > 0 || u.CacheWriteTokens > 0
}

// applyAuditCost sets the cost fields of a terminal row.
func (r *RelayAuditRecord) applyAuditCost() {
	r.CostUSD, r.CostStatus, r.CostPriceSource, r.CostReason = nil, "", "", ""
	if r.LocalModel {
		zero := 0.0
		r.CostUSD, r.CostStatus, r.CostPriceSource = &zero, CostStatusPriced, CostPriceSourceLocal
		return
	}
	roles := 0
	for _, u := range r.Usage {
		if u.counted() {
			roles++
		}
	}
	exec := r.Usage[auditUsageExecutor]
	switch {
	case roles == 0:
		r.costUnknown(CostReasonNoUsage)
	case roles > 1 || !exec.counted():
		r.costUnknown(CostReasonMultiRoleUsage)
	case r.Model == "":
		r.costUnknown(CostReasonNoModel)
	default:
		usd, source := tokens.EstimateCostWithSource(r.Model, false,
			exec.InputTokens, exec.OutputTokens, exec.CacheReadTokens, exec.CacheWriteTokens)
		if source == tokens.PriceSourceUnknown {
			r.costUnknown(CostReasonModelUnpriced)
			return
		}
		usd = math.Round(usd*costDecimals) / costDecimals
		r.CostUSD = &usd
		r.CostPriceSource = string(source)
		r.CostStatus = CostStatusPriced
		if source == tokens.PriceSourceTier {
			r.CostStatus = CostStatusEstimated
		}
	}
}

func (r *RelayAuditRecord) costUnknown(reason string) {
	r.CostStatus = CostStatusUnknown
	r.CostReason = reason
}
