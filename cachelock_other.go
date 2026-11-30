//go:build !linux && !darwin

package main

func lockCacheShared(path string) func()             { return func() {} }
func lockCacheExclusive(path string) (func(), error) { return func() {}, nil }
