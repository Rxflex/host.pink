//go:build linux

package main

import (
	"os"
	"syscall"
)

// openDirect открывает файл мимо page cache. tmpfs и часть ФС O_DIRECT не умеют: тогда обычный режим.
func openDirect(p string, flag int) (*os.File, bool, error) {
	f, err := os.OpenFile(p, flag|syscall.O_DIRECT, 0o600)
	if err == nil {
		return f, true, nil
	}
	f, err = os.OpenFile(p, flag, 0o600)
	return f, false, err
}

func datasync(f *os.File) error { return syscall.Fdatasync(int(f.Fd())) }

func diskOf(dir string) (int, string) {
	var st syscall.Statfs_t
	gb := 0
	if syscall.Statfs(dir, &st) == nil {
		gb = int(st.Blocks * uint64(st.Bsize) >> 30)
	}
	return gb, mountOf(dir)
}

func diskFree(dir string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
