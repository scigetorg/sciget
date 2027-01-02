package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPullContainer(t *testing.T) {
	const good, bad = "a good image", "a bad image"
	goodSum := fmt.Sprintf("%x", sha256.Sum256([]byte(good)))
	refused := []string{"not downloading fsl/6.0.3", `catalog "neuro" publishes no SHA-256`,
		"sciget config set require_checksum false"}
	// source is one download server: it serves body, or status if set.
	type source struct {
		body   string
		status int
	}
	tests := []struct {
		name        string
		sources     []source
		inStore     bool   // the container is already in the store
		olderBuild  bool   // an older build of it is in the store
		apptainer   string // apptainer_path; the fake script when empty
		warnMissing bool
		require     bool   // require_checksum
		sha256      string // the catalog's SHA-256 of the image
		want        string // the pulled file's content; nothing pulled when empty
		wantWarn    bool
		wantErr     []string
		wantGets    int // GET requests across all sources
		noRequests  bool
	}{
		{name: "pull", sources: []source{{body: good}}, want: good, wantGets: 1},
		{name: "first source missing", sources: []source{{status: http.StatusNotFound}, {body: good}}, want: good, wantGets: 1},
		{name: "Apptainer cannot open the first", sources: []source{{body: bad}, {body: good}}, want: good, wantGets: 2},
		{name: "already in the store", sources: []source{{body: good}}, inStore: true},
		{name: "an older build is still pulled", sources: []source{{body: good}}, olderBuild: true, want: good, wantGets: 1},
		{name: "warning when asked", sources: []source{{body: good}}, warnMissing: true, want: good, wantWarn: true, wantGets: 1},
		{name: "required checksum, matching", sources: []source{{body: good}}, require: true, sha256: goodSum, want: good, wantGets: 1},
		{name: "required checksum, not matching", sources: []source{{body: good}}, require: true, sha256: strings.Repeat("0", 64),
			wantErr: []string{"SHA-256 does not match"}, wantGets: 1},
		{name: "required checksum, none published", sources: []source{{body: good}}, require: true,
			wantErr: refused, noRequests: true},
		{name: "required checksum, none for the newer build", sources: []source{{body: good}}, require: true, olderBuild: true,
			wantErr: refused, noRequests: true},
		{name: "required checksum, refused before Apptainer is looked for", sources: []source{{body: good}}, require: true,
			apptainer: "no-such-apptainer", wantErr: refused, noRequests: true},
		{name: "required checksum, already in the store", sources: []source{{body: good}}, require: true, inStore: true,
			noRequests: true},
		{name: "every source fails", sources: []source{{status: http.StatusNotFound}, {body: bad}},
			wantErr: []string{"could not download fsl/6.0.3:", "404", "apptainer cannot open the download", "not a SIF"}, wantGets: 1},
		{name: "no Apptainer", sources: []source{{body: good}}, apptainer: "no-such-apptainer",
			wantErr: []string{"apptainer not found"}},
		{name: "no mirrors, before no Apptainer", apptainer: "no-such-apptainer",
			wantErr: []string{`catalog "neuro" has no download mirrors`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, store := localCatalog(t)
			gets, requests := 0, 0
			var urls []string
			for _, s := range tt.sources {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests++
					if r.URL.Path != "/fsl_6.0.3_20200905.simg" || s.status != 0 {
						w.WriteHeader(max(s.status, http.StatusNotFound))
						return
					}
					w.Header().Set("Content-Length", strconv.Itoa(len(s.body)))
					if r.Method == http.MethodGet {
						gets++
						w.Write([]byte(s.body))
					}
				}))
				defer srv.Close()
				urls = append(urls, srv.URL+"/{file}")
			}
			// The fake Apptainer opens only images that start with "a good".
			apptainer := tt.apptainer
			if apptainer == "" {
				apptainer = filepath.Join(t.TempDir(), "apptainer")
				script := "#!/bin/sh\n" +
					`[ "$1 $2" = "--silent exec" ] || exit 2; shift 2; [ "$1" = --containall ] && shift` + "\n" +
					`[ "$1 $2 $4" = "--cleanenv --no-home /bin/true" ] || exit 2` + "\n" +
					`case "$(head -c 6 "$3")" in "a good") exit 0;; esac` + "\n" +
					"echo 'FATAL: not a SIF' >&2; exit 1\n"
				if err := os.WriteFile(apptainer, []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			base := filepath.Dir(store)
			if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{
				"cache_dir": filepath.Join(base, "cache"), "container_dir": store,
				"apptainer_path":        apptainer,
				"warn_missing_checksum": strconv.FormatBool(tt.warnMissing),
				"require_checksum":      strconv.FormatBool(tt.require),
			}); err != nil {
				t.Fatal(err)
			}
			cfg, err := readConfig()
			if err != nil {
				t.Fatal(err)
			}
			layout, _, _ := cfg.get("container_layout")
			var existing string
			if tt.inStore {
				existing = makeContainerPath(t, store, layout, c, false)
			}
			if tt.olderBuild {
				older := c
				older.buildDate = "20190101"
				makeContainerPath(t, store, layout, older, false)
			}

			var warnings []string
			c.mirrors = urls
			c.published.sha256 = tt.sha256
			loc, downloaded, err := pullContainer(context.Background(), cfg, c, nil, func(s string) { warnings = append(warnings, s) })
			if tt.wantErr != nil {
				if err == nil {
					t.Fatal("no error")
				}
				for _, want := range tt.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("err = %q, want it to contain %q", err, want)
					}
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if gets != tt.wantGets {
				t.Errorf("GET requests = %d, want %d", gets, tt.wantGets)
			}
			if tt.noRequests && requests != 0 {
				t.Errorf("requests = %d, want none", requests)
			}
			if (len(warnings) > 0) != tt.wantWarn {
				t.Errorf("warnings = %q, want some: %v", warnings, tt.wantWarn)
			}
			switch {
			case tt.inStore:
				if downloaded || loc.path != existing {
					t.Errorf("got %+v, downloaded %v; want the existing %s", loc, downloaded, existing)
				}
			case tt.want != "":
				got, err := os.ReadFile(loc.path)
				if err != nil || string(got) != tt.want || !downloaded || loc.share != "" {
					t.Errorf("pulled %q (%v) at %+v, downloaded %v; want %q in the store", got, err, loc, downloaded, tt.want)
				}
				if found, err := locate(cfg, c); err != nil || found.path != loc.path {
					t.Errorf("locate = %+v, %v; want %s", found, err, loc.path)
				}
				if info, err := os.Stat(loc.path); err != nil || info.Mode().Perm() != 0o644 {
					t.Errorf("mode = %v, %v; want 0644", info.Mode(), err)
				}
			}
			leftovers, _ := filepath.Glob(filepath.Join(store, "*", "*.incomplete"))
			if len(leftovers) > 0 {
				t.Errorf("leftover files: %q", leftovers)
			}
		})
	}
}

