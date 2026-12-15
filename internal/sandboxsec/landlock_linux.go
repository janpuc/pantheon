//go:build linux

package sandboxsec

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// Linux Landlock LSM syscall numbers (unified across linux/amd64, linux/arm64, and other architectures)
// and prctl/open flags from <linux/landlock.h>, <linux/prctl.h>, and <asm-generic/fcntl.h>.
const (
	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446

	landlockCreateRulesetVersion = uint32(1 << 0)
	landlockRulePathBeneath      = uint32(1)

	prSetNoNewPrivs = 38
	prGetNoNewPrivs = 39

	// O_PATH resolves the pathname without opening the file for reading or writing.
	// Identical octal 010000000 (0x200000) on both linux/amd64 and linux/arm64.
	linuxOPath = 0x200000
)

// Landlock filesystem access right bitmask constants from <linux/landlock.h>.
const (
	landlockAccessFSExecute    uint64 = 1 << 0  // ABI v1
	landlockAccessFSWriteFile  uint64 = 1 << 1  // ABI v1
	landlockAccessFSReadFile   uint64 = 1 << 2  // ABI v1
	landlockAccessFSReadDir    uint64 = 1 << 3  // ABI v1
	landlockAccessFSRemoveDir  uint64 = 1 << 4  // ABI v1
	landlockAccessFSRemoveFile uint64 = 1 << 5  // ABI v1
	landlockAccessFSMakeChar   uint64 = 1 << 6  // ABI v1
	landlockAccessFSMakeDir    uint64 = 1 << 7  // ABI v1
	landlockAccessFSMakeReg    uint64 = 1 << 8  // ABI v1
	landlockAccessFSMakeSock   uint64 = 1 << 9  // ABI v1
	landlockAccessFSMakeFifo   uint64 = 1 << 10 // ABI v1
	landlockAccessFSMakeBlock  uint64 = 1 << 11 // ABI v1
	landlockAccessFSMakeSym    uint64 = 1 << 12 // ABI v1
	landlockAccessFSRefer      uint64 = 1 << 13 // ABI v2
	landlockAccessFSTruncate   uint64 = 1 << 14 // ABI v3
	landlockAccessFSIoctlDev   uint64 = 1 << 15 // ABI v5

	// ABI v1 covers bits 0..12 (0x1FFF).
	landlockAccessFSABIV1 uint64 = 0x1FFF

	// Directory-independent access rights valid on regular files and device nodes.
	landlockAccessFSFileValid uint64 = landlockAccessFSExecute |
		landlockAccessFSWriteFile |
		landlockAccessFSReadFile |
		landlockAccessFSTruncate |
		landlockAccessFSIoctlDev

	// Read-only access rights (execute, read file, list directory).
	landlockAccessFSReadOnly uint64 = landlockAccessFSExecute |
		landlockAccessFSReadFile |
		landlockAccessFSReadDir
)

// landlockRulesetAttr matches the v1 prefix of struct landlock_ruleset_attr.
// Passing unsafe.Sizeof(attr) == 8 to landlock_create_ruleset is forwards-compatible
// across all Landlock ABI versions because copy_struct_from_user zero-fills newer fields.
type landlockRulesetAttr struct {
	HandledAccessFS uint64
}

// landlockPathBeneathAttr matches the leading 12 bytes of packed struct landlock_path_beneath_attr:
//
//	__u64 allowed_access;  // offset 0
//	__s32 parent_fd;       // offset 8
//
// The kernel copies exactly 12 bytes from the pointer, ignoring Go's 4 trailing struct padding bytes.
type landlockPathBeneathAttr struct {
	AllowedAccess uint64
	ParentFD      int32
}

// handledFSAccessForABI returns the complete filesystem access mask supported by the given Landlock ABI version.
func handledFSAccessForABI(abi int) uint64 {
	if abi <= 0 {
		return 0
	}
	mask := landlockAccessFSABIV1
	if abi >= 2 {
		mask |= landlockAccessFSRefer
	}
	if abi >= 3 {
		mask |= landlockAccessFSTruncate
	}
	if abi >= 5 {
		mask |= landlockAccessFSIoctlDev
	}
	return mask
}

// LandlockABIVersion queries the running Linux kernel for its highest supported Landlock ABI version.
func LandlockABIVersion() (int, error) {
	r1, _, errno := syscall.Syscall(
		sysLandlockCreateRuleset,
		0,
		0,
		uintptr(landlockCreateRulesetVersion),
	)
	if errno != 0 {
		return 0, errno
	}
	return int(r1), nil
}

