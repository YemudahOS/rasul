//go:build linux

package monitoring

import "syscall"

func filesystemUsage(path string) (filesystemStats, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return filesystemStats{}, err
	}
	size := uint64(st.Bsize)
	return filesystemStats{Total: st.Blocks * size, Available: st.Bavail * size, Used: (st.Blocks - st.Bfree) * size, Inodes: st.Files, InodesFree: st.Ffree}, nil
}
