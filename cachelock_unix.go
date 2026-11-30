//go:build linux || darwin

package main

import (
	"os"
	"syscall"
)

// lockCacheShared waits for a shared lock on the file at path, creating
// it where it can, and returns its release. A file it cannot open, or a
// filesystem without flock, means no lock.
func lockCacheShared(path string) func() {
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		f, err = os.Open(path)
	}
	if err != nil {
		return func() {}
	}
	if flock(f, syscall.LOCK_SH) != nil {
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

// flock applies the lock how to f, trying again when a signal interrupts
// the wait.
func flock(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if err != syscall.EINTR {
			return err
		}
	}
}