// ApplyLandlock confines the current process using Linux Landlock LSM according to policy.
// When Landlock is unsupported by the kernel and policy.Strict is false, it returns (0, false, nil).
func ApplyLandlock(policy LandlockPolicy) (abi int, applied bool, err error) {
	abi, err = LandlockABIVersion()
	if err != nil {
		if errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EOPNOTSUPP) {
			if !policy.Strict {
				return 0, false, nil
			}
			return 0, false, fmt.Errorf("%w: %v", ErrLandlockUnsupported, err)
		}
		return 0, false, fmt.Errorf("query landlock ABI version: %w", err)
	}
	if abi <= 0 {
		if !policy.Strict {
			return 0, false, nil
		}
		return 0, false, ErrLandlockUnsupported
	}

	handled := handledFSAccessForABI(abi)
	attr := landlockRulesetAttr{HandledAccessFS: handled}
	r1, _, errno := syscall.Syscall(
		sysLandlockCreateRuleset,
		uintptr(unsafe.Pointer(&attr)),
		unsafe.Sizeof(attr),
		0,
	)
	if errno != 0 {
		if (errno == syscall.ENOSYS || errno == syscall.EOPNOTSUPP) && !policy.Strict {
			return 0, false, nil
		}
		return abi, false, fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	rulesetFD := int(r1)
	defer syscall.Close(rulesetFD)

	roDirMask := landlockAccessFSReadOnly & handled
	roFileMask := roDirMask & landlockAccessFSFileValid
	rwDirMask := handled
	rwFileMask := handled & landlockAccessFSFileValid

	for _, p := range policy.ReadOnlyPaths {
		if err := addPathRule(rulesetFD, p, roDirMask, roFileMask); err != nil {
			return abi, false, err
		}
	}
	for _, p := range policy.ReadWritePaths {
		if err := addPathRule(rulesetFD, p, rwDirMask, rwFileMask); err != nil {
			return abi, false, err
		}
	}

	// Enforce PR_SET_NO_NEW_PRIVS and landlock_restrict_self across all Go OS threads.
	// In cgo binaries (such as go test -race), AllThreadsSyscall returns ENOTSUP; in that case
	// lock the calling goroutine to its OS thread so both syscalls and subsequent work stay confined.
	singleThread, err := setNoNewPrivs()
	if err != nil {
		return abi, false, err
	}

	if err := restrictSelf(rulesetFD, singleThread); err != nil {
		return abi, false, err
	}
	return abi, true, nil
}

func addPathRule(rulesetFD int, rawPath string, dirMask, fileMask uint64) error {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return nil
	}
	fd, err := syscall.Open(p, linuxOPath|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return fmt.Errorf("open landlock path %q: %w", p, err)
	}
	defer syscall.Close(fd)

	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return fmt.Errorf("stat landlock path %q: %w", p, err)
	}

	allowed := fileMask
	if (st.Mode & syscall.S_IFMT) == syscall.S_IFDIR {
		allowed = dirMask
	}
	if allowed == 0 {
		return nil
	}

	rule := landlockPathBeneathAttr{
		AllowedAccess: allowed,
		ParentFD:      int32(fd),
	}
	_, _, errno := syscall.Syscall6(
		sysLandlockAddRule,
		uintptr(rulesetFD),
		uintptr(landlockRulePathBeneath),
		uintptr(unsafe.Pointer(&rule)),
		0,
		0,
		0,
	)
	if errno != 0 {
		return fmt.Errorf("landlock_add_rule(%q): %w", p, errno)
	}
	return nil
}

func setNoNewPrivs() (singleThread bool, err error) {
	_, _, errno := syscall.AllThreadsSyscall6(
		syscall.SYS_PRCTL,
		prSetNoNewPrivs,
		1,
		0,
		0,
		0,
		0,
	)
	if errno == 0 {
		return false, nil
	}
	if errno == syscall.ENOTSUP {
		// Binary uses cgo (e.g. -race); lock this goroutine to its OS thread so prctl and
		// landlock_restrict_self execute on the same thread and confinement stays active.
		runtime.LockOSThread()
		_, _, errno = syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0)
		if errno == 0 {
			return true, nil
		}
		if isNoNewPrivsAlreadySet() {
			return true, nil
		}
		return true, fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", errno)
	}
	if isNoNewPrivsAlreadySet() {
		return false, nil
	}
	return false, fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", errno)
}

func isNoNewPrivsAlreadySet() bool {
	r1, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prGetNoNewPrivs, 0, 0, 0, 0, 0)
	return errno == 0 && r1 == 1
}

func restrictSelf(rulesetFD int, singleThread bool) error {
	var errno syscall.Errno
	if singleThread {
		_, _, errno = syscall.Syscall(sysLandlockRestrictSelf, uintptr(rulesetFD), 0, 0)
	} else {
		_, _, errno = syscall.AllThreadsSyscall(sysLandlockRestrictSelf, uintptr(rulesetFD), 0, 0)
		if errno == syscall.ENOTSUP {
			runtime.LockOSThread()
			_, _, errno = syscall.Syscall(sysLandlockRestrictSelf, uintptr(rulesetFD), 0, 0)
		}
	}
	if errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return nil
}
