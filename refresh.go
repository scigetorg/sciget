package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/spf13/cobra"
)

func newRefreshCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "refresh",
		Short: "Download the latest catalogs in use",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			results, err := refreshCatalogs()
			if err != nil {
				return err
			}
			var failures []error
			for _, r := range results {
				if r.err != nil {
					failures = append(failures, fmt.Errorf("catalog %q: %w", r.name, r.err))
					continue
				}
				result := "is up to date."
				if r.changed {
					result = "updated."
				}
				if r.empty {
					result += " It has no apps list yet."
				}
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Catalog %q %s\n", r.name, result); err != nil {
					return err
				}
			}
			if len(failures) > 0 {
				return errors.Join(failures...)
			}
			cfg, err := readConfig()
			if err != nil {
				return err
			}
			outdated, err := outdatedModules(cfg)
			if err != nil {
				return err
			}
			for _, c := range outdated {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Module %s is from an older build; to update it, run: %s\n",
					printable(c.name()), shellJoin([]string{"sciget", "install", "--catalog", c.catalog, c.name()})); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// refreshResult is one catalog's refresh: whether its copy changed and
// whether it is an empty catalog, or why it failed.
type refreshResult struct {
	name    string
	changed bool
	empty   bool
	err     error
}

// refreshCatalogs downloads every catalog in use, in order, with a
// client of network_timeout_seconds. One catalog failing does not stop
// the others. sciget refresh and the TUI both use it.
func refreshCatalogs() ([]refreshResult, error) {
	cfg, err := readConfig()
	if err != nil {
		return nil, err
	}
	cacheDir, _, err := cfg.get("cache_dir")
	if err != nil {
		return nil, err
	}
	unlock := lockCacheShared(filepath.Join(cacheDir, "catalogs.lock"))
	_, used, err := usedCatalogs()
	unlock()
	if err != nil {
		return nil, err
	}
	maxSize, err := cfg.getNumber("max_catalog_size")
	if err != nil {
		return nil, err
	}
	client, err := newHTTPClient(cfg)
	if err != nil {
		return nil, err
	}
	client.CheckRedirect = httpsOnly // as the catalog URL itself must be
	read := onceReader(client, maxSize)
	started := time.Now() // before the first download, which read may reuse
	var results []refreshResult
	for _, cat := range used {
		changed, empty, err := refreshCatalog(read, cat, cacheDir, started)
		results = append(results, refreshResult{name: cat.Name, changed: changed, empty: empty, err: err})
	}
	return results, nil
}

// newHTTPClient returns a client whose requests time out after
// network_timeout_seconds in total.
func newHTTPClient(cfg config) (*http.Client, error) {
	seconds, err := cfg.getNumber("network_timeout_seconds")
	if err != nil {
		return nil, err
	}
	return &http.Client{Timeout: time.Duration(seconds) * time.Second}, nil
}

