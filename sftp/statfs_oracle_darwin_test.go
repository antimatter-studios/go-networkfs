//go:build darwin

package sftp

import "syscall"

// hostStatFS reads the host's view of the filesystem holding path.
func hostStatFS(path string) (total, free, available, used uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, 0, 0, err
	}
	frsize := uint64(st.Bsize)
	total = frsize * st.Blocks
	free = frsize * st.Bfree
	available = frsize * st.Bavail
	used = total - free
	return total, free, available, used, nil
}
