package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestLayoutPath(t *testing.T) {
	layout, err := defaultValue("container_layout")
	if err != nil {
		t.Fatal(err)
	}
	c := container{tool: "fsl", version: "6.0.3", buildDate: "20200905"}
	tests := []struct {
		name   string
		layout string
		c      container
		want   string
		bad    bool
	}{
		{name: "default", layout: layout, c: c, want: "fsl_6.0.3_20200905/fsl_6.0.3_20200905.simg"},
		{name: "custom", layout: "{date}/{tool}/{version}", c: c, want: "20200905/fsl/6.0.3"},
		{name: "unknown placeholder", layout: "{tool}/{version}/{date}/{name}", c: c, bad: true},
		{name: "unclosed placeholder", layout: "{tool}/{version}/{date}/{", c: c, bad: true},
		{name: "missing tool", layout: "{version}/{date}", c: c, bad: true},
		{name: "missing version", layout: "{tool}/{date}", c: c, bad: true},
		{name: "missing date", layout: "{tool}/{version}", c: c, bad: true},
		{name: "absolute", layout: "/{tool}/{version}/{date}", c: c, bad: true},
		{name: "parent element", layout: "{tool}/../{version}/{date}", c: c, bad: true},
		{name: "empty element", layout: "{tool}//{version}/{date}", c: c, bad: true},
		{name: "trailing slash", layout: "{tool}/{version}/{date}/", c: c, bad: true},
		{name: "empty", c: c, bad: true},
		{name: "empty tool", layout: layout, c: container{version: "1", buildDate: "1"}, bad: true},
		{name: "empty version", layout: layout, c: container{tool: "fsl", buildDate: "1"}, bad: true},
		{name: "empty date", layout: layout, c: container{tool: "fsl", version: "1"}, bad: true},
		{name: "parent in tool", layout: layout, c: container{tool: "../x", version: "1", buildDate: "1"}, bad: true},
		{name: "slash in version", layout: layout, c: container{tool: "fsl", version: "a/b", buildDate: "1"}, bad: true},
		{name: "parent in date", layout: layout, c: container{tool: "fsl", version: "1", buildDate: ".."}, bad: true},
		{name: "dot as tool", layout: layout, c: container{tool: ".", version: "1", buildDate: "1"}, bad: true},
		{name: "embedded parent", layout: layout, c: container{tool: "fsl", version: "1..2", buildDate: "1"}, bad: true},
		{name: "NUL in date", layout: layout, c: container{tool: "fsl", version: "1", buildDate: "1\x00"}, bad: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := layoutPath(tt.layout, tt.c)
			if (err != nil) != tt.bad {
				t.Fatalf("error = %v, want error: %v", err, tt.bad)
			}
			if err != nil {
				return
			}
			if got != filepath.FromSlash(tt.want) {
				t.Errorf("path = %q, want %q", got, tt.want)
			}
		})
	}
}

// localCatalog configures an isolated share, store and cached catalog.
func localCatalog(t *testing.T) (container, catalog, string) {
	t.Helper()
	base := t.TempDir()
	t.Setenv("SCIGET_CONFIG", filepath.Join(base, "config.json"))
	store := filepath.Join(base, "store")
	if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{
		"cache_dir": filepath.Join(base, "cache"), "container_dir": store,
	}); err != nil {
		t.Fatal(err)
	}
	cat := catalog{Name: "neuro", URL: exampleURL("neuro"), Use: true, Dir: filepath.Join(base, "share")}
	path, err := catalogListPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCatalogList(path, []catalog{cat}, false); err != nil {
		t.Fatal(err)
	}
	cache := cat.dir(filepath.Join(base, "cache"))
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	const apps = `{"fsl":{"categories":["imaging"],"apps":{
		"fsl 6.0.3":{"version":"20200905","license":["MIT","Apache-2.0"],"doi":"https://doi.org/1"},
		"GUI-fsl 6.0.3":{"version":"20200905","exec":"gui","license":["MIT"],"doi":"https://doi.org/2"}}}}`
	if err := os.WriteFile(filepath.Join(cache, "apps.json"), []byte(apps), 0o600); err != nil {
		t.Fatal(err)
	}
	return container{tool: "fsl", version: "6.0.3", image: "fsl_6.0.3", buildDate: "20200905", catalog: cat.Name}, cat, store
}

