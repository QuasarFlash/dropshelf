//go:build unix

package servercheck

import "syscall"

// freeBytes is the space in dir's file system that an unprivileged process may use.
func freeBytes(dir string) (int64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), true //nolint:unconvert // the field types differ by platform
}
