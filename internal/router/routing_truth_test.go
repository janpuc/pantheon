package router

import (
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/modelinfo"
)

func TestDeepPolicyDescriptionMatchesFrontierEscalationMode(t *testing.T) {
	r, _ := newTestRouter(t)
	for mode, want := range map[string]string{
		"gate":  "never escalates",
		"never": "never escalates",
		"auto":  "same work failure twice in a row",
	} {
		r.SetRolesConfig(RolesConfig{EscalateToFrontier: mode})
		policies, err := r.EffectivePolicies(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		if got := policies[3].Description; !strings.Contains(got, want) {
			t.Errorf("%s description = %q, want %q", mode, got, want)
		}
		if got := policies[4].Description; strings.Contains(got, "Approve") || !strings.Contains(got, "not required to land") {
			t.Errorf("review description = %q", got)
		}
	}
}

func TestMeteredCostTreatsCachedInputAsSubset(t *testing.T) {
	const model = "test/ordinary"
	t.Cleanup(func() { modelinfo.Load(nil) })
	modelinfo.Load(map[string]modelinfo.Info{model: {Price: &modelinfo.Pricing{InputPerMTok: 2, CachedPerMTok: 0.2, OutputPerMTok: 8}}})
	// Ten known input tokens cannot contain one hundred cached input tokens.
	cost := EstimateCostUSD(model, 10, 100, 0)
	list := EstimateListCostUSD(model, 10, 10, 0)
	if cost != 0.000002 || cost != list {
		t.Fatalf("cost=%g, list=%g", cost, list)
	}
}
