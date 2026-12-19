package engine

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// harnessToolArgKeys are arguments a subscription CLI adds to its own tools to schedule
// them, for example how long agy waits before a command goes async. They say nothing
// about what the tool does.
var harnessToolArgKeys = []string{"WaitMsBeforeAsync", "NotificationTimeoutSeconds"}

// IsHarnessToolArgKey reports whether a tool argument key only steers the CLI harness.
func IsHarnessToolArgKey(key string) bool {
	return slices.ContainsFunc(harnessToolArgKeys, func(k string) bool { return strings.EqualFold(k, key) })
}

// stripHarnessToolArgs drops harness-only keys from a JSON object of tool arguments.
// Anything that is not an object, or carries no such key, comes back unchanged.
func stripHarnessToolArgs(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return raw
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) != nil {
		return raw
	}
	dropped := false
	for k := range obj {
		if IsHarnessToolArgKey(k) {
			delete(obj, k)
			dropped = true
		}
	}
	if !dropped {
		return raw
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}
