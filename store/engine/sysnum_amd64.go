//go:build linux && amd64

package engine

// System call numbers the syscall package doesn't name on linux/amd64:
// renameat2(2), and fstatat(2) (newfstatat there).
const (
	sysRenameat2 = 316
	sysFstatat   = 262
)
