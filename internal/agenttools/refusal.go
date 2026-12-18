package agenttools

import (
	"errors"
	"fmt"
)

// PolicyRefusalPrefix labels deterministic platform policy refusals so an agent does not treat them as transient errors.
const PolicyRefusalPrefix = "Pantheon policy, not a transient error. Retrying or working around it will not help: "

// PolicyRefusalMessage returns the shared policy refusal prefix followed by the formatted reason.
func PolicyRefusalMessage(format string, args ...any) string {
	return PolicyRefusalPrefix + fmt.Sprintf(format, args...)
}

// PolicyRefusal returns an error carrying the shared policy refusal prefix.
func PolicyRefusal(format string, args ...any) error {
	return errors.New(PolicyRefusalMessage(format, args...))
}
