package router

import (
	"strings"
	"testing"
)

func TestDeepPolicyDescriptionMatchesFrontierEscalationMode(t *testing.T) {
	r, _ := newTestRouter(t)
	for mode, want := range map[string]string{
		"gate":  "automatically starting with the second build attempt",
		"never": "never escalates",
		"auto":  "automatically starting with the second build attempt",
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
	// Ten known input tokens cannot contain one hundred cached input tokens.
	cost := EstimateCostUSD(model, 10, 100, 0)
	list := EstimateListCostUSD(model, 10, 10, 0)
	if cost != 0.000002 || cost != list {
		t.Fatalf("cost=%g, list=%g", cost, list)
	}
}
