//go:build unix

package main

import "syscall"

// freeBytes is the space left for an unprivileged user on the disk holding path, or -1 if unknown.
func freeBytes(path string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