// makeContainerPath creates a regular container file or sandbox directory.
func makeContainerPath(t *testing.T, dir, layout string, c container, sandbox bool) string {
	t.Helper()
	relative, err := layoutPath(layout, c)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if sandbox {
		err = os.Mkdir(path, 0o755)
	} else {
		err = os.WriteFile(path, nil, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLocate(t *testing.T) {
	tests := []struct {
		name       string
		share      bool
		store      bool
		shareDir   bool
		sandbox    bool
		shadowed   bool
		symlink    bool
		special    bool
		brokenLink bool
		custom     bool
		badValue   bool
		noHome     bool
		olderOnly  bool // only an older build, in the store
		wantPlace  string
		wantErr    bool
	}{
		{name: "share wins", share: true, store: true, wantPlace: "neuro"},
		{name: "sandbox", share: true, sandbox: true, wantPlace: "neuro"},
		{name: "missing share", store: true, wantPlace: "store"},
		{name: "share path missing", shareDir: true, store: true, wantPlace: "store"},
		{name: "neither"},
		{name: "shadowed share is not used", shadowed: true},
		{name: "symlink is followed", share: true, symlink: true, wantPlace: "neuro"},
		{name: "special is skipped", special: true, store: true, wantPlace: "store"},
		{name: "stat error", share: true, brokenLink: true, wantErr: true},
		{name: "share uses default despite store override", share: true, custom: true, wantPlace: "neuro"},
		{name: "custom store", store: true, custom: true, wantPlace: "store"},
		{name: "unsafe catalog value", badValue: true, wantErr: true},
		{name: "share hit without a home directory", share: true, noHome: true, wantPlace: "neuro"},
		{name: "older build", olderOnly: true, wantPlace: "store"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, cat, store := localCatalog(t)
			layout, err := defaultValue("container_layout")
			if err != nil {
				t.Fatal(err)
			}
			if tt.shareDir {
				if err := os.MkdirAll(cat.Dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			wantPath := ""
			if tt.store {
				storeLayout, err := defaultValue("container_layout")
				if err != nil {
					t.Fatal(err)
				}
				if tt.custom {
					storeLayout = "{date}/{tool}-{version}"
					cfg, err := readConfig()
					if err != nil {
						t.Fatal(err)
					}
					if err := cfg.set("container_layout", storeLayout); err != nil {
						t.Fatal(err)
					}
				}
				wantPath = makeContainerPath(t, store, storeLayout, c, false)
			} else if tt.custom {
				cfg, err := readConfig()
				if err != nil {
					t.Fatal(err)
				}
				if err := cfg.set("container_layout", "{date}/{tool}-{version}"); err != nil {
					t.Fatal(err)
				}
			}
			if tt.share || tt.special {
				path := makeContainerPath(t, cat.Dir, layout, c, tt.sandbox)
				if tt.symlink || tt.brokenLink || tt.special {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				switch {
				case tt.symlink:
					target := makeContainerPath(t, t.TempDir(), layout, c, false)
					if err := os.Symlink(target, path); err != nil {
						t.Fatal(err)
					}
				case tt.brokenLink:
					if err := os.Symlink(path, path); err != nil {
						t.Fatal(err)
					}
				case tt.special:
					if runtime.GOOS == "windows" {
						t.Skip("device symlink fixture")
					}
					if err := os.Symlink(os.DevNull, path); err != nil {
						t.Fatal(err)
					}
				}
				if tt.wantPlace == cat.Name {
					wantPath = path
				}
			}
			if tt.shadowed {
				other := catalog{Name: "lab", URL: exampleURL("lab"), Use: true, Dir: t.TempDir()}
				path, err := catalogListPath()
				if err != nil {
					t.Fatal(err)
				}
				if err := writeCatalogList(path, []catalog{cat, other}, false); err != nil {
					t.Fatal(err)
				}
				makeContainerPath(t, other.Dir, layout, c, false)
			}
			if tt.badValue {
				c.buildDate = "../x"
			}
			if tt.olderOnly {
				older := c
				older.buildDate = "20190101"
				wantPath = makeContainerPath(t, store, layout, older, false)
			}
			if tt.noHome {
				// Only cache_dir is set, so container_dir's default would fail.
				cache := filepath.Join(filepath.Dir(store), "cache")
				if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{"cache_dir": cache}); err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", "")
				t.Setenv("XDG_DATA_HOME", "")
			}
			cfg, err := readConfig()
			if err != nil {
				t.Fatal(err)
			}
			got, err := locate(cfg, c)
			if tt.wantErr {
				var missing notOnMachineError
				if err == nil || errors.As(err, &missing) {
					t.Fatalf("error = %v, want a non-missing error", err)
				}
				return
			}
			if tt.wantPlace == "" {
				var missing notOnMachineError
				if !errors.As(err, &missing) || err.Error() != c.name()+" is not on this machine; to download it, run: sciget pull "+c.name()+", or let sciget download when needed: sciget config set auto_pull true" {
					t.Fatalf("error = %v, want missing container", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			place := got.share
			if place == "" {
				place = "store"
			}
			wantDate := ""
			if tt.olderOnly {
				wantDate = "20190101"
			}
			if got.path != wantPath || place != tt.wantPlace || got.older != tt.olderOnly || got.buildDate != wantDate {
				t.Errorf("location = %+v, want %s from %s", got, wantPath, tt.wantPlace)
			}
		})
	}
}

func TestOtherBuild(t *testing.T) {
	tests := []struct {
		name    string
		layout  string
		version string
		files   []string // created in the folder, relative
		want    string   // relative; "" for none
		date    string   // want's build date
	}{
		{name: "none", layout: "{tool}_{version}_{date}.simg"},
		{name: "newest other build", layout: "{tool}_{version}_{date}.simg",
			files: []string{"fsl_6.0.3_20190101.simg", "fsl_6.0.3_20200101.simg"}, want: "fsl_6.0.3_20200101.simg", date: "20200101"},
		{name: "date must be eight digits", layout: "{tool}_{version}_{date}.simg",
			files: []string{"fsl_6.0.3_2019.simg", "fsl_6.0.3_2019010x.simg"}},
		{name: "date named twice must agree", layout: "{tool}_{date}/{tool}_{version}_{date}.simg",
			files: []string{"fsl_20190101/fsl_6.0.3_20200101.simg"}},
		{name: "date named twice", layout: "{tool}_{date}/{tool}_{version}_{date}.simg",
			files: []string{"fsl_20190101/fsl_6.0.3_20190101.simg"}, want: "fsl_20190101/fsl_6.0.3_20190101.simg", date: "20190101"},
		{name: "another version does not count", layout: "{tool}_{version}_{date}.simg",
			files: []string{"fsl_6.0.4_20190101.simg"}},
		{name: "glob characters in the layout are literal", layout: "images[1]/{tool}_{version}_{date}.simg",
			files: []string{"images[1]/fsl_6.0.3_20190101.simg", "images1/fsl_6.0.3_20200101.simg"},
			want:  "images[1]/fsl_6.0.3_20190101.simg", date: "20190101"},
		{name: "glob characters in the version are literal", layout: "{tool}_{version}_{date}.simg", version: "6.0.*",
			files: []string{"fsl_6.0.3_20190101.simg"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "a [b]")
			for _, f := range tt.files {
				path := filepath.Join(dir, filepath.FromSlash(f))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			c := container{tool: "fsl", version: "6.0.3", buildDate: "20250101"}
			if tt.version != "" {
				c.version = tt.version
			}
			got, date, err := otherBuild(dir, tt.layout, c)
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if tt.want != "" {
				want = filepath.Join(dir, filepath.FromSlash(tt.want))
			}
			if got != want || date != tt.date {
				t.Errorf("otherBuild = %q, %q; want %q, %q", got, date, want, tt.date)
			}
		})
	}
}

func TestApptainerArgs(t *testing.T) {
	base := launchSettings{
		apptainer:     "apptainer",
		global:        []string{"--silent"},
		verbArgs:      []string{"--cleanenv", "{env}", "{xauthority}", "{tmp}", "{pwd}"},
		extra:         []string{"--nv"},
		catalog:       []string{"--bind", "/dev/fuse"},
		passEnv:       []string{"DISPLAY"},
		xauthorityVar: "XAUTHORITY",
		tmpVars:       []string{"TMP", "TMPDIR", "TEMP", "TEMPDIR"},
		tmpTarget:     "/tmp",
	}
	tests := []struct {
		name       string
		verb       string
		verbArgs   []string          // replaces base.verbArgs when set
		tmpTarget  string            // replaces base.tmpTarget when set
		env        map[string]string // set after clearing every variable the placeholders read
		xauthority string            // "file", "dir", "missing", or the name of a file to create: what XAUTHORITY names
		symlinkCwd bool              // run from a symlink to the working directory
		want       []string          // <cwd> and <xauth> stand for those paths
		wantEnv    []envVar
		wantErr    string
	}{
		{name: "exec", verb: "exec",
			want: []string{"apptainer", "--silent", "exec", "--cleanenv", "--pwd", "<cwd>", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg", "bet", "--help"}},
		{name: "shell", verb: "shell",
			want: []string{"apptainer", "--silent", "shell", "--cleanenv", "--pwd", "<cwd>", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "literal verb args", verb: "shell", verbArgs: []string{"--contain"},
			want: []string{"apptainer", "--silent", "shell", "--contain", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "display passed", verb: "shell", verbArgs: []string{"{env}"}, env: map[string]string{"DISPLAY": ":0"},
			want: []string{"apptainer", "--silent", "shell", "--env", "DISPLAY=:0", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "display with a comma forwarded via child env", verb: "shell", env: map[string]string{"DISPLAY": "a,B=b"},
			want:    []string{"apptainer", "--silent", "shell", "--cleanenv", "--pwd", "<cwd>", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"},
			wantEnv: []envVar{{name: "DISPLAY", value: "a,B=b"}}},
		{name: "comma with a dollar still rejected", verb: "shell", env: map[string]string{"DISPLAY": "a,$(id)"},
			wantErr: `cannot pass DISPLAY to the container: its value contains "$"`},
		{name: "comma with a double quote still rejected", verb: "shell", env: map[string]string{"DISPLAY": `a,"b"`},
			wantErr: `cannot pass DISPLAY to the container: its value contains "\""`},
		{name: "comma with a backtick still rejected", verb: "shell", env: map[string]string{"DISPLAY": "a,`id`"},
			wantErr: "cannot pass DISPLAY to the container: its value contains \"`\""},
		{name: "comma with a backslash still rejected", verb: "shell", env: map[string]string{"DISPLAY": `a,\b`},
			wantErr: `cannot pass DISPLAY to the container: its value contains "\\"`},
		{name: "comma with a newline still rejected", verb: "shell", env: map[string]string{"DISPLAY": "a,\nb"},
			wantErr: `cannot pass DISPLAY to the container: its value has a control character`},
		{name: "display with a dollar", verb: "shell", env: map[string]string{"DISPLAY": "$(id)"},
			wantErr: `cannot pass DISPLAY to the container: its value contains "$"`},
		{name: "display with a backtick", verb: "shell", env: map[string]string{"DISPLAY": "`id`"},
			wantErr: "cannot pass DISPLAY to the container: its value contains \"`\""},
		{name: "display with a backslash", verb: "shell", env: map[string]string{"DISPLAY": `a\b`},
			wantErr: `cannot pass DISPLAY to the container: its value contains "\\"`},
		{name: "display with a double quote", verb: "shell", env: map[string]string{"DISPLAY": `a"b`},
			wantErr: `cannot pass DISPLAY to the container: its value contains "\""`},
		{name: "display with a newline", verb: "shell", env: map[string]string{"DISPLAY": "a\nb"},
			wantErr: `cannot pass DISPLAY to the container: its value has a control character`},
		{name: "display with a carriage return", verb: "shell", env: map[string]string{"DISPLAY": "a\rb"},
			wantErr: `cannot pass DISPLAY to the container: its value has a control character`},
		{name: "display with an escape sequence", verb: "shell", env: map[string]string{"DISPLAY": "a\x1b[31mb"},
			wantErr: `cannot pass DISPLAY to the container: its value has a control character`},
		{name: "custom verb args without {env} skip passEnv", verb: "exec", verbArgs: []string{"--cleanenv"},
			env:  map[string]string{"DISPLAY": ":0"},
			want: []string{"apptainer", "--silent", "exec", "--cleanenv", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg", "bet", "--help"}},
		{name: "custom verb args without {env} skip comma passEnv", verb: "exec", verbArgs: []string{"--cleanenv"},
			env:  map[string]string{"DISPLAY": "a,b"},
			want: []string{"apptainer", "--silent", "exec", "--cleanenv", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg", "bet", "--help"}},
		{name: "duplicate {env} deduplicates child env overrides", verb: "shell", verbArgs: []string{"{env}", "{env}"},
			env:     map[string]string{"DISPLAY": "a,b"},
			want:    []string{"apptainer", "--silent", "shell", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"},
			wantEnv: []envVar{{name: "DISPLAY", value: "a,b"}}},
		{name: "xauthority file", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "file",
			want: []string{"apptainer", "--silent", "shell", "--bind", "<xauth>:<xauth>:ro", "--env", "XAUTHORITY=<xauth>", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "xauthority missing", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "missing",
			want: []string{"apptainer", "--silent", "shell", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "xauthority directory", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "dir",
			want: []string{"apptainer", "--silent", "shell", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "xauthority with a colon", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "a:b",
			wantErr: `cannot bind XAUTHORITY into the container: its value contains ":"`},
		{name: "xauthority with a comma", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "a,b",
			wantErr: `cannot bind XAUTHORITY into the container: its value contains ","`},
		{name: "xauthority with a backslash", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: `a\b`,
			wantErr: `cannot pass XAUTHORITY to the container: its value contains "\\"`},
		{name: "xauthority with a dollar", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "a$b",
			wantErr: `cannot pass XAUTHORITY to the container: its value contains "$"`},
		{name: "last tmp variable wins", verb: "shell", verbArgs: []string{"{tmp}"},
			env:  map[string]string{"TMP": "/a", "TEMPDIR": "/b"},
			want: []string{"apptainer", "--silent", "shell", "--bind", "/b:/tmp", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "tmp target", verb: "shell", verbArgs: []string{"{tmp}"}, tmpTarget: "/scratch",
			env:  map[string]string{"TMPDIR": "/a"},
			want: []string{"apptainer", "--silent", "shell", "--bind", "/a:/scratch", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "tmp with a comma", verb: "shell", env: map[string]string{"TMPDIR": "/a,b"},
			wantErr: `cannot bind TMPDIR into the container: its value contains ","`},
		{name: "tmp with a colon", verb: "shell", env: map[string]string{"TMPDIR": "/a:b"},
			wantErr: `cannot bind TMPDIR into the container: its value contains ":"`},
		{name: "tmp with a backslash", verb: "shell", env: map[string]string{"TMPDIR": `/a\b`},
			wantErr: `cannot bind TMPDIR into the container: its value contains "\\"`},
		{name: "physical working directory", verb: "shell", verbArgs: []string{"{pwd}"}, symlinkCwd: true,
			want: []string{"apptainer", "--silent", "shell", "--pwd", "<cwd>", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cwd := filepath.Join(dir, "work")
			if err := os.Mkdir(cwd, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Chdir(cwd)
			if tt.symlinkCwd {
				link := filepath.Join(dir, "link")
				if err := os.Symlink(cwd, link); err != nil {
					t.Fatal(err)
				}
				t.Chdir(link)
				t.Setenv("PWD", link) // os.Getwd prefers $PWD when it names the same directory
			}
			xauth := filepath.Join(dir, ".Xauthority")
			switch tt.xauthority {
			case "file":
				err = os.WriteFile(xauth, nil, 0o600)
			case "dir":
				err = os.Mkdir(xauth, 0o700)
			case "", "missing":
			default:
				xauth = filepath.Join(dir, tt.xauthority)
				err = os.WriteFile(xauth, nil, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			// After t.TempDir, which reads TMPDIR.
			for _, name := range []string{"DISPLAY", "XAUTHORITY", "TMP", "TMPDIR", "TEMP", "TEMPDIR"} {
				t.Setenv(name, "")
			}
			for name, value := range tt.env {
				t.Setenv(name, value)
			}
			if tt.xauthority != "" {
				t.Setenv("XAUTHORITY", xauth)
			}
			s := base
			if tt.verbArgs != nil {
				s.verbArgs = tt.verbArgs
			}
			if tt.tmpTarget != "" {
				s.tmpTarget = tt.tmpTarget
			}
			got, gotEnv, err := apptainerArgs(s, tt.verb, "/s/fsl.simg", []string{"bet", "--help"})
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := slices.Clone(tt.want)
			for i := range want {
				want[i] = strings.NewReplacer("<cwd>", cwd, "<xauth>", xauth).Replace(want[i])
			}
			if !slices.Equal(got, want) {
				t.Errorf("apptainerArgs() args = %q\nwant %q", got, want)
			}
			if !slices.Equal(gotEnv, tt.wantEnv) {
				t.Errorf("apptainerArgs() env = %+v\nwant %+v", gotEnv, tt.wantEnv)
			}
		})
	}
}

func TestShellJoin(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{name: "bare", args: []string{"/usr/bin/apptainer", "--bind", "/a:/b,c", "x=1@%+"},
			want: "/usr/bin/apptainer --bind /a:/b,c x=1@%+"},
		{name: "space", args: []string{"echo", "a b"}, want: "echo 'a b'"},
		{name: "empty", args: []string{"echo", ""}, want: "echo ''"},
		{name: "single quote", args: []string{"echo", "it's"}, want: `echo 'it'\''s'`},
		{name: "shell characters", args: []string{"echo", "$HOME;*"}, want: "echo '$HOME;*'"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := shellJoin(tt.args); got != tt.want {
				t.Errorf("shellJoin() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestFormatEnvAssignment(t *testing.T) {
	for _, tt := range []struct {
		name  string
		key   string
		value string
		want  string
	}{
		{name: "bare commas", key: "APPTAINERENV_PGHOST", value: "db1,db2",
			want: "APPTAINERENV_PGHOST=db1,db2"},
		{name: "spaces and equals", key: "APPTAINERENV_PGOPTIONS", value: "-c search_path=cdm,public",
			want: "APPTAINERENV_PGOPTIONS='-c search_path=cdm,public'"},
		{name: "single quote", key: "APPTAINERENV_FOO", value: "a,it's",
			want: `APPTAINERENV_FOO='a,it'\''s'`},
		{name: "tilde quoted", key: "APPTAINERENV_FOO", value: "~user,a",
			want: "APPTAINERENV_FOO='~user,a'"},
		{name: "empty", key: "APPTAINERENV_FOO", value: "",
			want: "APPTAINERENV_FOO=''"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := formatEnvAssignment(tt.key, tt.value)
			if got != tt.want {
				t.Errorf("formatEnvAssignment(%q, %q) = %s, want %s", tt.key, tt.value, got, tt.want)
			}
			if runtime.GOOS != "windows" {
				out, err := exec.Command("/bin/sh", "-c", got+` /bin/sh -c 'printf "%s" "$`+tt.key+`"'`).Output()
				if err != nil {
					t.Fatalf("POSIX sh failed on %s: %v", got, err)
				}
				if string(out) != tt.value {
					t.Errorf("POSIX sh delivered %q for %s, want %q", string(out), got, tt.value)
				}
			}
		})
	}
}

func TestEnvForwardPrefixAndApply(t *testing.T) {
	for _, tt := range []struct {
		path string
		want string
	}{
		{"apptainer", "APPTAINERENV_"},
		{"/usr/bin/apptainer", "APPTAINERENV_"},
		{"/bin/sh", "APPTAINERENV_"},
		{"/opt/singularity/bin/apptainer", "APPTAINERENV_"},
		{"singularity", "SINGULARITYENV_"},
		{"/usr/bin/singularity", "SINGULARITYENV_"},
		{"/opt/SingularityCE/bin/Singularity", "SINGULARITYENV_"},
		{"/usr/local/bin/singularity-ce", "SINGULARITYENV_"},
	} {
		if got := envForwardPrefix(tt.path); got != tt.want {
			t.Errorf("envForwardPrefix(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}

	base := []string{
		"PATH=/usr/bin",
		"APPTAINERENV_PGHOST=old_app",
		"SINGULARITYENV_PGHOST=old_sing",
		"APPTAINERENV_OTHER=keep_app",
		"SINGULARITYENV_OTHER=keep_sing",
	}
	orig := slices.Clone(base)
	vars := []envVar{
		{name: "PGHOST", value: "db1,db2"},
		{name: "PGOPTIONS", value: "-c search_path=cdm,public"},
	}

	gotApp := applyApptainerEnv(base, "/usr/bin/apptainer", vars)
	wantApp := []string{
		"PATH=/usr/bin",
		"APPTAINERENV_OTHER=keep_app",
		"SINGULARITYENV_OTHER=keep_sing",
		"APPTAINERENV_PGHOST=db1,db2",
		"APPTAINERENV_PGOPTIONS=-c search_path=cdm,public",
	}
	if !slices.Equal(gotApp, wantApp) {
		t.Errorf("applyApptainerEnv(apptainer) = %q\nwant %q", gotApp, wantApp)
	}
	if !slices.Equal(base, orig) {
		t.Errorf("applyApptainerEnv mutated base env: %q", base)
	}

	gotSing := applyApptainerEnv(base, "/usr/bin/singularity", vars)
	wantSing := []string{
		"PATH=/usr/bin",
		"APPTAINERENV_OTHER=keep_app",
		"SINGULARITYENV_OTHER=keep_sing",
		"SINGULARITYENV_PGHOST=db1,db2",
		"SINGULARITYENV_PGOPTIONS=-c search_path=cdm,public",
	}
	if !slices.Equal(gotSing, wantSing) {
		t.Errorf("applyApptainerEnv(singularity) = %q\nwant %q", gotSing, wantSing)
	}

	if gotEmpty := applyApptainerEnv(base, "/usr/bin/apptainer", nil); !slices.Equal(gotEmpty, base) {
		t.Errorf("applyApptainerEnv(nil) = %q, want %q", gotEmpty, base)
	}

	gotLine := formatDryRunCommand(nil, "/usr/bin/apptainer", []string{"apptainer", "exec", "/s/a.simg", "env"}, vars)
	wantLine := "APPTAINERENV_PGHOST=db1,db2 APPTAINERENV_PGOPTIONS='-c search_path=cdm,public' /usr/bin/apptainer exec /s/a.simg env"
	if gotLine != wantLine {
		t.Errorf("formatDryRunCommand(no conflict) = %q\nwant %q", gotLine, wantLine)
	}

	gotConflictApp := formatDryRunCommand(base, "/usr/bin/apptainer", []string{"apptainer", "exec", "/s/a.simg", "env"}, vars)
	wantConflictApp := "env -u SINGULARITYENV_PGHOST APPTAINERENV_PGHOST=db1,db2 APPTAINERENV_PGOPTIONS='-c search_path=cdm,public' /usr/bin/apptainer exec /s/a.simg env"
	if gotConflictApp != wantConflictApp {
		t.Errorf("formatDryRunCommand(apptainer conflict) = %q\nwant %q", gotConflictApp, wantConflictApp)
	}

	gotConflictSing := formatDryRunCommand(base, "/usr/bin/singularity", []string{"singularity", "exec", "/s/a.simg", "env"}, vars)
	wantConflictSing := "env -u APPTAINERENV_PGHOST SINGULARITYENV_PGHOST=db1,db2 SINGULARITYENV_PGOPTIONS='-c search_path=cdm,public' /usr/bin/singularity exec /s/a.simg env"
	if gotConflictSing != wantConflictSing {
		t.Errorf("formatDryRunCommand(singularity conflict) = %q\nwant %q", gotConflictSing, wantConflictSing)
	}

	// Same-prefix inherited env without opposite-prefix conflict needs no env -u.
	gotSamePrefixOnly := formatDryRunCommand([]string{"APPTAINERENV_PGHOST=old_app"}, "/usr/bin/apptainer", []string{"apptainer", "exec", "/s/a.simg", "env"}, vars)
	if gotSamePrefixOnly != wantLine {
		t.Errorf("formatDryRunCommand(same-prefix only) = %q\nwant %q", gotSamePrefixOnly, wantLine)
	}
}

func TestExecApptainer(t *testing.T) {
	for _, tt := range []struct {
		name, path string
	}{
		{name: "missing executable", path: filepath.Join(t.TempDir(), "missing")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := execApptainer(tt.path, []string{"apptainer"}, nil)
			if !errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(err.Error(), "running missing: ") {
				t.Errorf("error = %v, want wrapped missing executable", err)
			}
		})
	}
}

func TestNotOnMachineError(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{name: "fsl/6.0.3", want: "fsl/6.0.3 is not on this machine; to download it, run: sciget pull fsl/6.0.3, or let sciget download when needed: sciget config set auto_pull true"},
		{name: "fsl/1; touch x", want: "fsl/1; touch x is not on this machine; to download it, run: sciget pull 'fsl/1; touch x', or let sciget download when needed: sciget config set auto_pull true"},
	}
	for _, tt := range tests {
		if got := (notOnMachineError{name: tt.name}).Error(); got != tt.want {
			t.Errorf("Error() = %q, want %q", got, tt.want)
		}
	}
}

func TestContainerPrompt(t *testing.T) {
	for _, tt := range []struct {
		name          string
		tool, version string
		want          string
	}{
		{name: "plain", tool: "fsl", version: "6.0.3", want: "[fsl/6.0.3] Apptainer> "},
		{name: "allowed punctuation kept", tool: "a_b-c+d", version: "1.2", want: "[a_b-c+d/1.2] Apptainer> "},
		{name: "shell characters replaced", tool: "x$(id)`", version: "\\u\x1b[31m", want: "[x__id__/_u__31m] Apptainer> "},
		{name: "non-ASCII replaced", tool: "été", version: "1", want: "[_t_/1] Apptainer> "},
		{name: "cut to 32 bytes", tool: strings.Repeat("a", 40), version: "1",
			want: "[" + strings.Repeat("a", 32) + "/1] Apptainer> "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := containerPrompt(container{tool: tt.tool, version: tt.version}); got != tt.want {
				t.Errorf("containerPrompt = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestShellBanner(t *testing.T) {
	c := container{tool: "fsl", version: "6.0.3", image: "fsl_6.0.3", buildDate: "20200905"}
	for _, tt := range []struct {
		name string
		loc  location
		want string
	}{
		{name: "downloaded", loc: location{path: "/s/x.simg"},
			want: "sciget: container shell in fsl/6.0.3 (fsl_6.0.3_20200905). Type exit to return."},
		{name: "an older build on a share", loc: location{path: "/s/x.simg", share: "neuro", older: true, buildDate: "20190101"},
			want: "sciget: container shell in fsl/6.0.3 (fsl_6.0.3_20190101, neuro share). Type exit to return."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := shellBanner(c, tt.loc); got != tt.want {
				t.Errorf("shellBanner = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCatalogPassEnvAllowed(t *testing.T) {
	allowed := []string{
		// All 19 OMOP runtime configuration variables
		"USAGI_INDEX_DIR", "USAGI_WORK_DIR", "USAGI_HEAP",
		"WHITERABBIT_EXTRA_JDBC_DIR", "WHITERABBIT_HEAP",
		"DBT_PROFILES_DIR",
		"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGSSLMODE", "PGPASSFILE",
		"PGSSLCERT", "PGSSLROOTCERT", "PGOPTIONS", "PGSERVICE", "PGSERVICEFILE",
		"WEBAPI_URL", "OMOP_WEBAPI_URL", "OMOP_ATLAS_URL", "PUBLIC_URL", "BASE_URL",
		"OHDSI_SHINY_PORT", "OHDSI_SHINY_HOST", "NEURODESK_WEBAPP_PORT",
		"EUNOMIA_DATA_FOLDER", "DATABASECONNECTOR_JAR_FOLDER", "SYNTHEA_HEAP",
		// Non-secret variables that must not false-positive
		"AWS_REGION", "AWS_PROFILE", "DOCKER_HOST", "GITHUB_WORKSPACE",
		"PATIENT_COUNT", "PATCH_LEVEL", "PATTERN_DIR", "TWO_PASS_MODE",
		"CREDIT_LIMIT", "CREDITED", "PASS_THROUGH", "BYPASS_CACHE",
		"PUBLIC_KEY", "PRIMARY_KEY", "TOKENIZER", "WEBAPI_URL2", "_123",
	}
	for _, name := range allowed {
		if !catalogPassEnvAllowed(name) {
			t.Errorf("catalogPassEnvAllowed(%q) = false, want true", name)
		}
	}

	blocked := []string{
		// Secrets / credentials (including mixed case)
		"PGPASSWORD", "pgpassword", "PgPassword", "PGPASSWORD_RO",
		"DB_PASSWORD_PROD", "MYPASSWORD_PROD", "MY_PASSWD",
		"DB_PASS", "PG_PASS", "CDM_PWD", "OMOP_DATABASE_URL", "OMOP_DATABASE_URI",
		"CDM_CONNECTION_STRING", "DB_CONN_STRING", "CDM_DSN", "AWS_ACCESS_KEY_ID",
		"SSH_PASSPHRASE", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "OHDSI_WEBAPI_TOKEN",
		"MY_PAT", "PAT", "API_KEY", "OPENAI_API_KEY", "APP_APIKEY", "PRIVATE_KEY", "MY_PRIVATE_KEY",
		"ACCESS_KEY", "AUTH_KEY", "SESSION_KEY",
		"CLIENT_SECRET", "DB_CREDENTIALS", "DATABASE_URL", "DATABASE_URI",
		"MYSQL_PWD", "KUBECONFIG", "NETRC", "KRB5CCNAME",
		"GOOGLE_APPLICATION_CREDENTIALS", "AUTHORIZATION", "HTTP_COOKIE", "AUTH_BEARER",
		// Trailing-suffix bypasses on multi-word secret key patterns
		"API_KEY_PROD", "OPENAI_API_KEY_1", "ACCESS_KEY_1", "AWS_ACCESS_KEY_ID_DEV",
		"SECRET_KEY_V2", "PRIVATE_KEY_PEM", "PRIVATE_KEY_B64", "SIGNING_KEY_V2",
		"ENCRYPTION_KEY_B64", "AUTH_KEY_DEV", "SESSION_KEY_1", "MASTER_KEY_PROD",
		"HMAC_KEY_1", "TLS_KEY_PEM", "SSL_KEY_1", "CERT_KEY_PEM", "STORAGE_KEY_1",
		"ACCOUNT_KEY_PROD", "DEPLOY_KEY_PEM", "LICENSE_KEY_PROD", "LICENCE_KEY_1",
		// Trailing-suffix bypasses on connection strings, DB/ORM/broker URLs, auth/docker configs
		"DATABASE_URL_RO", "DATABASE_URI_1", "DB_URL", "DB_URI", "OMOP_DB_URL", "OMOP_DB_URI", "OMOP_DB_URL_RO",
		"CONNECTION_STRING_RO", "CONN_STRING_1", "DB_CONN_STR_PROD",
		"BASIC_AUTH", "BASIC_AUTH_PROD", "AUTH_HEADER", "AUTH_HEADER_1",
		"AUTH_CONFIG", "AUTH_CONFIG_DEV", "DOCKER_CONFIG", "DOCKER_CONFIG_1",
		// Trailing-suffix bypasses on PASS / PWD / DSN
		"DB_PASS_PROD", "PG_PASS_1", "USER_PASS_DEV", "AUTH_PASS_1",
		"ROOT_PASS_1", "ADMIN_PASS_PROD", "SSL_PASS_1", "KEY_PASS_1",
		"DB_PWD_PROD", "MYSQL_PWD_1", "SENTRY_DSN_PROD", "CDM_DSN_1",
		// DB / ORM / broker URLs and URIs (with and without trailing suffixes)
		"SQLALCHEMY_URL", "SQLALCHEMY_URI", "SQLALCHEMY_URL_RO",
		"JDBC_URL", "JDBC_URI", "OMOP_JDBC_URL_1",
		"ODBC_URL", "ODBC_URI",
		"REDIS_URL", "REDIS_URI", "REDIS_URL_1",
		"POSTGRES_URL", "POSTGRES_URI", "POSTGRESQL_URL", "POSTGRESQL_URI",
		"PG_URL", "PG_URI", "PG_URL_RO",
		"MYSQL_URL", "MYSQL_URI", "MARIADB_URL", "MARIADB_URI",
		"MONGO_URL", "MONGO_URI", "MONGODB_URL", "MONGODB_URI",
		"AMQP_URL", "AMQP_URI", "AMQPS_URL", "AMQPS_URI",
		"BROKER_URL", "BROKER_URI", "CELERY_BROKER_URL_PROD",
		"CLICKHOUSE_URL", "CLICKHOUSE_URI",
		"ELASTICSEARCH_URL", "ELASTICSEARCH_URI",
		// No-underscore compounds and auth/key words
		"SECRETKEY", "MY_SECRETKEY_1", "PRIVATEKEY", "PRIVATEKEY_PEM",
		"PRIVKEY", "MY_PRIVKEY_1", "ACCESSKEY", "AWS_ACCESSKEY_1",
		"PASSKEY", "SIGNINGKEY", "AUTHKEY", "SESSIONKEY", "MYAPIKEY_1",
		"PGPASS", "MY_PGPASS_1", "PGSSLKEYPASS", "PGSSLKEYPASS_PROD",
		"DBPASS", "OMOP_DBPASS_1", "PGSSLKEY", "PGSSLKEY_PROD",
		"JWT", "AUTH_JWT_1", "COOKIES", "HTTP_COOKIES_1",
		"CRED", "CREDS", "DB_CRED_PROD", "AWS_CREDS_1",
		"KUBECONFIG_PROD", "MY_NETRC_1", "KRB5CCNAME_PROD",
		// Trailing-digit tokens, plural keys/passwords, datasource and compact DB URLs
		"PASSWORD1", "DB_PASSWORD1", "PASSWORDS", "DB_PASSWORDS", "MY_PASSWORDS_1",
		"TOKEN2", "API_KEY2", "PASS_1", "MY_PASS_2", "OMOP_DB_URL1",
		"API_KEYS", "PRIVATE_KEYS", "ACCESS_KEYS", "API_KEYS_1",
		"DATASOURCE_URL", "SPRING_DATASOURCE_URL", "DATASOURCE_URI_2",
		"DBURL", "MY_DBURL_1", "DBURI", "PGURL", "PGURL2", "PGURI",
		// Reserved host / runtime / CA / glibc / R injection variables
		"PATH", "HOME", "LD_PRELOAD", "LD_LIBRARY_PATH", "GLIBC_TUNABLES", "glibc_tunables",
		"APPTAINER_BIND", "SINGULARITY_BIND", "SCIGET_CONFIG", "BASH_ENV",
		"JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "PYTHONPATH",
		"HTTP_PROXY", "HTTPS_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR",
		"REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "AWS_CA_BUNDLE",
		"XAUTHORITY", "DISPLAY", "TMPDIR",
		"R_HOME", "R_DEFAULT_PACKAGES", "R_CHECK_ENVIRON",
		"R_PROFILE", "R_PROFILE_USER", "R_ENVIRON", "R_ENVIRON_USER",
		"R_MAKEVARS_USER", "R_MAKEVARS_SITE", "r_makevars_user",
		"R_LIBS", "R_LIBS_USER", "R_LIBS_SITE", "R_LIBS_EXTRA", "r_libs_user",
		// Invalid variable names
		"", "1BAD", "A-B",
	}
	for _, name := range blocked {
		if catalogPassEnvAllowed(name) {
			t.Errorf("catalogPassEnvAllowed(%q) = true, want false", name)
		}
	}
}

func TestHasURICredentials(t *testing.T) {
	withCreds := []string{
		"postgres://u:p@h/db",
		"https://user:pass@example.org/api",
		"--dsn=redis://:pw@h:6379/0",
		"--url=postgres://u:p@h/db",
		"jdbc:postgresql://u:p@h:5432/omop",
		"mongodb+srv://u:p@cluster.example.org/db",
		"https://apikey:@api.example.org/v1",
		"postgres://user:p@ss@db.internal:5432/omop",
		"postgres://user:pa,ss@db.internal/omop",
		"https://safe.example.org:8443/api,postgres://u:p@h/db",
		"https://safe.example.org:8443,postgres://u:p@h/db",
		"https://user:pass@[::1]:8443/path",
		"-uhttps://u:p@h/db",
		"jdbc:postgresql://h/db?user=u&password=p",
		"jdbc:sqlserver://h:1433;user=sa;password=p",
		"JDBC:SQLSERVER://h:1433;USER=sa;PASSWORD=p",
		"jdbc:h2:mem:test;pwd=secret",
		"postgres://h/db?password=p",
		"postgres://h/db?user=u&PWD=p",
		"https://example.org/login?password=&pwd=secret",
		// Omitted-host URIs (valid in libpq for local sockets / host= query)
		"postgresql://alice:de,mo@/omop",
		"postgres://alice:secret@",
		"postgresql://alice:secret@?host=/var/run/postgresql",
		"postgresql://:secret@/omop",
		"postgresql://alice:p@ss@/omop",
		"postgresql://alice:de,mo@:5432/omop",
		"https://u:p@",
		// Percent-encoded URI query parameter names and passwords with ';'
		"postgresql://db/omop?pass%77ord=demo",
		"postgresql://db/omop?%70assword=demo",
		"postgresql://db/omop?%50%41%53%53%57%4F%52%44=demo",
		"postgresql://db/omop?user=alice&%70%77%64=secret",
		"postgresql://db/omop?ssl%70assword=keypw",
		"postgresql://db/omop?password=;demo",
		"postgresql://db/omop?password=a;b",
		"postgresql://db/omop?password=;&user=alice",
		"postgresql://db/omop?password=%3Bdemo",
		"postgresql://db/omop?foo=100%&password=demo",
		"postgresql://db/omop?password=100%secret",
		"postgresql://db/omop?pass%ZZord=demo",
		"postgresql:///omop?password=;demo",
		"postgresql://?pass%77ord=de,mo",
		"jdbc:postgresql://h/db?user=u&password=;demo",
		"jdbc:postgresql://h/db?user=u&pass%77ord=demo",
		"jdbc:h2:mem:test?pass%77ord=demo",
		// libpq keyword=value conninfo forms
		"password=;demo",
		"password=';demo'",
		"host=db.internal dbname=omop user=alice password=;demo",
		"host=db.internal dbname=omop password=';demo'",
		"host=db.internal password = 'a b;c'",
		"host=db.internal password='a\\'b'",
		"host=db.internal sslpassword=keypw",
		// JDBC brace-escaped, whitespace, '?', '#', unclosed-brace, and Oracle/MySQL/H2 forms
		"jdbc:sqlserver://h;applicationName={My App};user=sa;password=demo",
		"jdbc:sqlserver://h;applicationName={a}}b};password=demo",
		"jdbc:sqlserver://h;applicationName={a}}};password=demo",
		"jdbc:sqlserver://h;password={a;b}}c}",
		"jdbc:sqlserver://h;password={my;pass}}word}",
		"jdbc:sqlserver://h;password={}}}",
		"jdbc:sqlserver://h;password={unclosed",
		"jdbc:sqlserver://h;applicationName=My App;password=demo",
		"jdbc:sqlserver://h;applicationName=foo?bar;password=demo",
		"jdbc:sqlserver://h;applicationName=foo#bar;password=demo",
		"jdbc:sqlserver://h;applicationName={unclosed;password=demo",
		"jdbc:sqlserver://h;applicationName={foo}bar;password=demo",
		"jdbc:sqlserver://h;applicationName={foo;password=demo}bar;user=sa",
		"jdbc:sqlserver://h;;password=demo",
		"jdbc:sqlserver://h;flagOnly;password=demo",
		"jdbc:postgresql://host/db?applicationName=My App&password=demo",
		"jdbc:postgresql://host/db?applicationName=a#b&password=demo",
		"jdbc:postgresql://alice:de#mo@host/db",
		"jdbc:mysql://host:3306/db?user=u&password=p",
		"jdbc:h2:mem:test;INIT=CREATE SCHEMA IF NOT EXISTS s;PASSWORD=secret",
		"jdbc:oracle:thin:scott/tiger@//myhost:1521/myservicename",
		"jdbc:oracle:thin:scott/tiger@myhost:1521:orcl",
		"jdbc:oracle:thin:scott/p@ss@//myhost:1521/myservicename",
		"jdbc:oracle:thin:@//myhost:1521/myservicename?user=scott&password=tiger",
		"jdbc:foo://h/db;opt=1?user=u&password=demo",
		"jdbc:foo://h/db;opt=1?user=u&password=;demo",
		// JDBC URLs with ';' before '?' query parameters and literal braces in non-SQL-Server drivers
		"jdbc:postgresql://host/omop;archive?user=alice&password=demo",
		"jdbc:postgresql://host/db;param=1?user=alice&password=demo",
		"jdbc:postgresql://host/omop;archive?user=alice&pass%77ord=demo",
		"jdbc:postgresql://host/omop;archive?user=alice&password=;demo",
		"jdbc:mysql://host/db;foo?password=demo",
		"jdbc:h2:mem:test;MODE=PostgreSQL?password=demo",
		"jdbc:h2:mem:test;PASSWORD={}",
		"jdbc:h2:mem:test;USER={sa;PASSWORD=demo}",
		"jdbc:h2:mem:test;PASSWORD=?demo",
		"jdbc:h2:mem:test;USER=a b;PASSWORD=demo",
		"jdbc:h2:mem:test?archive;USER=sa;PASSWORD=demo",
		"jdbc:h2:mem:test?archive;USER=sa;PASSWORD=de,mo",
		"jdbc:h2:mem:test?100%;USER=sa;PASSWORD=demo",
		"jdbc:h2:mem:test?archive;USER=sa;AUTHREALM=ldap;AUTHZPWD=demo",
		"jdbc:h2:mem:test?archive;USER=sa;AUTHREALM=ldap;AUTHZPWD=de,mo",
		"jdbc:h2:mem:test;USER=sa;AUTHREALM=ldap;authzpwd=demo",
		"jdbc:mariadb://host/db;foo?password=demo",
		"jdbc:postgresql://host/db?sslkeypassword=secret",
		"jdbc:postgresql://host/db?truststorepassword=secret",
		"jdbc:postgresql://host/db?keystorepassword=secret",
		"jdbc:mysql://host/db?clientCertificateKeyPassword=secret",
		"jdbc:mysql://host/db?trustCertificateKeyPassword=secret",
		"jdbc:mysql://host/db?clientCertificateKeyStorePassword=secret",
		"jdbc:mysql://host/db?trustCertificateKeyStorePassword=secret",
		"jdbc:sqlserver://h;trustStorePassword=secret",
		"jdbc:sqlserver://h;keyStorePassword=secret",
		"https://example.org/api?proxypassword=secret",
		"https://example.org/api?proxy_password=secret",
		"https://example.org/api?passphrase=secret",
		"jdbc:postgresql://host/db?application_name=a;password=example,jdbc:h2:mem:test;AUTHZPWD=secret",
		"jdbc:sqlserver://h;archive?user=alice&password=demo",
		"jdbc:sqlserver://h;archive?user={alice&password=demo}",
		"jdbc:sqlserver://h?foo=bar;password=demo",
		"jdbc:sqlserver://h?archive;user=sa;password=demo",
		"jdbc:sqlserver://h?100%;user=sa;password=demo",
		"JDBC:SQLServer://h;password={a;b}}c}",
		// PostgreSQL / libpq and datastore URIs with '#' (not a fragment delimiter)
		"postgresql://db/omop?application_name=a#b&password=demo",
		"postgresql://alice:de#mo@/omop",
		"postgres://alice:de#mo@/omop",
		"postgres://alice:de#mo@db/omop",
		"postgresql://alice:de#mo@db/omop",
		"postgres://db/omop?application_name=a#b&password=demo",
		"postgresql://db/omop?password=a#b",
		"postgresql://db/omop?password=#b",
		"postgresql://db/omop?options=-c search_path=cdm,public&password=demo",
		"postgresql://db/omop#foo?password=demo",
		"POSTGRESQL://db/omop?application_name=a#b&password=demo",
		"redis://user:p#ss@host:6379/0",
		"amqp://user:p#ss@host/vhost",
		"mongodb://user:p#ss@host/db",
		// Expanding/shrinking Unicode characters before URI/JDBC prefixes
		"Ⱥjdbc:sqlserver://h;password=demo",
		"Ⱦjdbc:sqlserver://h;password=demo",
		"İjdbc:sqlserver://h;password=demo",
		"Kjdbc:sqlserver://h;password=demo",
		"ȺJDBC:SQLSERVER://h;PASSWORD=demo",
		"Ⱥpostgresql://u:p@h/db",
		"İpostgresql://db/omop?application_name=a#b&password=demo",
		"Ⱦpostgres://alice:de#mo@/omop",
	}
	for _, value := range withCreds {
		if !hasURICredentials(value) {
			t.Errorf("hasURICredentials(%q) = false, want true", value)
		}
	}

	safe := []string{
		"",
		"https://example.org:8443/path",
		"https://example.org:8443/path?email=alice@example.org",
		"https://example.org:8443/path#user:pass@host",
		"https://example.org/reset?password_policy=strict",
		"https://example.org/reset?pass%77ord_policy=strict",
		"https://example.org/search?q=100%",
		"https://example.org/login?password=",
		"https://example.org/login?pass%77ord=",
		"https://example.org/login?password=&user=alice",
		"jdbc:sqlserver://h:1433;password=;user=sa",
		"https://example.org/login?password=#frag",
		"https://example.org/login?password= --other",
		"https://user@example.org:8443/path",
		"postgresql://alice@/omop",
		"postgresql://:@/omop",
		"postgresql://db/omop?passfile=/home/user/.pgpass",
		"host=db.internal dbname=omop options='-c search_path=cdm,public'",
		"host=db.internal dbname=omop password=''",
		"host=db.internal dbname=omop passfile=/home/user/.pgpass",
		"https://example.org:8443 --email alice@example.org",
		"https://a.example.org:8443,https://b.example.org:9443",
		"https://[::1]:8443/path",
		"alice@example.org",
		"PGOPTIONS=-c search_path=cdm,public",
		"-c search_path=cdm,public",
		"db1.omop.internal,db2.omop.internal",
		"://u:p@h",
		"123://u:p@h",
		"https://:@example.org/path",
		// Non-secret JDBC URLs (including braced ';'/'?'/'@', Oracle, MySQL, H2)
		"jdbc:sqlserver://h;applicationName={foo;password=example};user=sa",
		"jdbc:sqlserver://h;applicationName={a}}b;password=example};user=sa",
		"jdbc:sqlserver://h;applicationName={foo?bar&password=example};user=sa",
		"jdbc:sqlserver://h;applicationName={alice:bob@host};user=sa",
		"jdbc:sqlserver://h:1433;user=alice@example.org",
		"jdbc:sqlserver://h;applicationName=foo?bar;user=sa",
		"jdbc:sqlserver://h;applicationName=foo?100%;user=sa",
		"jdbc:sqlserver://h;applicationName={unclosed;user=sa",
		"jdbc:sqlserver://h;password={};user=sa",
		"jdbc:oracle:thin:@//myhost:1521/myservicename",
		"jdbc:oracle:thin:@myhost:1521:orcl",
		"jdbc:oracle:thin:scott@myhost:1521:orcl",
		"jdbc:oracle:thin:scott/@myhost:1521:orcl",
		"jdbc:oracle:thin:/@tnsalias",
		"jdbc:oracle:thin:@(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=h)(PORT=1521))(CONNECT_DATA=(SERVICE_NAME=s)))",
		"jdbc:mysql://host:3306/db?useSSL=true",
		"jdbc:h2:mem:test;DB_CLOSE_DELAY=-1",
		"jdbc:h2:mem:test;USER=sa;CIPHER=AES",
		"jdbc:h2:mem:test;USER=sa;AUTHREALM=ldap;AUTHZPWD=",
		"jdbc:h2:mem:test?archive;USER=sa;CIPHER=AES",
		"jdbc:h2:mem:test?100%;USER=sa",
		"jdbc:h2:mem:test;FOO=a?100%;USER=sa",
		"jdbc:h2:mem:test;USER=sa;PASSWORDFILE=/tmp/pass",
		"jdbc:sqlserver://h?archive;user=sa",
		"jdbc:sqlserver://h?100%;user=sa",
		"jdbc:postgresql://host/omop;archive?user=alice",
		"jdbc:postgresql://host/db?application_name=a;password=example",
		"JDBC:PostgreSQL://host/db?application_name=a;password=example",
		"jdbc:postgresql://host/db?application_name=a;user=alice",
		"jdbc:postgresql://host/db?usepassword=true",
		"jdbc:postgresql://host/db?passwordfile=/etc/pgpass",
		"jdbc:mysql://host/db?sessionVariables=a;password=example",
		"jdbc:mariadb://host/db?sessionVariables=a;password=example",
		"JDBC:SQLServer://h;applicationName={foo;password=example};user=sa",
		"jdbc:sqlserver://h;applicationName={foo?password=bar};user=sa",
		// Non-PostgreSQL RFC 3986 fragments and safe PostgreSQL URIs
		"https://docs.example.com/page#user:pass@host",
		"https://example.com/path?foo=1#password=notasecret",
		"https://docs.example.com#user:pass@host",
		"postgresql://db/omop?application_name=a#b",
		"postgresql://db/omop?options=-c search_path=cdm,public",
		"postgresql://db/omop#user:pass@host",
		"postgres://db:5432 --email alice@example.org",
		// Expanding/shrinking Unicode characters must not panic
		"Ⱥjdbc:",
		"Ⱦjdbc:",
		"İjdbc:",
		"Kjdbc:",
		"Ⱥ://u:p@h",
		"İ://u:p@h",
		"Ⱥpassword=demo",
		"İpassword=demo",
		"Ⱦpassword=demo",
	}
	for _, value := range safe {
		if hasURICredentials(value) {
			t.Errorf("hasURICredentials(%q) = true, want false", value)
		}
	}
}

func TestMergeUnique(t *testing.T) {
	a := []string{"DISPLAY", "PGHOST"}
	b := []string{"PGHOST", "USAGI_INDEX_DIR", "PGHOST"}
	got := mergeUnique(a, b)
	want := []string{"DISPLAY", "PGHOST", "USAGI_INDEX_DIR"}
	if !slices.Equal(got, want) {
		t.Errorf("mergeUnique = %q, want %q", got, want)
	}
	if !slices.Equal(a, []string{"DISPLAY", "PGHOST"}) || !slices.Equal(b, []string{"PGHOST", "USAGI_INDEX_DIR", "PGHOST"}) {
		t.Errorf("mergeUnique mutated inputs: %q, %q", a, b)
	}
	if got := mergeUnique(nil, []string{}); got != nil {
		t.Errorf("mergeUnique(empty) = %q, want nil", got)
	}
}

func TestReadLaunchSettingsPassEnv(t *testing.T) {
	c := container{
		tool: "usagi", version: "1.4.3",
		passEnv: []string{"PGHOST", "USAGI_INDEX_DIR", "PGPASSWORD", "LD_PRELOAD", "R_LIBS_USER", "PGHOST"},
	}
	for _, verb := range []string{"exec", "shell"} {
		t.Run(verb+" merges allowed catalog passEnv", func(t *testing.T) {
			cfg := config{overrides: map[string]string{"apptainer_pass_env": `["DISPLAY","PGHOST","DISPLAY"]`}}
			s, err := readLaunchSettings(cfg, verb, c)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"DISPLAY", "PGHOST", "USAGI_INDEX_DIR"}
			if !slices.Equal(s.passEnv, want) {
				t.Errorf("passEnv = %q, want %q", s.passEnv, want)
			}
			if !s.catalogPassEnv["USAGI_INDEX_DIR"] || s.catalogPassEnv["PGHOST"] || s.catalogPassEnv["DISPLAY"] {
				t.Errorf("catalogPassEnv = %v, want only USAGI_INDEX_DIR", s.catalogPassEnv)
			}
		})
		t.Run(verb+" respects use_catalog_args false", func(t *testing.T) {
			cfg := config{overrides: map[string]string{"use_catalog_args": "false", "apptainer_pass_env": `["DISPLAY","DISPLAY"]`}}
			s, err := readLaunchSettings(cfg, verb, c)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"DISPLAY"}
			if !slices.Equal(s.passEnv, want) {
				t.Errorf("passEnv = %q, want %q", s.passEnv, want)
			}
			if len(s.catalogPassEnv) != 0 {
				t.Errorf("catalogPassEnv = %v, want empty", s.catalogPassEnv)
			}
		})
	}
	t.Run("envArgs deduplicates passEnv directly", func(t *testing.T) {
		t.Setenv("PGHOST", "db.local")
		got, gotEnv, err := envArgs(launchSettings{passEnv: []string{"PGHOST", "PGHOST"}})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"--env", "PGHOST=db.local"}; !slices.Equal(got, want) {
			t.Errorf("envArgs args = %q, want %q", got, want)
		}
		if len(gotEnv) != 0 {
			t.Errorf("envArgs env = %+v, want empty", gotEnv)
		}
	})
	t.Run("envArgs skips catalog URI credentials but allows explicit apptainer_pass_env", func(t *testing.T) {
		t.Setenv("CAT_CRED", "postgres://user:p$ss,1@db/omop")
		t.Setenv("CAT_SAFE", "https://atlas.example.org:8443/WebAPI")
		t.Setenv("USER_CRED", "postgres://user:secret@db/omop")
		got, gotEnv, err := envArgs(launchSettings{
			passEnv:        []string{"USER_CRED", "CAT_CRED", "CAT_SAFE"},
			catalogPassEnv: map[string]bool{"CAT_CRED": true, "CAT_SAFE": true},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"--env", "USER_CRED=postgres://user:secret@db/omop",
			"--env", "CAT_SAFE=https://atlas.example.org:8443/WebAPI",
		}
		if !slices.Equal(got, want) {
			t.Errorf("envArgs args = %q, want %q", got, want)
		}
		if len(gotEnv) != 0 {
			t.Errorf("envArgs env = %+v, want empty", gotEnv)
		}
	})
}
