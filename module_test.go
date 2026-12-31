package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestModuleCommands(t *testing.T) {
	tests := []struct {
		name        string
		list        commandList
		excludes    []string
		wantNames   []string
		wantSkipped []string
	}{
		{name: "excludes apply to found names only",
			list:     commandList{Found: []string{"bet", "bash", "conda"}, Kept: []string{"conda"}},
			excludes: []string{"bash", "conda"}, wantNames: []string{"bet", "conda"}},
		{name: "sorted without duplicates",
			list: commandList{Found: []string{"b", "a", "b"}, Kept: []string{"a"}}, wantNames: []string{"a", "b"}},
		{name: "unsafe names skipped",
			list:      commandList{Found: []string{"ok_1.2+x-y", "$(id)", ".hidden", "-n", "a b", "a:b", "é"}},
			wantNames: []string{"ok_1.2+x-y"}, wantSkipped: []string{"$(id)", "-n", ".hidden", "a b", "a:b", "é"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			names, skipped := moduleCommands(tt.list, tt.excludes)
			if !reflect.DeepEqual(names, tt.wantNames) || !reflect.DeepEqual(skipped, tt.wantSkipped) {
				t.Errorf("got %q, skipped %q; want %q, skipped %q", names, skipped, tt.wantNames, tt.wantSkipped)
			}
		})
	}
}

