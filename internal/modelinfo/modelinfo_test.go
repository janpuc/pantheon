package modelinfo

import "testing"

func TestUnknownModelsGetNoQuirksFamilyOrPrice(t *testing.T) {
	Load(map[string]Info{
		"vendor/test-model-a": {Family: "Vendor-A", Traits: Traits{OmitTemperature: true}, Price: &Pricing{InputPerMTok: 1, OutputPerMTok: 4}},
		"vendor/test-model-b": {Family: "vendor-b"},
	})
	if !TraitsOf("vendor/test-model-a").OmitTemperature || Family("VENDOR/test-model-a") != "vendor-a" {
		t.Fatal("configured traits and family must be found, case insensitively")
	}
	if p, ok := ListPrice("test-model-a"); !ok || p.OutputPerMTok != 4 {
		t.Fatalf("the name behind the provider prefix must find the model, got %+v %v", p, ok)
	}
	if _, ok := ListPrice("vendor/test-model-b"); ok {
		t.Fatal("a model without pricing has no price")
	}
	if TraitsOf("vendor/unknown") != (Traits{}) || Family("vendor/unknown") != "" {
		t.Fatal("an unknown model must get nothing")
	}
}
