// Package modelinfo holds what the config says about each model: its wire quirks, its
// family and its list price. No model name is known to the code. A model that the config
// does not describe gets no quirks, no family of its own and no price, so an unknown model
// is never guessed at.
package modelinfo

import (
	"strings"
	"sync"
)

// Pricing is the public list price in USD per million tokens.
type Pricing struct {
	InputPerMTok  float64 `yaml:"inputPerMTok,omitempty" json:"input_per_mtok,omitempty"`
	CachedPerMTok float64 `yaml:"cachedPerMTok,omitempty" json:"cached_per_mtok,omitempty"`
	OutputPerMTok float64 `yaml:"outputPerMTok,omitempty" json:"output_per_mtok,omitempty"`
}

// Traits are the wire quirks of a model.
type Traits struct {
	// OmitTemperature leaves temperature out of requests, for models that reject it.
	OmitTemperature bool `yaml:"omitTemperature,omitempty" json:"omit_temperature,omitempty"`
	// AnthropicWire marks models that speak the Anthropic style, so thinking switches
	// for other models are not sent to them.
	AnthropicWire bool `yaml:"anthropicWire,omitempty" json:"anthropic_wire,omitempty"`
	// ChatML makes raw completion prompts use the ChatML format.
	ChatML bool `yaml:"chatML,omitempty" json:"chat_ml,omitempty"`
}

// Info is everything the config says about one model.
type Info struct {
	Family string `yaml:"family,omitempty" json:"family,omitempty"`
	Traits `yaml:",inline"`
	Price  *Pricing `yaml:"pricing,omitempty" json:"pricing,omitempty"`
}

var (
	mu       sync.RWMutex
	registry = map[string]Info{}
)

func key(model string) string { return strings.ToLower(strings.TrimSpace(model)) }

// Load replaces what is known with the models of the config.
func Load(models map[string]Info) {
	next := make(map[string]Info, len(models))
	for id, info := range models {
		next[key(id)] = info
	}
	mu.Lock()
	registry = next
	mu.Unlock()
}

// Lookup finds a model by its logical name, then by the name behind a provider prefix
// when exactly one configured model carries it.
func Lookup(model string) (Info, bool) {
	k := key(model)
	if k == "" {
		return Info{}, false
	}
	mu.RLock()
	defer mu.RUnlock()
	if info, ok := registry[k]; ok {
		return info, true
	}
	tail := k[strings.LastIndex(k, "/")+1:]
	var found Info
	n := 0
	for id, info := range registry {
		if id[strings.LastIndex(id, "/")+1:] == tail {
			found, n = info, n+1
		}
	}
	if n != 1 {
		return Info{}, false
	}
	return found, true
}

// TraitsOf returns the quirks of a model, none when the config does not know it.
func TraitsOf(model string) Traits {
	info, _ := Lookup(model)
	return info.Traits
}

// ListPrice returns the list price and whether the config has one.
func ListPrice(model string) (Pricing, bool) {
	info, ok := Lookup(model)
	if !ok || info.Price == nil {
		return Pricing{}, false
	}
	return *info.Price, true
}

// Family is the configured family of a model, empty when the config has none.
func Family(model string) string {
	info, _ := Lookup(model)
	return strings.ToLower(strings.TrimSpace(info.Family))
}
