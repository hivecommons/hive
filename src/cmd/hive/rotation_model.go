package main

import (
	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/rotation"
)

// rotationModel is the model proc launches with: its override, else its
// configured model.
func rotationModel(proc *crux.Process) string {
	if proc.ModelOverride != "" {
		return proc.ModelOverride
	}
	return proc.Config.Model
}

// rotationRestoreModel is the model proc runs once a is undone.
func rotationRestoreModel(proc *crux.Process, a rotation.FallbackAssignment) string {
	if a.OrigModelOverride != "" {
		return a.OrigModelOverride
	}
	return proc.Config.Model
}

// laneModel is the lane agent's configured model, "" when unknown: the
// companion of laneProvider (hivecommons/hive#26668).
func laneModel(cfg *config.Config, agent string) string {
	if cfg == nil {
		return ""
	}
	return cfg.Agents[agent].Model
}

// modelHeadroom is a headroom reporter as an agent running model sees it.
type modelHeadroom struct {
	rotation.HeadroomReporter
	model string
}

func (m modelHeadroom) HeadroomResponse() rotation.HeadroomResponse {
	return m.HeadroomReporter.HeadroomResponse().ForModel(m.model)
}
