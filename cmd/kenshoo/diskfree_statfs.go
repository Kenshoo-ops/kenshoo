//go:build linux || darwin

package main

import "syscall"

// freeSpace returns the bytes a process without special privileges can still write in dir.
// It uses Bavail, not Bfree: the blocks reserved for root are not ours.
func freeSpace(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
