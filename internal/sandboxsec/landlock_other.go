//go:build !linux

package sandboxsec

// LandlockABIVersion reports that Linux Landlock LSM is unavailable on non-Linux hosts.
func LandlockABIVersion() (int, error) {
	return 0, ErrLandlockUnsupported
}

// ApplyLandlock is a no-op stub on non-Linux hosts unless policy.Strict is true.
func ApplyLandlock(policy LandlockPolicy) (abi int, applied bool, err error) {
	if policy.Strict {
		return 0, false, ErrLandlockUnsupported
	}
	return 0, false, nil
}
