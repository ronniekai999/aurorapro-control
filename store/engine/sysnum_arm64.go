//go:build linux && arm64

package engine

// System call numbers for renameat2(2) and fstatat(2) on linux/arm64.
const (
	sysRenameat2 = 276
	sysFstatat   = 79
)
