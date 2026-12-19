//go:build unix

package main

import (
	"path/filepath"
	"syscall"
)

func statfsBytes(path string) (totalBytes, usedBytes, availBytes uint64, ok bool) {
	var st syscall.Statfs_t
	target := path
	if err := syscall.Statfs(target, &st); err != nil {
		parent := filepath.Dir(target)
		if perr := syscall.Statfs(parent, &st); perr != nil {
			return 0, 0, 0, false
		}
	}
	bsize := uint64(st.Bsize)
	total := uint64(st.Blocks) * bsize
	avail := uint64(st.Bavail) * bsize
	free := uint64(st.Bfree) * bsize
	var used uint64
	if total >= free {
		used = total - free
	}
	return total, used, avail, total > 0
}
