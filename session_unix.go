//go:build linux || darwin

package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
)

const sessionsSupported = true

// lockShared takes a shared lock on f, which the session's shell and its
// jobs inherit, so the folder stays while any of them runs.
func lockShared(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH)
}

// lockEdit waits for the exclusive lock at path and returns its release.
func lockEdit(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// unheld reports whether no process holds the lock at path, or there is no
// lock file.
func unheld(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

// runSessionShell runs the shell at path in this terminal and waits. The
// lock becomes its descriptor 100, out of the way of the user's own
// redirections. SIGTERM and SIGHUP reach the shell as SIGHUP, which an
// interactive shell does not ignore; SIGINT and SIGQUIT come from the
// terminal, which delivers them to the shell itself.
func runSessionShell(path string, argv, env []string, lock *os.File) error {
	extra := make([]*os.File, 98)
	extra[97] = lock
	cmd := &exec.Cmd{Path: path, Args: argv, Env: env, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, ExtraFiles: extra}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return err
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for s := range signals {
			if s == syscall.SIGTERM || s == syscall.SIGHUP {
				cmd.Process.Signal(syscall.SIGHUP)
			}
		}
	})
	err := cmd.Wait()
	signal.Stop(signals)
	close(signals)
	wg.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		status := exit.Sys().(syscall.WaitStatus)
		if status.Signaled() {
			return exitStatus(128 + int(status.Signal()))
		}
		return exitStatus(status.ExitStatus())
	}
	return err
}
