package openspec

import (
	"log/slog"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/planengine"
)

// The OpenSpec engine is optional (ADR-0021): linking this package registers
// it under its receipt name, and operators select it with runs.engine:
// openspec plus runs.openspec.enabled. It does not change any deployment
// that leaves runs.engine unset.
func init() {
	planengine.Register(EngineName, buildEngine)
}

// buildEngine is the registered planengine.Builder. It builds the production
// engine over runs.openspec's binary; the poll cadence
// (runs.openspec.PollInterval) belongs to the observer, not the engine.
func buildEngine(cfg config.RunsConfig, _ *slog.Logger) (planengine.Engine, error) {
	return NewBinaryEngine(cfg.OpenSpec.BinaryOrDefault()), nil
}
