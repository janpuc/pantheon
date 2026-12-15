package sandboxsec

import "errors"

// ErrLandlockUnsupported is returned when the host OS or kernel does not support Linux Landlock LSM.
var ErrLandlockUnsupported = errors.New("landlock LSM is not supported on this host")

// LandlockPolicy describes filesystem paths accessible to a self-confined worker process.
type LandlockPolicy struct {
	ReadOnlyPaths  []string
	ReadWritePaths []string
	Strict         bool
}

// DefaultWorkerPolicy returns the baseline Landlock filesystem policy for sandboxed Pantheon workers.
func DefaultWorkerPolicy() LandlockPolicy {
	return LandlockPolicy{
		ReadOnlyPaths: []string{
			"/usr",
			"/bin",
			"/sbin",
			"/lib",
			"/lib64",
			"/etc",
			"/proc",
			"/dev",
			"/opt",
		},
		ReadWritePaths: []string{
			"/workspace",
			"/tmp",
		},
	}
}
