//go:build linux || darwin

package main

import (
	"os"
	"syscall"
)

// lockCacheShared waits for a shared lock on the file at path and returns
// its release. A missing file, or a filesystem without flock, means no lock.
func lockCacheShared(path string) func() {
	f, err := os.Open(path)
	if err != nil {
		return func() {}
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH) != nil {
		f.Close()
		return func() {}
	}
	return func() { f.Close() }
}

// lockCacheExclusive waits for the exclusive lock on the file at path,
// creating it, and returns its release.
func lockCacheExclusive(path string) (func(), error) {
	return lockEdit(path)
}