func TestDownloadURLs(t *testing.T) {
	tests := []struct {
		name    string
		mirrors []string
		want    []string
		wantErr string
	}{
		{name: "each mirror", mirrors: []string{"https://a.example/c/{file}", "https://b.example/{file}?x=1"},
			want: []string{"https://a.example/c/fsl_6.0.3_20200905.simg", "https://b.example/fsl_6.0.3_20200905.simg?x=1"}},
		{name: "none", wantErr: `catalog "neuro" has no download mirrors`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := container{tool: "fsl", version: "6.0.3", image: "fsl_6.0.3", buildDate: "20200905", catalog: "neuro", mirrors: tt.mirrors}
			got, err := downloadURLs(c)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Errorf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAnswerPull(t *testing.T) {
	tests := []struct {
		line         string
		pull, always bool
	}{
		{line: "\n", pull: true, always: true},
		{line: "a\n", pull: true, always: true},
		{line: " Always \n", pull: true, always: true},
		{line: "y\n", pull: true},
		{line: "YES\n", pull: true},
		{line: "n\n"},
		{line: "maybe\n"},
	}
	for _, tt := range tests {
		if pull, always := answerPull(tt.line); pull != tt.pull || always != tt.always {
			t.Errorf("answerPull(%q) = %v, %v; want %v, %v", tt.line, pull, always, tt.pull, tt.always)
		}
	}
}

// failingReader fails every read.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("broken") }

func TestPullOnRun(t *testing.T) {
	const good = "a good image"
	tests := []struct {
		name        string
		auto        bool
		interactive bool
		in          io.Reader
		share       string // "missing" (the default), "present" or "none"
		noMirrors   bool   // the catalog has no download mirrors
		require     bool   // require_checksum, with none published
		wantPull    bool
		wantAuto    bool     // auto_pull in the file afterwards
		wantAsked   []string // in the question
		wantErr     string   // asks nothing and fails with this
	}{
		{name: "not interactive", in: strings.NewReader("\n")},
		{name: "auto_pull set", auto: true, wantPull: true, wantAuto: true},
		{name: "Enter means Always", interactive: true, in: strings.NewReader("\n"), wantPull: true, wantAuto: true,
			wantAsked: []string{"the neuro share", "is not mounted", "[y]es, [n]o, [A]lways (yes, saved as the default): "}},
		{name: "yes, once", interactive: true, in: strings.NewReader("y\n"), wantPull: true},
		{name: "no", interactive: true, in: strings.NewReader("n\n")},
		{name: "Ctrl-D", interactive: true, in: strings.NewReader("")},
		{name: "Ctrl-D after typing", interactive: true, in: strings.NewReader("a")},
		{name: "read error", interactive: true, in: failingReader{}},
		{name: "share present", interactive: true, in: strings.NewReader("n\n"), share: "present",
			wantAsked: []string{"is not on the neuro share", "and hasn't been downloaded", "check CVMFS first"}},
		{name: "no share", interactive: true, in: strings.NewReader("n\n"), share: "none",
			wantAsked: []string{"fsl/6.0.3 hasn't been downloaded.\n"}},
		{name: "no mirrors, so nothing to ask", interactive: true, in: strings.NewReader("y\n"), noMirrors: true,
			wantErr: `is not mounted. If it should be, fix CVMFS first. Catalog "neuro" has no download mirrors, so there is nothing to run`},
		{name: "no mirrors, with auto_pull set", auto: true, wantAuto: true, noMirrors: true,
			wantErr: `has no download mirrors, so there is nothing to run`},
		{name: "no mirrors, not interactive", noMirrors: true, wantErr: `has no download mirrors, so there is nothing to run`},
		{name: "required checksum, so nothing to ask", interactive: true, in: strings.NewReader("\n"), require: true,
			wantErr: "require_checksum is true"},
		{name: "required checksum, with auto_pull set", auto: true, wantAuto: true, require: true,
			wantErr: "require_checksum is true"},
		{name: "required checksum, not interactive", require: true, wantErr: "require_checksum is true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, cat, store := localCatalog(t)
			switch tt.share {
			case "present":
				if err := os.MkdirAll(cat.Dir, 0o755); err != nil {
					t.Fatal(err)
				}
			case "none":
				cat.Dir = ""
				path, _ := catalogListPath()
				if err := writeCatalogList(path, []catalog{cat}, false); err != nil {
					t.Fatal(err)
				}
			}
			gets := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", strconv.Itoa(len(good)))
				if r.Method == http.MethodGet {
					gets++
					w.Write([]byte(good))
				}
			}))
			defer srv.Close()
			apptainer := filepath.Join(t.TempDir(), "apptainer")
			if err := os.WriteFile(apptainer, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			path := os.Getenv("SCIGET_CONFIG")
			if err := writeConfig(path, map[string]string{
				"cache_dir": filepath.Join(filepath.Dir(store), "cache"), "container_dir": store,
				"apptainer_path":   apptainer,
				"auto_pull":        strconv.FormatBool(tt.auto),
				"require_checksum": strconv.FormatBool(tt.require),
			}); err != nil {
				t.Fatal(err)
			}
			cfg, err := readConfig()
			if err != nil {
				t.Fatal(err)
			}

			var stderr strings.Builder
			c.mirrors = []string{srv.URL + "/{file}"}
			if tt.noMirrors {
				c.mirrors = nil
			}
			loc, err := pullOnRun(cfg, c, tt.in, &stderr, tt.interactive)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || stderr.Len() > 0 || gets > 0 {
					t.Errorf("error = %v, asked %q, GETs %d; want %q, nothing asked or fetched", err, stderr.String(), gets, tt.wantErr)
				}
				return
			}
			var missing notOnMachineError
			if tt.wantPull && (err != nil || loc.share != "") || !tt.wantPull && !errors.As(err, &missing) {
				t.Errorf("got %+v, %v; want pulled: %v", loc, err, tt.wantPull)
			}
			if (gets > 0) != tt.wantPull {
				t.Errorf("GET requests = %d, want some: %v", gets, tt.wantPull)
			}
			after, err := loadConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			if auto, _ := after.getBool("auto_pull"); auto != tt.wantAuto {
				t.Errorf("auto_pull = %v, want %v", auto, tt.wantAuto)
			}
			for _, want := range tt.wantAsked {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("asked %q, want it to contain %q", stderr.String(), want)
				}
			}
		})
	}
}

