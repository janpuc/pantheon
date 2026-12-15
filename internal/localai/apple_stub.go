//go:build !(darwin && arm64 && cgo)

package localai

import "runtime"

func probeApplePlatform() (nativeCompiled bool, appleOK bool, appleReason string, visionOK bool) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		return false, false, "built without CGO native Apple bridge", false
	}
	return false, false, "Apple Neural Engine requires macOS Apple Silicon", false
}

func newAppleProvider(_ ProviderStatus, _ RemoteClient) Provider {
	return nil
}

func ocrImageAppleNative(_ string) (string, error) {
	return "", nil
}

func performAppleHaptic(_ int) bool {
	return false
}

func hapticsNativeSupported() bool {
	return false
}
