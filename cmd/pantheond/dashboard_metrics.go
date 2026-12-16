package main

import (
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/telemetry"
)

func initDashboardMetrics(metrics *telemetry.Metrics, modelRouter *router.Router, driver string, legacyModels []string) {
	roles := make([]string, 0, len(router.WorkRoles))
	for _, role := range router.WorkRoles {
		roles = append(roles, string(role))
	}
	models := make(map[string]string)
	for _, id := range append(legacyModels, modelRouter.ForegroundModel()) {
		if id = strings.TrimSpace(id); id != "" {
			adapter, _, _, _ := router.InferModelDefaults(id)
			models[id] = adapter
		}
	}
	for _, m := range modelRouter.ModelsConfig() {
		if m.IsEnabled() {
			models[m.LogicalModel()] = m.Adapter
		} else {
			delete(models, m.LogicalModel())
		}
	}
	if len(models) == 0 {
		metrics.InitModel(roles, "unknown", "api", driver)
	}
	for id, adapter := range models {
		metrics.InitModel(roles, id, adapter, driver)
	}
	metrics.InitRuntime(driver, []string{
		string(brain.ForgeStatusForging), string(brain.ForgeStatusReady), string(brain.ForgeStatusGate),
		string(brain.ForgeStatusConflict), string(brain.ForgeStatusFrozen), string(brain.ForgeStatusLanded), string(brain.ForgeStatusAbandoned),
	})
}
