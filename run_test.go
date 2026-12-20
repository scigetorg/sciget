package main

import (
	"errors"
	"io/fs"
	"os"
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
		{name: "display with a comma", verb: "shell", env: map[string]string{"DISPLAY": "a,B=b"},
			wantErr: `cannot pass DISPLAY to the container: its value contains ","`},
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
		{name: "xauthority file", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "file",
			want: []string{"apptainer", "--silent", "shell", "--bind", "<xauth>:<xauth>:ro", "--env", "XAUTHORITY=<xauth>", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "xauthority missing", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "missing",
			want: []string{"apptainer", "--silent", "shell", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "xauthority directory", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "dir",
			want: []string{"apptainer", "--silent", "shell", "--nv", "--bind", "/dev/fuse", "/s/fsl.simg"}},
		{name: "xauthority with a colon", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "a:b",
			wantErr: `cannot bind XAUTHORITY into the container: its value contains ":"`},
		{name: "xauthority with a comma", verb: "shell", verbArgs: []string{"{xauthority}"}, xauthority: "a,b",
			wantErr: `cannot pass XAUTHORITY to the container: its value contains ","`},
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
			got, err := apptainerArgs(s, tt.verb, "/s/fsl.simg", []string{"bet", "--help"})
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
				t.Errorf("apptainerArgs() = %q\nwant %q", got, want)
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
		"WEBAPI_URL", "OHDSI_SHINY_PORT", "OHDSI_SHINY_HOST", "NEURODESK_WEBAPP_PORT",
		"EUNOMIA_DATA_FOLDER", "DATABASECONNECTOR_JAR_FOLDER", "SYNTHEA_HEAP",
		// Non-secret variables that must not false-positive
		"AWS_REGION", "AWS_PROFILE", "DOCKER_HOST", "GITHUB_WORKSPACE",
		"PATIENT_COUNT", "PATCH_LEVEL", "PATTERN_DIR", "TWO_PASS_MODE",
	}
	for _, name := range allowed {
		if !catalogPassEnvAllowed(name) {
			t.Errorf("catalogPassEnvAllowed(%q) = false, want true", name)
		}
	}

	blocked := []string{
		// Secrets / credentials (including mixed case)
		"PGPASSWORD", "pgpassword", "PgPassword", "DB_PASSWORD_PROD", "MY_PASSWD",
		"DB_PASS", "PG_PASS", "CDM_PWD", "OMOP_DATABASE_URL", "OMOP_DATABASE_URI",
		"CDM_CONNECTION_STRING", "DB_CONN_STRING", "CDM_DSN", "AWS_ACCESS_KEY_ID",
		"SSH_PASSPHRASE", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "OHDSI_WEBAPI_TOKEN",
		"MY_PAT", "PAT", "API_KEY", "OPENAI_API_KEY", "APP_APIKEY", "PRIVATE_KEY", "MY_PRIVATE_KEY",
		"ACCESS_KEY", "AUTH_KEY", "SESSION_KEY",
		"CLIENT_SECRET", "DB_CREDENTIALS", "DATABASE_URL", "DATABASE_URI",
		"MYSQL_PWD", "KUBECONFIG", "NETRC", "KRB5CCNAME",
		"GOOGLE_APPLICATION_CREDENTIALS", "AUTHORIZATION", "HTTP_COOKIE", "AUTH_BEARER",
		// Reserved host / runtime / R injection variables
		"PATH", "HOME", "LD_PRELOAD", "LD_LIBRARY_PATH", "APPTAINER_BIND",
		"SINGULARITY_BIND", "SCIGET_CONFIG", "BASH_ENV", "JAVA_TOOL_OPTIONS",
		"_JAVA_OPTIONS", "PYTHONPATH", "HTTP_PROXY", "HTTPS_PROXY", "SSL_CERT_FILE",
		"XAUTHORITY", "DISPLAY", "TMPDIR",
		"R_HOME", "R_DEFAULT_PACKAGES",
		"R_PROFILE", "R_PROFILE_USER", "R_ENVIRON", "R_ENVIRON_USER",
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
		})
	}
	t.Run("envArgs deduplicates passEnv directly", func(t *testing.T) {
		t.Setenv("PGHOST", "db.local")
		got, err := envArgs(launchSettings{passEnv: []string{"PGHOST", "PGHOST"}})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"--env", "PGHOST=db.local"}; !slices.Equal(got, want) {
			t.Errorf("envArgs = %q, want %q", got, want)
		}
	})
}
