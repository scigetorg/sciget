//go:build linux || darwin

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// writeLocalCatalog writes a catalog JSON and an apps list with one
// container to a new folder and returns the catalog JSON's path.
func writeLocalCatalog(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "apps.json"), []byte(`{"fsl": {"apps": {"fsl 1": {"version": "1"}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "catalog.json")
	if err := os.WriteFile(path, []byte(testCatalogJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// closedWithin reports whether done is closed within d.
func closedWithin(done chan struct{}, d time.Duration) bool {
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func TestLockCatalogs(t *testing.T) {
	for _, tt := range []struct {
		name   string
		args   []string // run while the lock is held
		shared bool     // the holder has the shared lock, as a reader does
		cached bool     // the catalog is downloaded before
		wait   bool     // the command waits for the holder
	}{
		{name: "a reader waits for an exclusive holder", args: []string{"find", "fsl"}, cached: true, wait: true},
		{name: "readers do not block each other", args: []string{"find", "fsl"}, cached: true, shared: true},
		{name: "refresh, then reading for outdated modules, finishes", args: []string{"refresh"}, wait: true},
		{name: "catalog remove waits", args: []string{"catalog", "remove", "neuro"}, cached: true, wait: true},
		{name: "catalog use waits", args: []string{"catalog", "use", "neuro"}, wait: true},
		{name: "catalog unuse waits", args: []string{"catalog", "unuse", "neuro"}, wait: true},
		{name: "catalog add --force-update waits", args: []string{"catalog", "add", "--force-update", "neuro", "<other>"},
			cached: true, wait: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cat := catalog{Name: "neuro", URL: writeLocalCatalog(t), Use: true}
			cacheDir := registerCatalog(t, cat)
			if tt.cached {
				var out bytes.Buffer
				if code := run([]string{"refresh"}, &out, &out); code != 0 {
					t.Fatalf("refresh exited %d: %s", code, out.String())
				}
			}
			args := append([]string(nil), tt.args...)
			for i, a := range args {
				if a == "<other>" {
					args[i] = writeLocalCatalog(t)
				}
			}

			var unlock func()
			if tt.shared {
				unlock = lockCacheShared(filepath.Join(cacheDir, "catalogs.lock"))
			} else {
				var err error
				if unlock, err = lockCatalogs(cacheDir); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan struct{})
			var out bytes.Buffer
			var code int
			var wg sync.WaitGroup
			wg.Go(func() {
				code = run(args, &out, &out)
				close(done)
			})
			// Long enough that a command that does not wait finishes even on
			// a loaded machine; short for one that must wait.
			limit := 5 * time.Second
			if tt.wait {
				limit = 100 * time.Millisecond
			}
			if waited := !closedWithin(done, limit); waited != tt.wait {
				t.Errorf("waited for the holder = %v, want %v", waited, tt.wait)
			}
			unlock()
			if !closedWithin(done, 5*time.Second) {
				t.Fatal("still running after the lock was released")
			}
			wg.Wait()
			if code != 0 {
				t.Errorf("exited %d: %s", code, out.String())
			}
		})
	}
}

func TestRefreshCatalogLock(t *testing.T) {
	for _, tt := range []struct {
		name        string
		remove      bool // the catalog is removed during the download
		wantChanged bool
	}{
		{name: "no lock is held while downloading", wantChanged: true},
		{name: "a catalog removed during the download is not written back", remove: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cat := catalog{Name: "neuro", URL: writeLocalCatalog(t), Use: true}
			cacheDir := registerCatalog(t, cat)
			read := onceReader(nil, maxSize)
			first := true
			during := func(link string, saved *linkFile) (linkFile, error) {
				if first {
					first = false
					// In another goroutine, so a lock held here fails the test
					// instead of hanging it.
					done := make(chan struct{})
					var wg sync.WaitGroup
					wg.Go(func() {
						if tt.remove {
							if err := removeCatalog(io.Discard, cat.Name, false); err != nil {
								t.Error(err)
							}
						} else if unlock, err := lockCatalogs(cacheDir); err == nil {
							unlock()
						} else {
							t.Error(err)
						}
						close(done)
					})
					if !closedWithin(done, 5*time.Second) {
						t.Fatal("the catalog cache was locked during the download")
					}
					wg.Wait()
				}
				return read(link, saved)
			}
			changed, _, err := refreshCatalog(during, cat, cacheDir, time.Now())
			if err != nil || changed != tt.wantChanged {
				t.Errorf("changed, error = %v, %v; want %v, nil", changed, err, tt.wantChanged)
			}
			if _, err := os.Stat(cat.dir(cacheDir)); (err == nil) != tt.wantChanged {
				t.Errorf("catalog folder: %v, want it to exist %v", err, tt.wantChanged)
			}
		})
	}
}
