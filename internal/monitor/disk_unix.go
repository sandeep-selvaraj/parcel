//go:build linux || darwin

package monitor

import "syscall"

func diskUsage(path string) (used, total uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	bsize := uint64(st.Bsize)
	free := uint64(st.Bfree) * bsize
	avail := uint64(st.Bavail) * bsize
	used = uint64(st.Blocks)*bsize - free
	// Like df, measure against what non-root users can use: blocks
	// reserved for root don't count as space apps can fill.
	return used, used + avail
}
