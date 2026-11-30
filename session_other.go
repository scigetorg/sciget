//go:build !linux && !darwin

package main

import (
	"errors"
	"os"
)

const sessionsSupported = false

var errNoSessions = errors.New("host sessions need Linux or macOS")

func lockShared(f *os.File) error                                          { return errNoSessions }
func lockEdit(path string) (func(), error)                                 { return nil, errNoSessions }
func unheld(path string) bool                                              { return false }
func runSessionShell(path string, argv, env []string, lock *os.File) error { return errNoSessions }