// refreshCatalog reads cat's catalog JSON with read (taking its domain
// from a domains file), then its apps list, and if either differs from the
// copy in cat's folder in cacheDir, replaces it there: catalog.json, then
// apps.json. An empty catalog's apps list is {}. It reports whether it
// replaced either and whether the catalog is empty. A failed download
// leaves the copy as it was; a failed write after a file was replaced
// leaves an incomplete marker until a refresh succeeds. Each success also
// writes the URL to the folder's url file, dated started, when the
// downloads began. It writes under the catalog cache lock, and not at all
// once no catalog listed keeps its copy in that folder, or when a refresh
// that started later has written it.
func refreshCatalog(read func(link string) ([]byte, string, error), cat catalog, cacheDir string, started time.Time) (changed, empty bool, err error) {
	data, base, err := read(cat.URL)
	if err != nil {
		return false, false, err
	}
	if cat.Domain == "" && isDomainsFile(data) {
		return false, false, fmt.Errorf("%s is a domains file; run 'sciget catalog add' again for it", cat.URL)
	}
	if cat.Domain != "" {
		parts, err := splitDomains(data)
		if err != nil {
			return false, false, fmt.Errorf("%s is not a valid domains file: %w", cat.URL, err)
		}
		var ok bool
		if data, ok = parts[cat.Domain]; !ok {
			return false, false, fmt.Errorf("domain %q is no longer in %s", cat.Domain, cat.URL)
		}
	}
	cj, appsLink, err := checkCatalogJSON(data, base)
	if err != nil {
		return false, false, fmt.Errorf("%s is not a valid catalog JSON: %w", cat.URL, err)
	}
	if cj.Init != "" && cat.Dir != "" {
		return false, false, fmt.Errorf("%s is a module catalog, which has no share; add it again without --dir", cat.URL)
	}
	empty = appsLink == ""
	apps := []byte("{}")
	if !empty {
		if apps, _, err = read(appsLink); err != nil {
			return false, false, err
		}
		var containers []container
		if cj.Init != "" {
			containers, err = parseModuleCatalog(apps)
		} else {
			// The architecture does not matter for checking.
			containers, err = parseCatalog(apps, archRule{})
		}
		if err == nil && len(containers) == 0 {
			err = errors.New("no containers")
		}
		if err != nil {
			return false, false, fmt.Errorf("downloaded catalog is invalid: %w", err)
		}
	}

	unlock, err := lockCatalogs(cacheDir)
	if err != nil {
		return false, false, err
	}
	defer unlock()
	_, catalogs, err := readCatalogs()
	if err != nil {
		return false, false, err
	}
	dir := cat.dir(cacheDir)
	if !slices.ContainsFunc(catalogs, func(c catalog) bool { return c.URL != "" && c.dir(cacheDir) == dir }) {
		return false, empty, nil // removed during the download
	}
	urlFile := filepath.Join(dir, "url")
	if info, err := os.Stat(urlFile); err == nil && info.ModTime().After(started) {
		return false, empty, nil // a later refresh's data is newer
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, false, fmt.Errorf("writing catalog: %w", err)
	}
	// 0o600, as catalogs.json: a query string may carry a token.
	if err := os.WriteFile(urlFile, []byte(cat.URL+"\n"), 0o600); err != nil {
		return false, false, fmt.Errorf("writing catalog: %w", err)
	}
	if err := os.Chtimes(urlFile, started, started); err != nil {
		return false, false, fmt.Errorf("writing catalog: %w", err)
	}
	// The two files are not replaced as one: if the second write fails, the
	// marker stays and the next refresh puts it right. The catalog JSON goes
	// first, since it says how to read the apps list.
	marker := filepath.Join(dir, "incomplete")
	_, err = os.Stat(marker)
	hadMarker := err == nil
	for _, file := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{{"catalog.json", data, 0o600}, {"apps.json", apps, 0o644}} {
		path := filepath.Join(dir, file.name)
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, file.data) {
			continue
		}
		if !changed {
			if err := os.WriteFile(marker, nil, 0o600); err != nil {
				return false, empty, fmt.Errorf("writing catalog: %w", err)
			}
		}
		if err := writeCatalog(path, file.data, file.mode); err != nil {
			if !changed && !hadMarker {
				os.Remove(marker) // nothing was replaced
			}
			return changed, empty, fmt.Errorf("writing catalog: %w", err)
		}
		changed = true
	}
	if err := os.Remove(marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return changed, empty, fmt.Errorf("writing catalog: %w", err)
	}
	return changed, empty, nil
}

// downloadCatalog returns the body of a GET of catalogURL, which must
// answer 200 with at most maxSize bytes, so a catalog URL that names some
// other, larger file fails before it fills memory. It also returns the URL
// the body came from, after any redirects.
func downloadCatalog(client *http.Client, catalogURL string, maxSize int64) ([]byte, string, error) {
	req, err := http.NewRequest(http.MethodGet, catalogURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("downloading catalog: %w", err)
	}
	req.Header.Set("User-Agent", "sciget/"+version)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("downloading catalog: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("downloading catalog: %s returned %s", catalogURL, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return nil, "", fmt.Errorf("downloading catalog: %w", err)
	}
	if int64(len(data)) > maxSize {
		return nil, "", fmt.Errorf("downloading catalog: %s is larger than max_catalog_size (%d bytes)",
			catalogURL, maxSize)
	}
	return data, resp.Request.URL.String(), nil
}

// writeCatalog writes data, with mode, to a new temporary file beside path
// and renames it to path, so readers see the old file or the new one, never a
// partial write, and two refreshes at once never share a file. The
// directory must exist.
func writeCatalog(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.incomplete")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}
