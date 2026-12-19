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

func TestAmbiguousSuffixFailsClosed(t *testing.T) {
	Load(map[string]Info{
		"provider-a/shared-model": {Family: "fam-a", Traits: Traits{OmitTemperature: true, AnthropicWire: true}},
		"provider-b/shared-model": {Family: "fam-b", Traits: Traits{ChatML: true}},
	})
	if _, ok := Lookup("shared-model"); ok {
		t.Fatal("ambiguous bare suffix must not match")
	}
	if got := TraitsOf("shared-model"); got != (Traits{}) {
		t.Fatalf("ambiguous bare suffix leaked traits: %+v", got)
	}
	if got := Family("shared-model"); got != "" {
		t.Fatalf("ambiguous bare suffix leaked family: %q", got)
	}
	if !TraitsOf("provider-a/shared-model").OmitTemperature || !TraitsOf("provider-b/shared-model").ChatML {
		t.Fatal("exact provider-qualified IDs must still resolve")
	}
}