func TestPullContainerCancel(t *testing.T) {
	tests := []struct {
		name       string
		afterCheck bool // cancel once Apptainer has checked the image, not mid-download
	}{
		{name: "while downloading"},
		{name: "after the image check, before the rename", afterCheck: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, store := localCatalog(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.afterCheck {
					w.Header().Set("Content-Length", "5")
					if r.Method == http.MethodGet {
						w.Write([]byte("image"))
					}
					return
				}
				w.Header().Set("Content-Length", "1000000")
				if r.Method == http.MethodGet {
					w.Write(make([]byte, 1000))
					w.(http.Flusher).Flush()
					<-r.Context().Done() // stall until the client gives up
				}
			}))
			defer srv.Close()
			apptainer := "true"
			var progress func(string, int64, int64)
			var pullCtx context.Context = ctx
			if tt.afterCheck {
				// The fake Apptainer leaves a marker, and the context reads
				// as cancelled from then on.
				checked := filepath.Join(t.TempDir(), "checked")
				apptainer = filepath.Join(t.TempDir(), "apptainer")
				if err := os.WriteFile(apptainer, []byte("#!/bin/sh\ntouch "+shellJoin([]string{checked})+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				pullCtx = cancelledAfter{Context: ctx, file: checked}
			} else {
				progress = func(string, int64, int64) { cancel() }
			}
			if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{
				"cache_dir": filepath.Join(filepath.Dir(store), "cache"), "container_dir": store,
				"apptainer_path": apptainer,
			}); err != nil {
				t.Fatal(err)
			}
			cfg, err := readConfig()
			if err != nil {
				t.Fatal(err)
			}
			c.mirrors = []string{srv.URL + "/{file}", srv.URL + "/again/{file}"}
			_, _, err = pullContainer(pullCtx, cfg, c, progress, nil)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
			if leftovers, _ := filepath.Glob(filepath.Join(store, "*", "*")); len(leftovers) > 0 {
				t.Errorf("files left: %q", leftovers)
			}
		})
	}
}

