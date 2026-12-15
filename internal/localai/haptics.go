package localai

// Canonical Force Touch haptic pattern codes matching NSHapticFeedbackManager.FeedbackPattern.
const (
	HapticOff    = -1
	HapticLight  = 0 // .alignment
	HapticMedium = 1 // .levelChange
	HapticStrong = 2 // .generic
)

var hapticPerformer = performAppleHaptic

// PerformHaptic dispatches a native Force Touch haptic pulse on supported macOS Apple Silicon builds.
// Returns true if dispatched, false when disabled or unsupported on the current platform.
func PerformHaptic(pattern int) bool {
	if pattern < HapticLight || pattern > HapticStrong {
		return false
	}
	return hapticPerformer(pattern)
}

// HapticsSupported reports whether native Force Touch haptic output is compiled into this binary.
func HapticsSupported() bool {
	return hapticsNativeSupported()
}
