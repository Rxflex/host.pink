//go:build !linux

package main

import "os"

// вне Linux O_DIRECT нет (на macOS есть F_NOCACHE, но бенч рассчитан на серверы): замер через кэш
func openDirect(p string, flag int) (*os.File, bool, error) {
	f, err := os.OpenFile(p, flag, 0o600)
	return f, false, err
}

func datasync(f *os.File) error { return f.Sync() }

func diskOf(string) (int, string) { return 0, "" }

func diskFree(string) int64 { return -1 }
