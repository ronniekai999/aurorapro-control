//go:build !(linux && (amd64 || arm64))

package engine

// Unknown here: every rename that must not replace and every stat of a
// settings file answers ENOSYS, so an update refuses before anything stops.
const (
	sysRenameat2 = -1
	sysFstatat   = -1
)