// cancelledAfter is a context that reads as cancelled once file exists.
type cancelledAfter struct {
	context.Context
	file string
}

func (c cancelledAfter) Err() error {
	if _, err := os.Stat(c.file); err == nil {
		return context.Canceled
	}
	return nil
}

func TestPullAll(t *testing.T) {
	c, cat, store := localCatalog(t)
	// Four containers: fsl/1 to fsl/4.
	var apps []string
	var cs []container
	for i := 1; i <= 4; i++ {
		v := strconv.Itoa(i)
		apps = append(apps, `"fsl `+v+`":{"version":"20200905"}`)
		cs = append(cs, container{tool: "fsl", version: v, image: "fsl_" + v, buildDate: "20200905", catalog: c.catalog})
	}
	cache := cat.dir(filepath.Join(filepath.Dir(store), "cache"))
	if err := os.WriteFile(filepath.Join(cache, "apps.json"), []byte(`{"fsl":{"apps":{`+strings.Join(apps, ",")+`}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const good = "a good image"
	var mu sync.Mutex
	active, most := 0, 0
	// Two downloads must overlap: the first GET waits for a second GET to
	// arrive (up to 2s) so the concurrency check is not sensitive to scheduling.
	secondArrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "fsl_4_") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(good)))
		if r.Method != http.MethodGet {
			return
		}
		mu.Lock()
		active++
		most = max(most, active)
		cur := active
		mu.Unlock()
		if cur == 2 {
			select {
			case <-secondArrived:
			default:
				close(secondArrived)
			}
		} else {
			select {
			case <-secondArrived:
			case <-time.After(2 * time.Second):
			}
		}
		w.Write([]byte(good))
		mu.Lock()
		active--
		mu.Unlock()
	}))
	defer srv.Close()
	if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{
		"cache_dir": filepath.Join(filepath.Dir(store), "cache"), "container_dir": store,
		"apptainer_path": "true", "parallel_pulls": "2",
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig()
	if err != nil {
		t.Fatal(err)
	}
	layout, _, _ := cfg.get("container_layout")
	makeContainerPath(t, store, layout, cs[0], false) // fsl/1 is already there

	var stdout, stderr strings.Builder
	for i := range cs {
		cs[i].mirrors = []string{srv.URL + "/{file}"}
	}
	err = pullAll(context.Background(), &stdout, &stderr, cfg, cs)
	if err == nil || !strings.Contains(err.Error(), "1 of 4 containers failed") || !strings.Contains(err.Error(), "fsl/4") {
		t.Errorf("err = %v, want fsl/4 to fail", err)
	}
	for _, want := range []string{"fsl/1 is already on the machine", "Pulled fsl/2 to", "Pulled fsl/3 to"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout = %q, want it to contain %q", stdout.String(), want)
		}
	}
	if most != 2 {
		t.Errorf("at most %d downloads ran at once, want 2", most)
	}
}

func TestCheckImage(t *testing.T) {
	const isolated, fallback = "--silent exec --containall --cleanenv --no-home image.simg /bin/true", "--silent exec --cleanenv --no-home image.simg /bin/true"
	tests := []struct {
		name      string
		script    string // the fake Apptainer, after it logs its arguments
		cancelled bool   // the context reads as cancelled once Apptainer has run
		wantRuns  []string
		wantErr   string
	}{
		{name: "opens", script: "exit 0", wantRuns: []string{isolated}},
		{name: "no --containall on this host", script: `case "$*" in *--containall*) echo "FATAL: no namespaces" >&2; exit 255;; esac`,
			wantRuns: []string{isolated, fallback}},
		{name: "not an image", script: `echo "INFO: x" >&2; echo "FATAL: not a SIF" >&2; exit 255`,
			wantRuns: []string{isolated, fallback}, wantErr: "apptainer cannot open the download: exit status 255: FATAL: not a SIF"},
		{name: "cancelled", script: "exit 1", cancelled: true, wantRuns: []string{isolated}, wantErr: "exit status 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("SCIGET_TEST_LOG", filepath.Join(dir, "log"))
			t.Setenv("APPTAINERENV_FOO", "1")
			t.Setenv("SINGULARITYENV_FOO", "1")
			t.Setenv("APPTAINER_CACHEDIR", "/cache")
			apptainer := filepath.Join(dir, "apptainer")
			script := "#!/bin/sh\n" +
				`echo "$*" >>"$SCIGET_TEST_LOG"` + "\n" +
				`[ -z "$APPTAINERENV_FOO$SINGULARITYENV_FOO" ] && [ "$APPTAINER_CACHEDIR" = /cache ] || { echo "wrong environment" >&2; exit 3; }` + "\n" +
				tt.script + "\n"
			if err := os.WriteFile(apptainer, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if tt.cancelled {
				ctx = cancelledAfter{Context: ctx, file: filepath.Join(dir, "log")}
			}
			global := []string{"--silent"}
			err := checkImage(ctx, apptainer, global, "image.simg")
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
			log, err := os.ReadFile(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			if got := lines(string(log)); !slices.Equal(got, tt.wantRuns) {
				t.Errorf("ran %q, want %q", got, tt.wantRuns)
			}
		})
	}
}

func TestPullAllSharesConnections(t *testing.T) {
	c, _, store := localCatalog(t)
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "5")
		if r.Method == http.MethodGet {
			w.Write([]byte("image"))
		}
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{
		"cache_dir": filepath.Join(filepath.Dir(store), "cache"), "container_dir": store,
		"apptainer_path": "true", "parallel_pulls": "1",
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig()
	if err != nil {
		t.Fatal(err)
	}
	var cs []container
	for _, v := range []string{"1", "2", "3"} {
		cs = append(cs, container{tool: "fsl", version: v, image: "fsl_" + v, buildDate: "20200905", catalog: c.catalog,
			mirrors: []string{srv.URL + "/{file}"}})
	}
	if err := pullAll(context.Background(), io.Discard, io.Discard, cfg, cs); err != nil {
		t.Fatal(err)
	}
	if n := conns.Load(); n != 1 {
		t.Errorf("%d connections, want 1 for every pull", n)
	}
}
