package mounter

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// FilesystemStats returns the usage of the file system mounted at path.
func (m *Mounter) FilesystemStats(path string) (Stats, error) {
	var st unix.Statfs_t

	err := unix.Statfs(path, &st)
	if err != nil {
		return Stats{}, fmt.Errorf("statfs %s: %w", path, err)
	}

	blockSize := st.Bsize

	return Stats{
		TotalBytes:     clamp(st.Blocks) * blockSize,
		AvailableBytes: clamp(st.Bavail) * blockSize,
		UsedBytes:      clamp(st.Blocks-st.Bfree) * blockSize,
		TotalInodes:    clamp(st.Files),
		FreeInodes:     clamp(st.Ffree),
		UsedInodes:     clamp(st.Files - st.Ffree),
	}, nil
}

func clamp(u uint64) int64 {
	const maxInt64 = 1<<63 - 1
	if u > maxInt64 {
		return maxInt64
	}

	return int64(u)
}
