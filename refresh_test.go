package main

import (
	"cmp"
	"compress/gzip"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// maxSize is the catalog size limit the refresh tests pass.
const maxSize = 1024

func TestRefreshCatalog(t *testing.T) {
	const apps = `{"fsl": {"apps": {"fsl 6.0.3": {"version": "20200905"}}}}`
	const other = `{"fsl": {"apps": {"fsl 6.0.4": {"version": "20210101"}}}}`
	const domains = `{"schemaVersion": 1, "domains": {"bad": 5, "neuro": {"appJsonUrl": "apps.json", "downloadUrls": ["https://example.org/{file}"], "registry": "x"}, "soon": {"registry": "y"}}}`
	const neuroJSON = `{"appJsonUrl":"apps.json","downloadUrls":["https://example.org/{file}"],"registry":"x","schemaVersion":1}`
	const moduleJSON = `{"schemaVersion": 2, "init": "/cvmfs/software.eessi.io/versions/2025.06/init/lmod/bash", "appJsonUrl": "apps.json"}`
	const moduleApps = `[{"name": "gromacs", "version": "2025.2", "modules": ["EESSI/2025.06", "GROMACS/2025.2-foss-2025a"]}]`
	tests := []struct {
		name        string
		catalogJSON string // served at /catalog.json; testCatalogJSON when empty
		domain      string // the catalog's domain
		dir         string // the catalog's share (--dir)
		badApps     bool   // with catalogJSON, the apps list is fetched and then refused
		appsDir     bool   // apps.json is a folder, so replacing it fails
		jsonDir     bool   // catalog.json is a folder, so the first write fails
		marker      bool   // an incomplete marker is left from before
		newer       bool   // a refresh that started later wrote the copy
		wantJSON    string // catalog.json afterwards, when set
		existing    string // apps.json before the refresh; no file when empty
		oldJSON     string // catalog.json before the refresh, with existing; the served one when empty
		blocked     bool   // the directory is read-only, so apps.json cannot be replaced
		urlBlocked  bool   // url is a directory, so writing it fails
		status      int    // the server's status; 200 when zero
		body        string
		gzip        bool // the server compresses the body
		short       bool // the server promises more bytes than it sends
		large       bool // the server sends one byte more than maxSize
		closed      bool // the server is gone before the request
		wantChanged bool
		wantEmpty   bool   // an empty catalog, so apps.json is never asked for
		want        string // apps.json afterwards
		wantErr     string
	}{
		{name: "first refresh", body: apps, wantChanged: true, want: apps},
		{name: "same catalog, so only url is written", existing: apps, body: apps, want: apps},
		{name: "different catalog", existing: apps, body: other, wantChanged: true, want: other},
		{name: "damaged local copy is replaced", existing: "{}", body: apps, wantChanged: true,
			want: apps},
		{name: "compressed", body: apps, gzip: true, wantChanged: true, want: apps},
		{name: "not found", existing: apps, status: http.StatusNotFound, want: apps,
			wantErr: "returned 404 Not Found"},
		{name: "server error", existing: apps, status: http.StatusInternalServerError, want: apps,
			wantErr: "returned 500 Internal Server Error"},
		{name: "not modified", existing: apps, status: http.StatusNotModified, want: apps,
			wantErr: "returned 304 Not Modified"},
		{name: "invalid JSON", existing: apps, body: "{", want: apps,
			wantErr: "downloaded catalog is invalid: unexpected end of JSON input"},
		{name: "no containers", existing: apps, body: "{}", want: apps,
			wantErr: "downloaded catalog is invalid: no containers"},
		{name: "write fails", existing: apps, body: other, blocked: true, want: apps,
			wantErr: "writing catalog: "},
		{name: "url write fails", existing: apps, body: other, urlBlocked: true, want: apps,
			wantErr: "writing catalog: "},
		{name: "larger than the cap", existing: apps, large: true, want: apps,
			wantErr: "is larger than max_catalog_size (1024 bytes)"},
		{name: "body cut short", existing: apps, body: apps, short: true, want: apps,
			wantErr: "downloading catalog: unexpected EOF"},
		{name: "server gone", existing: apps, closed: true, want: apps,
			wantErr: "downloading catalog: Get "},
		{name: "a domain of a domains file", catalogJSON: domains, domain: "neuro", body: apps,
			wantChanged: true, want: apps, wantJSON: neuroJSON},
		{name: "a domain gone from the file", catalogJSON: domains, domain: "eeg", existing: apps, body: other,
			want: apps, wantErr: `domain "eeg" is no longer in http://`},
		{name: "a domain that is not an object", catalogJSON: domains, domain: "bad", existing: apps, body: other,
			want: apps, wantErr: "is not a valid catalog JSON: json: cannot unmarshal number"},
		{name: "an invalid catalog JSON", catalogJSON: `{"appJsonUrl": "apps.json"}`, existing: apps, body: other,
			want: apps, wantErr: "is not a valid catalog JSON: schemaVersion must be 1"},
		{name: "a domains file with no domain", catalogJSON: domains, existing: apps, body: other,
			want: apps, wantErr: "is a domains file; run 'sciget catalog add' again for it"},
		{name: "an empty catalog", catalogJSON: `{"schemaVersion": 1}`, wantChanged: true, wantEmpty: true,
			want: "{}", wantJSON: `{"schemaVersion": 1}`},
		{name: "an empty appJsonUrl", catalogJSON: `{"schemaVersion": 1, "appJsonUrl": ""}`, wantChanged: true,
			wantEmpty: true, want: "{}"},
		{name: "a null appJsonUrl", catalogJSON: `{"schemaVersion": 1, "appJsonUrl": null}`, wantChanged: true,
			wantEmpty: true, want: "{}"},
		{name: "a catalog emptied", catalogJSON: `{"schemaVersion": 1}`, existing: apps, wantChanged: true,
			wantEmpty: true, want: "{}"},
		{name: "an empty catalog gains an apps list", existing: "{}", oldJSON: `{"schemaVersion": 1}`, body: apps,
			wantChanged: true, want: apps, wantJSON: testCatalogJSON},
		{name: "an empty domain", catalogJSON: domains, domain: "soon", wantChanged: true, wantEmpty: true,
			want: "{}", wantJSON: `{"registry":"y","schemaVersion":1}`},
		{name: "a module catalog", catalogJSON: moduleJSON, body: moduleApps, wantChanged: true, want: moduleApps, wantJSON: moduleJSON},
		{name: "a module catalog with a container apps list", catalogJSON: moduleJSON, existing: moduleApps, body: apps, badApps: true,
			want: moduleApps, wantErr: "downloaded catalog is invalid: json: cannot unmarshal object"},
		{name: "a module catalog with no entries", catalogJSON: moduleJSON, existing: moduleApps, body: "[]", badApps: true,
			want: moduleApps, wantErr: "downloaded catalog is invalid: the apps list of a module catalog must be a JSON array of entries"},
		{name: "a module catalog with a share", catalogJSON: moduleJSON, dir: "/srv/share", existing: moduleApps, body: moduleApps,
			want: moduleApps, wantErr: "is a module catalog, which has no share; add it again without --dir"},
		{name: "catalog.json is written before apps.json", catalogJSON: moduleJSON, body: moduleApps, appsDir: true,
			wantJSON: moduleJSON, wantErr: "writing catalog: "},
		{name: "a failed first write leaves no marker", body: apps, jsonDir: true, wantErr: "writing catalog: "},
		{name: "an up-to-date refresh clears an old marker", existing: apps, body: apps, marker: true, want: apps},
		{name: "a later refresh's copy is kept", existing: apps, body: other, newer: true, want: apps},
		{name: "a catalog that becomes a module catalog", catalogJSON: moduleJSON, existing: apps, oldJSON: testCatalogJSON,
			body: moduleApps, wantChanged: true, want: moduleApps, wantJSON: moduleJSON},
		{name: "an empty catalog with a bad mirror", catalogJSON: `{"schemaVersion": 1, "downloadUrls": ["https://a.example/"]}`,
			existing: apps, want: apps, wantErr: "must contain {file} exactly once"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests []*http.Request
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/catalog.json" {
					w.Write([]byte(cmp.Or(tt.catalogJSON, testCatalogJSON)))
					return
				}
				requests = append(requests, r)
				switch {
				case tt.status != 0:
					w.WriteHeader(tt.status)
				case tt.gzip:
					w.Header().Set("Content-Encoding", "gzip")
					zw := gzip.NewWriter(w)
					zw.Write([]byte(tt.body))
					zw.Close()
				case tt.large:
					w.Write(make([]byte, maxSize+1))
				case tt.short:
					w.Header().Set("Content-Length", "1000")
					w.Write([]byte(tt.body))
				default:
					w.Write([]byte(tt.body))
				}
			}))
			defer srv.Close()
			if tt.closed {
				srv.Close()
			}

			catalogURL := srv.URL + "/catalog.json"
			cat := catalog{Name: "neuro", URL: catalogURL, Domain: tt.domain, Dir: tt.dir, Use: true}
			cacheDir := registerCatalog(t, cat)
			dir := cat.dir(cacheDir)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "apps.json")
			old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			jsonPath := filepath.Join(dir, "catalog.json")
			if tt.existing != "" {
				if err := os.WriteFile(path, []byte(tt.existing), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(jsonPath, []byte(cmp.Or(tt.oldJSON, tt.catalogJSON, testCatalogJSON)), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			urlPath := filepath.Join(dir, "url")
			if tt.blocked {
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("needs a directory the test cannot write to")
				}
				// url already exists, so only the new apps.json fails.
				if err := os.WriteFile(urlPath, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0o555); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(dir, 0o755) })
			}
			if tt.urlBlocked {
				if err := os.Mkdir(urlPath, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			if tt.appsDir {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tt.jsonDir {
				if err := os.Mkdir(jsonPath, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tt.marker {
				if err := os.WriteFile(filepath.Join(dir, "incomplete"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.newer {
				later := time.Now().Add(time.Hour)
				if err := os.WriteFile(urlPath, []byte(catalogURL+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(urlPath, later, later); err != nil {
					t.Fatal(err)
				}
			}
			changed, empty, err := refreshCatalog(onceReader(srv.Client(), maxSize), cat, cacheDir, time.Now())
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				if tt.status != 0 && (err == nil || !strings.Contains(err.Error(), srv.URL+"/apps.json")) {
					t.Errorf("error = %v, want it to name %s", err, srv.URL+"/apps.json")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			// The marker stays only after a write that failed past it.
			if _, err := os.Stat(filepath.Join(dir, "incomplete")); (err == nil) != tt.appsDir {
				t.Errorf("incomplete marker: %v, want it %v", err, tt.appsDir)
			}
			if tt.appsDir {
				// apps.json could not be replaced, but catalog.json was first.
				if data, err := os.ReadFile(jsonPath); err != nil || string(data) != tt.wantJSON {
					t.Errorf("catalog.json = %q, %v, want %q", data, err, tt.wantJSON)
				}
				return
			}
			if tt.jsonDir {
				return
			}
			if changed != tt.wantChanged || empty != tt.wantEmpty {
				t.Errorf("changed, empty = %v, %v, want %v, %v", changed, empty, tt.wantChanged, tt.wantEmpty)
			}
			// url is written once the download validates, before apps.json.
			urlData, urlErr := os.ReadFile(urlPath)
			switch {
			case tt.urlBlocked:
			case tt.wantErr == "" || tt.blocked:
				if string(urlData) != catalogURL+"\n" {
					t.Errorf("url = %q, %v, want %q", urlData, urlErr, catalogURL+"\n")
				}
			case !errors.Is(urlErr, os.ErrNotExist):
				t.Errorf("url written after a failed download: %q, %v", urlData, urlErr)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tt.want {
				t.Errorf("apps.json = %q, want %q", data, tt.want)
			}
			if tt.existing != "" && !tt.wantChanged {
				if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
					t.Errorf("apps.json rewritten: %v", err)
				}
			}
			if tt.wantJSON != "" {
				if data, err := os.ReadFile(jsonPath); err != nil || string(data) != tt.wantJSON {
					t.Errorf("catalog.json = %q, %v, want %q", data, err, tt.wantJSON)
				}
			}
			if info, err := os.Stat(jsonPath); tt.wantChanged && runtime.GOOS != "windows" && (err != nil || info.Mode().Perm() != 0o600) {
				t.Errorf("catalog.json mode = %v, %v, want 0600", info, err)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "*.incomplete")); len(left) > 0 {
				t.Errorf("temporary files left behind: %v", left)
			}
			if tt.wantChanged {

				// A second refresh must see what the first wrote as the same catalog.
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
				changed, _, err := refreshCatalog(onceReader(srv.Client(), maxSize), cat, cacheDir, time.Now())
				if err != nil || changed {
					t.Errorf("second refresh: changed = %v, error = %v, want no change", changed, err)
				}
				if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
					t.Errorf("second refresh rewrote apps.json: %v", err)
				}
			}
			wantRequests := 1
			switch {
			case tt.badApps:
			case tt.closed, tt.wantEmpty, tt.catalogJSON != "" && tt.wantErr != "": // apps.json is never asked for
				wantRequests = 0
			case tt.wantChanged:
				wantRequests = 2 // the second refresh above
			}
			if len(requests) != wantRequests {
				t.Errorf("server saw %d requests, want %d", len(requests), wantRequests)
			}
			for _, r := range requests {
				if ua := r.Header.Get("User-Agent"); ua != "sciget/dev" {
					t.Errorf("User-Agent = %q, want sciget/dev", ua)
				}
				for _, h := range []string{"If-None-Match", "If-Modified-Since"} {
					if v := r.Header.Get(h); v != "" {
						t.Errorf("%s = %q, want none", h, v)
					}
				}
			}
		})
	}
}

// registerCatalog points SCIGET_CONFIG at a new config whose cache folder
// is a temporary one, lists the catalogs in catalogs.json beside it, and
// returns the cache folder.
func registerCatalog(t *testing.T, catalogs ...catalog) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv("SCIGET_CONFIG", filepath.Join(base, "config.json"))
	cacheDir := filepath.Join(base, "cache")
	if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{"cache_dir": cacheDir}); err != nil {
		t.Fatal(err)
	}
	path, err := catalogListPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCatalogList(path, catalogs, false); err != nil {
		t.Fatal(err)
	}
	return cacheDir
}

// A refresh sends the ETag of each file whose copy is intact, and keeps the
// copy when the server says it has not changed.
func TestRefreshCatalogETag(t *testing.T) {
	const apps = `{"fsl": {"apps": {"fsl 6.0.3": {"version": "20200905"}}}}`
	const newApps = `{"fsl": {"apps": {"fsl 6.0.4": {"version": "20210101"}}}}`
	files := map[string]string{"/catalog.json": testCatalogJSON, "/apps.json": apps}
	etag := func(path string) string { return `"` + sha256Text([]byte(files[path])) + `"` }
	var got []string // each request's path and status
	badETag := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := cmp.Or(badETag, etag(r.URL.Path))
		w.Header().Set("ETag", tag)
		status := http.StatusOK
		if r.Header.Get("If-None-Match") == tag {
			status = http.StatusNotModified
		}
		got = append(got, r.URL.Path+" "+strconv.Itoa(status))
		w.WriteHeader(status)
		if status == http.StatusOK {
			w.Write([]byte(files[r.URL.Path]))
		}
	}))
	defer srv.Close()
	cat := catalog{Name: "neuro", URL: srv.URL + "/catalog.json", Use: true}
	cacheDir := registerCatalog(t, cat)
	dir := cat.dir(cacheDir)
	step := func(name string, wantChanged bool, wantApps string, want ...string) {
		t.Helper()
		got = nil
		results, err := refreshCatalogs()
		if err != nil || len(results) != 1 || results[0].err != nil {
			t.Fatalf("%s: %+v, %v", name, results, err)
		}
		if results[0].changed != wantChanged || !slices.Equal(got, want) {
			t.Errorf("%s: changed %v, requests %q; want %v, %q", name, results[0].changed, got, wantChanged, want)
		}
		if data, err := os.ReadFile(filepath.Join(dir, "apps.json")); err != nil || string(data) != wantApps {
			t.Errorf("%s: apps.json = %q, %v, want %q", name, data, err, wantApps)
		}
	}
	step("first", true, apps, "/catalog.json 200", "/apps.json 200")
	if info, err := os.Stat(filepath.Join(dir, etagsFile)); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("%s: %v, %v, want mode 0600", etagsFile, info, err)
	}
	step("nothing new", false, apps, "/catalog.json 304", "/apps.json 304")
	files["/apps.json"] = newApps
	step("a new apps list", true, newApps, "/catalog.json 304", "/apps.json 200")
	if err := os.WriteFile(filepath.Join(dir, "apps.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	step("a damaged copy", true, newApps, "/catalog.json 304", "/apps.json 200")
	if err := os.WriteFile(filepath.Join(dir, etagsFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	step("damaged ETags", false, newApps, "/catalog.json 200", "/apps.json 200")
	badETag = "not quoted"
	step("ETags that are not valid are still tried once", false, newApps, "/catalog.json 200", "/apps.json 200")
	if _, err := os.Stat(filepath.Join(dir, etagsFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s was kept with nothing valid in it: %v", etagsFile, err)
	}
	step("and never sent", false, newApps, "/catalog.json 200", "/apps.json 200")
}

// Catalogs are refreshed at the same time, up to parallelRefreshes, and
// reported in catalog order; those of one domains file share its download.
func TestRefreshCatalogsParallel(t *testing.T) {
	const n = 2 * parallelRefreshes
	var mu sync.Mutex
	active, most, domainGets := 0, 0, 0
	full := make(chan struct{}) // closed once parallelRefreshes requests overlap
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/domains.json" {
			mu.Lock()
			domainGets++
			mu.Unlock()
			var domains []string
			for i := range n {
				domains = append(domains, fmt.Sprintf(`"d%d": {"appJsonUrl": "%d/apps.json"}`, i, i))
			}
			fmt.Fprintf(w, `{"schemaVersion": 1, "domains": {%s}}`, strings.Join(domains, ","))
			return
		}
		mu.Lock()
		active++
		if most = max(most, active); active == parallelRefreshes {
			select {
			case <-full:
			default:
				close(full)
			}
		}
		mu.Unlock()
		select {
		case <-full:
		case <-time.After(5 * time.Second):
		}
		mu.Lock()
		active--
		mu.Unlock()
		if r.URL.Path == "/2/apps.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"fsl": {"apps": {"fsl 6.0.3": {"version": "20200905"}}}}`)
	}))
	defer srv.Close()
	var cats []catalog
	for i := range n {
		cats = append(cats, catalog{Name: fmt.Sprintf("c%d", i), URL: srv.URL + "/domains.json", Domain: fmt.Sprintf("d%d", i), Use: true})
	}
	cacheDir := registerCatalog(t, cats...)
	results, err := refreshCatalogs()
	if err != nil || len(results) != n {
		t.Fatalf("got %d results, %v; want %d", len(results), err, n)
	}
	for i, r := range results {
		if failed := i == 2; r.name != cats[i].Name || (r.err != nil) != failed || r.changed == failed {
			t.Errorf("result %d = %+v", i, r)
		}
		if _, err := os.Stat(filepath.Join(cats[i].dir(cacheDir), "apps.json")); (err == nil) != (i != 2) {
			t.Errorf("%s: apps.json: %v", cats[i].Name, err)
		}
	}
	if most != parallelRefreshes {
		t.Errorf("at most %d requests at once, want %d", most, parallelRefreshes)
	}
	if domainGets != 1 {
		t.Errorf("the domains file was downloaded %d times, want once", domainGets)
	}
}
