//go:build !(linux && (amd64 || arm64))

package engine

// Unknown here: every rename that must not replace and every stat of a
// settings file answers ENOSYS, so an update refuses before anything stops.
// Variables, not constants: a constant -1 can't be converted to uintptr,
// which the calls do once they've checked it (PR #47's review).
var (
	sysRenameat2 = -1
	sysFstatat   = -1
)