func TestLuaString(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain", in: "fsl 6", want: `"fsl 6"`},
		{name: "quote and backslash", in: `a"b\c`, want: `"a\"b\\c"`},
		{name: "newline cannot end the line", in: "a\n\")os.exit()--", want: `"a\010\")os.exit()--"`},
		{name: "escape before a digit", in: "\x001", want: `"\0001"`},
		{name: "UTF-8 kept", in: "café", want: `"café"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := luaString(tt.in); got != tt.want {
				t.Errorf("luaString(%q) = %s, want %s", tt.in, got, tt.want)
			}
		})
	}
}

func TestWriteModule(t *testing.T) {
	tests := []struct {
		name        string
		catalog     string // the catalog's name; neuro when empty
		env         []string
		wantEnv     string // the setenv lines
		wantSkipped []string
	}{
		{name: "BASEPATH gives the path inside the container", env: []string{"FSLDIR=BASEPATH/opt/fsl", "MODE=fast"},
			wantEnv: "setenv(\"FSLDIR\", \"/opt/fsl\")\nsetenv(\"MODE\", \"fast\")\n"},
		{name: "bad name skipped", env: []string{"1X=a", "X-Y=b"},
			wantSkipped: []string{`setting "1X": not a variable name`, `setting "X-Y": not a variable name`}},
		{name: "host variables skipped", env: []string{"PATH=/bin", "path=/bin", "PYTHONPATH=/x", "LD_PRELOAD=/x.so", "BASH_ENV=/x",
			"LMOD_RC=/x", "APPTAINERENV_X=1", "SINGULARITYENV_X=1", "ENV=/x", "HOME=/x", "SHELL=/x", "PS1=$", "PS4=+", "PROMPT_COMMAND=x", "ZDOTDIR=/x", "PROMPT=$",
			"PSYCHO=ok", "FREESURFER_HOME=/opt/fs", "MYENV=1"},
			wantEnv: "setenv(\"PSYCHO\", \"ok\")\nsetenv(\"FREESURFER_HOME\", \"/opt/fs\")\nsetenv(\"MYENV\", \"1\")\n",
			wantSkipped: []string{`setting "PATH": reserved on the host`, `setting "path": reserved on the host`,
				`setting "PYTHONPATH": reserved on the host`, `setting "LD_PRELOAD": reserved on the host`,
				`setting "BASH_ENV": reserved on the host`, `setting "LMOD_RC": reserved on the host`,
				`setting "APPTAINERENV_X": reserved on the host`, `setting "SINGULARITYENV_X": reserved on the host`,
				`setting "ENV": reserved on the host`, `setting "HOME": reserved on the host`,
				`setting "SHELL": reserved on the host`, `setting "PS1": reserved on the host`,
				`setting "PS4": reserved on the host`, `setting "PROMPT_COMMAND": reserved on the host`,
				`setting "ZDOTDIR": reserved on the host`, `setting "PROMPT": reserved on the host`}},
		{name: "settings that change host programs skipped",
			env: []string{"JAVA_TOOL_OPTIONS=x", "PYTHONSTARTUP=x", "NODE_OPTIONS=x", "PERL5OPT=x", "DYLD_INSERT_LIBRARIES=x", "GIT_DIR=x", "XDG_CONFIG_HOME=x", "SCIGET_CONFIG=x", "TERM=x", "TMPDIR=x", "HTTP_PROXY=x", "DISPLAY=x", "ANTSPATH=x", "MY_PRELOAD=x", "MY_OPTIONS=x", "SUDO_ASKPASS=x", "MY_EDITOR=x", "MY_PAGER=x", "USER=x", "IFS=x", "MAKEFLAGS=x", "term=x",
				"FSLDIR=/opt/fsl", "SPMMCRCMD=/opt/spm", "FORCE_SPMMCR=1", "DEEPWMH_MODEL_DIR=/opt/m"},
			wantEnv: "setenv(\"FSLDIR\", \"/opt/fsl\")\nsetenv(\"SPMMCRCMD\", \"/opt/spm\")\n" +
				"setenv(\"FORCE_SPMMCR\", \"1\")\nsetenv(\"DEEPWMH_MODEL_DIR\", \"/opt/m\")\n",
			wantSkipped: []string{`setting "JAVA_TOOL_OPTIONS": reserved on the host`, `setting "PYTHONSTARTUP": reserved on the host`, `setting "NODE_OPTIONS": reserved on the host`, `setting "PERL5OPT": reserved on the host`, `setting "DYLD_INSERT_LIBRARIES": reserved on the host`, `setting "GIT_DIR": reserved on the host`, `setting "XDG_CONFIG_HOME": reserved on the host`, `setting "SCIGET_CONFIG": reserved on the host`, `setting "TERM": reserved on the host`, `setting "TMPDIR": reserved on the host`, `setting "HTTP_PROXY": reserved on the host`, `setting "DISPLAY": reserved on the host`, `setting "ANTSPATH": reserved on the host`, `setting "MY_PRELOAD": reserved on the host`, `setting "MY_OPTIONS": reserved on the host`, `setting "SUDO_ASKPASS": reserved on the host`, `setting "MY_EDITOR": reserved on the host`, `setting "MY_PAGER": reserved on the host`, `setting "USER": reserved on the host`, `setting "IFS": reserved on the host`, `setting "MAKEFLAGS": reserved on the host`, `setting "term": reserved on the host`}},
		{name: "shell variables that run code skipped", env: []string{"RANDOM=x", "SECONDS=x", "OPTIND=x", "HISTCMD=x", "COLUMNS=x", "PPID=x", "UID=x", "SHELLOPTS=x", "POSIXLY_CORRECT=x", "BASHOPTS=x", "ZSH_EVAL_CONTEXT=x", "precmd_functions=x", "FSLDIR=/opt/fsl"},
			wantEnv:     "setenv(\"FSLDIR\", \"/opt/fsl\")\n",
			wantSkipped: []string{`setting "RANDOM": reserved on the host`, `setting "SECONDS": reserved on the host`, `setting "OPTIND": reserved on the host`, `setting "HISTCMD": reserved on the host`, `setting "COLUMNS": reserved on the host`, `setting "PPID": reserved on the host`, `setting "UID": reserved on the host`, `setting "SHELLOPTS": reserved on the host`, `setting "POSIXLY_CORRECT": reserved on the host`, `setting "BASHOPTS": reserved on the host`, `setting "ZSH_EVAL_CONTEXT": reserved on the host`, `setting "precmd_functions": reserved on the host`}},
		{name: "CA bundle and glibc tunables skipped", env: []string{"SSL_CERT_DIR=/x", "CURL_CA_BUNDLE=/x", "AWS_CA_BUNDLE=/x", "GLIBC_TUNABLES=glibc.malloc.check=1", "FSLDIR=/opt/fsl"},
			wantEnv:     "setenv(\"FSLDIR\", \"/opt/fsl\")\n",
			wantSkipped: []string{`setting "SSL_CERT_DIR": reserved on the host`, `setting "CURL_CA_BUNDLE": reserved on the host`, `setting "AWS_CA_BUNDLE": reserved on the host`, `setting "GLIBC_TUNABLES": reserved on the host`}},
		{name: "a catalog name with a space, a quote and $( )", catalog: "My Lab's $(id)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, store := localCatalog(t)
			if tt.catalog != "" {
				c.catalog = tt.catalog
			}
			base := filepath.Dir(store)
			moduleDir := filepath.Join(base, "modules")
			// The fake sciget prints each argument it gets on its own line.
			sciget := filepath.Join(base, "fake sciget")
			if err := os.WriteFile(sciget, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{
				"cache_dir": filepath.Join(base, "cache"), "container_dir": store,
				"module_dir": moduleDir, "module_sciget": sciget, "finder_excludes": `["bash"]`,
			}); err != nil {
				t.Fatal(err)
			}
			cfg, err := readConfig()
			if err != nil {
				t.Fatal(err)
			}
			wrappers := filepath.Join(moduleDir, ".wrappers", c.catalog, "fsl", "6.0.3", "20200905")
			// A wrapper left by an earlier run, and another build's folder,
			// must go.
			olderDir := filepath.Join(filepath.Dir(wrappers), "20190101")
			for _, dir := range []string{wrappers, olderDir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(wrappers, "oldtool"), nil, 0o755); err != nil {
				t.Fatal(err)
			}

			list := commandList{Found: []string{"bet", "bash", "$(id)"}, Kept: []string{"conda"}, Env: tt.env, Help: "FSL\nhelp"}
			info, err := writeModule(cfg, c, list)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"bet", "conda"}; !reflect.DeepEqual(info.commands, want) {
				t.Errorf("commands = %q, want %q", info.commands, want)
			}
			wantSkipped := append([]string{`command "$(id)": not a safe command name`}, tt.wantSkipped...)
			if !reflect.DeepEqual(info.skipped, wantSkipped) {
				t.Errorf("skipped = %q, want %q", info.skipped, wantSkipped)
			}

			got, err := os.ReadFile(filepath.Join(moduleDir, c.catalog, "fsl", "6.0.3.lua"))
			if err != nil {
				t.Fatal(err)
			}
			want := "-- Written by sciget install, which rewrites it.\n" +
				"help(\"FSL\\010help\")\n" +
				"whatis(\"Container: fsl_6.0.3_20200905\")\n" +
				"whatis(\"Commands: bet conda\")\n" +
				"prepend_path(\"PATH\", " + luaString(wrappers) + ")\n" +
				tt.wantEnv
			if string(got) != want {
				t.Errorf("modulefile:\n%s\nwant:\n%s", got, want)
			}

			if _, err := os.Stat(olderDir); err == nil {
				t.Error("another build's wrapper folder was left")
			}
			entries, err := os.ReadDir(wrappers)
			if err != nil {
				t.Fatal(err)
			}
			var files []string
			for _, e := range entries {
				files = append(files, e.Name())
			}
			if want := []string{"bet", "conda"}; !reflect.DeepEqual(files, want) {
				t.Errorf("wrappers = %q, want %q", files, want)
			}
			// The wrapper passes its arguments through untouched.
			out, err := exec.Command(filepath.Join(wrappers, "bet"), "a b", "$(id)", "").Output()
			if err != nil {
				t.Fatal(err)
			}
			if want := "apptainer\nexec\n--catalog\n" + c.catalog + "\n--\nfsl/6.0.3\nbet\na b\n$(id)\n\n"; string(out) != want {
				t.Errorf("wrapper ran sciget with %q, want %q", out, want)
			}
			// The printed module use line names the folder, as a shell reads it.
			line, err := moduleUseLine(cfg, c.catalog)
			if err != nil {
				t.Fatal(err)
			}
			out, err = exec.Command("sh", "-c", `module() { printf '%s\n' "$@"; }; `+line).Output()
			if err != nil {
				t.Fatal(err)
			}
			if want := "use\n" + filepath.Join(moduleDir, c.catalog) + "\n"; string(out) != want {
				t.Errorf("%s ran module with %q, want %q", line, out, want)
			}
		})
	}
}

func TestOutdatedModules(t *testing.T) {
	tests := []struct {
		name      string
		buildDate string // the module's build; no module when empty
		shadowed  bool   // another catalog, ahead of neuro, also lists fsl/6.0.3
		want      []string
	}{
		{name: "no module"},
		{name: "module of the catalog's build", buildDate: "20200905"},
		{name: "module of another build", buildDate: "20190101", want: []string{"neuro fsl/6.0.3"}},
		{name: "module of a shadowed container", buildDate: "20190101", shadowed: true, want: []string{"neuro fsl/6.0.3"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, cat, store := localCatalog(t)
			base := filepath.Dir(store)
			cacheDir := filepath.Join(base, "cache")
			if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{
				"cache_dir": cacheDir, "container_dir": store, "module_dir": filepath.Join(base, "modules"),
			}); err != nil {
				t.Fatal(err)
			}
			cfg, err := readConfig()
			if err != nil {
				t.Fatal(err)
			}
			if tt.shadowed {
				lab := catalog{Name: "lab", URL: exampleURL("lab"), Use: true}
				path, err := catalogListPath()
				if err != nil {
					t.Fatal(err)
				}
				if err := writeCatalogList(path, []catalog{lab, cat}, false); err != nil {
					t.Fatal(err)
				}
				dir := lab.dir(cacheDir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "apps.json"), []byte(`{"fsl":{"apps":{"fsl 6.0.3":{"version":"20200905"}}}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.buildDate != "" {
				c.buildDate = tt.buildDate
				if _, err := writeModule(cfg, c, commandList{Found: []string{"bet"}}); err != nil {
					t.Fatal(err)
				}
			}
			outdated, err := outdatedModules(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, c := range outdated {
				got = append(got, c.catalog+" "+c.name())
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("outdatedModules = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOMOPCommandsAndEnv(t *testing.T) {
	excludes, err := config{}.getList("finder_excludes")
	if err != nil {
		t.Fatal(err)
	}
	omopCommands := []string{
		"R", "Rscript", "dbt", "ohdsi-shiny", "rabbitInAHat",
		"sqlfluff", "synthea", "usagi", "usagi-build-index", "whiteRabbit",
	}
	names, skipped := moduleCommands(commandList{Found: omopCommands}, excludes)
	if len(skipped) != 0 {
		t.Errorf("unexpected skipped OMOP commands: %q", skipped)
	}
	if !reflect.DeepEqual(names, omopCommands) {
		t.Errorf("OMOP commands = %q, want %q", names, omopCommands)
	}

	omopEnv := []string{
		"USAGI_INDEX_DIR=/shared/usagi",
		"USAGI_WORK_DIR=/tmp/usagi",
		"USAGI_HEAP=4g",
		"WHITERABBIT_EXTRA_JDBC_DIR=/shared/jdbc",
		"WHITERABBIT_HEAP=4g",
		"DBT_PROFILES_DIR=/shared/dbt",
		"PGHOST=db.internal",
		"PGPORT=5432",
		"PGDATABASE=omop",
		"PGUSER=researcher",
		"PGSSLMODE=require",
		"PGPASSFILE=/home/user/.pgpass",
		"WEBAPI_URL=https://atlas.example.org/WebAPI",
		"OHDSI_SHINY_PORT=3838",
		"OHDSI_SHINY_HOST=127.0.0.1",
		"NEURODESK_WEBAPP_PORT=8080",
		"EUNOMIA_DATA_FOLDER=/shared/eunomia",
		"DATABASECONNECTOR_JAR_FOLDER=/shared/jdbc",
		"SYNTHEA_HEAP=4g",
	}
	settings, skippedEnv := hostSettings(commandList{Env: omopEnv})
	if len(skippedEnv) != 0 {
		t.Errorf("unexpected skipped OMOP env settings: %q", skippedEnv)
	}
	if !reflect.DeepEqual(settings, omopEnv) {
		t.Errorf("OMOP hostSettings = %q, want %q", settings, omopEnv)
	}
}
