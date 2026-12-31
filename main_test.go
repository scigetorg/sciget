package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testCatalog is one catalog a TestRun row registers.
type testCatalog struct {
	name   string
	url    string // exampleURL(name), or the test server's, when empty
	domain string
	apps   string // apps.json in its cache dir; none when empty
	dir    string
	layout string
	unused bool // registered with "use": false
	// noMirrors leaves downloadUrls out of its cached catalog.json.
	noMirrors bool
	// init makes its cached catalog.json a module catalog's, with this init.
	init string
}

// exampleDir holds the catalog JSONs exampleURL writes.
var exampleDir string

// testCatalogJSON is the catalog JSON of every test catalog.
const testCatalogJSON = `{"schemaVersion": 1, "appJsonUrl": "apps.json", "downloadUrls": ["https://example.org/{file}"]}`

// TestMain points the system layer at an empty folder, so no test reads
// the real /etc/sciget, and makes the folder exampleURL writes in.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sciget-system-")
	if err != nil {
		panic(err)
	}
	systemDir = dir
	if exampleDir, err = os.MkdirTemp("", "sciget-examples-"); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.RemoveAll(exampleDir)
	os.Exit(code)
}

// setSystemDir points the system layer at dir for one test.
func setSystemDir(t *testing.T, dir string) {
	t.Helper()
	old := systemDir
	systemDir = dir
	t.Cleanup(func() { systemDir = old })
}

// exampleDomains returns the path of a local domains file with the keys
// eeg and neuro, writing it and each one's apps.json beside it if needed.
func exampleDomains(eeg, neuro string) string {
	dir := filepath.Join(exampleDir, "domains")
	files := map[string]string{
		"domains.json": `{"schemaVersion": 1, "domains": {
			"eeg": {"appJsonUrl": "eeg/apps.json", "downloadUrls": ["https://example.org/{file}"]},
			"neuro": {"appJsonUrl": "neuro/apps.json", "downloadUrls": ["https://example.org/{file}"], "registry": "x"}}}`,
		"eeg/apps.json":   eeg,
		"neuro/apps.json": neuro,
	}
	for name, data := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			panic(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			panic(err)
		}
	}
	return filepath.Join(dir, "domains.json")
}

// exampleURL returns the path of a local catalog JSON for name, writing it
// if needed. A testCatalog gets it when no URL is given and nothing is
// served.
func exampleURL(name string) string {
	path := filepath.Join(exampleDir, name, "catalog.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(path, []byte(testCatalogJSON), 0o644); err != nil {
		panic(err)
	}
	return path
}

func TestRun(t *testing.T) {
	oldArch := hostArch
	hostArch = "amd64"
	t.Cleanup(func() { hostArch = oldArch })
	const helpText = "Usage:\n  sciget [flags]\n  sciget [command]\n"
	const usageHint = "\nRun 'sciget help' for usage.\n"
	const fslCatalog = `{"fsl": {"categories": ["image registration"], "apps": {
		"fsl 6.0.3": {"version": "20200905", "exec": ""},
		"fsleyesGUI-fsl 6.0.3": {"version": "20200905", "exec": "fsleyes"},
		"fsl 6.0.3 arm64": {"version": "20260101", "image": "fsl_6.0.3_arm64", "show_in_applist": false}}}}`
	const labCatalog = `{"fsl": {"apps": {"fsl 6.0.3": {"version": "20240101"}}}}`
	const labCatalogJSONApps = `{"eeg": {"apps": {"eeg 1.0": {"version": "20240101"}}}}`
	const fslCatalogJSONApps = `{"fsl": {"apps": {"fsl 6.0.3": {"version": "20200905"}}}}`
	fslTool := sessionTool{Catalog: "neuroimaging", Name: "fsl/6.0.3", Commands: []string{"bet", "flirt"}}
	antsTool := sessionTool{Catalog: "neuroimaging", Name: "ants/2.5", Commands: []string{"bet"}}
	const hiddenCatalog = `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1", "show_in_applist": false}}}}`
	const armCatalog = `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1", "architecture": "aarch64"}}}}`
	mirrorURL := exampleURL("mirror")
	labURL := exampleURL("lab")
	const noCatalogs = "sciget: no catalogs; run 'sciget catalog add <name> <url>'\n"
	const noneInUse = "sciget: no catalogs in use; run 'sciget catalog use <name>'\n"
	neuroimaging := []testCatalog{{name: "neuroimaging", apps: fslCatalog}}
	const fslStored = "fsl_6.0.3_20200905/fsl_6.0.3_20200905.simg"
	const fslPrompt = "--env 'PS1=[fsl/6.0.3] Apptainer> ' " // a dry run's prompt argument
	const gromacsCatalog = `{"gromacs": {"apps": {"gromacs 2025.2": {"version": "20250101"}}}}`
	const gromacsStored = "gromacs_2025.2_20250101/gromacs_2025.2_20250101.simg"
	const moduleApps = `[{"name": "gromacs", "version": "2025.2", "description": "Molecular dynamics", "categories": ["chemistry"],
		"modules": ["EESSI/2025.06", "GROMACS/2025.2-foss-2025a"]}]`
	const gpuApps = `[{"name": "gromacs", "version": "2026.2", "modules": ["EESSI/2025.06", "GROMACS/2026.2-foss-2025b"]},
		{"name": "gromacs", "version": "2026.2-cuda", "gpu": "cuda", "modules": ["EESSI/2025.06", "GROMACS/2026.2-foss-2025b-CUDA-12.9.1"]}]`
	const guiApps = `[{"name": "octave", "version": "11.1.0", "modules": ["EESSI/2025.06", "Octave/11.1.0-foss-2025b"],
		"launchers": [{"label": "GNU Octave", "exec": "octave --gui"}, {"label": "Octave CLI", "exec": "octave"}]}]`
	const fuseCatalog = `{"fsl": {"apps": {"fsl 6.0.3": {"version": "20200905", "apptainer_args": ["--bind", "/dev/fuse"]}}}}`
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	physicalCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	domainsURL := exampleDomains(labCatalogJSONApps, fslCatalogJSONApps)
	badURL := filepath.Join(exampleDir, "bad.json")
	if err := os.WriteFile(badURL, []byte(`{"appJsonUrl": "apps.json"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	moduleURL := filepath.Join(exampleDir, "module.json")
	if err := os.WriteFile(moduleURL, []byte(`{"schemaVersion": 2, "init": "/cvmfs/software.eessi.io/x/init/bash", "appJsonUrl": "apps.json"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	emptyURL := filepath.Join(exampleDir, "empty.json")
	if err := os.WriteFile(emptyURL, []byte(`{"schemaVersion": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Beside domainsURL, so neuro's apps list is there; soon has none yet.
	placeholderURL := filepath.Join(filepath.Dir(domainsURL), "placeholder.json")
	if err := os.WriteFile(placeholderURL, []byte(`{"schemaVersion": 1, "domains": {
		"neuro": {"appJsonUrl": "neuro/apps.json", "downloadUrls": ["https://example.org/{file}"]},
		"soon": {"source_repositories": ["x"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	relativeURL, err := filepath.Rel(cwd, exampleURL("relative"))
	if err != nil {
		t.Fatal(err)
	}
	// Every key after cache_dir at its default, as config list prints it
	// with XDG_DATA_HOME=/data.
	excludes, err := defaultValue("finder_excludes")
	if err != nil {
		t.Fatal(err)
	}
	otherDefaults := "container_dir\t/data/sciget/containers\tdefault\n" +
		"container_layout\t{tool}_{version}_{date}/{tool}_{version}_{date}.simg\tdefault\n" +
		"module_dir\t/data/sciget/modules\tdefault\n" +
		"module_sciget\tsciget\tdefault\n" +
		"finder_excludes\t" + excludes + "\tdefault\n" +
		"apptainer_path\tapptainer\tdefault\n" +
		"apptainer_global_args\t[\"--silent\"]\tdefault\n" +
		"apptainer_exec_args\t[\"--cleanenv\",\"{env}\",\"{xauthority}\",\"{tmp}\",\"{pwd}\"]\tdefault\n" +
		"apptainer_shell_args\t[\"--cleanenv\",\"{env}\",\"{xauthority}\",\"{tmp}\",\"{pwd}\"]\tdefault\n" +
		"apptainer_extra_args\t[]\tdefault\n" +
		"apptainer_pass_env\t[\"DISPLAY\"]\tdefault\n" +
		"xauthority_var\tXAUTHORITY\tdefault\n" +
		"tmp_vars\t[\"TMP\",\"TMPDIR\",\"TEMP\",\"TEMPDIR\"]\tdefault\n" +
		"tmp_target\t/tmp\tdefault\n" +
		"use_catalog_args\ttrue\tdefault\n" +
		"arch_from_names\ttrue\tdefault\n" +
		"max_catalog_size\t67108864\tdefault\n" +
		"display_start_command\t[]\tdefault\n" +
		"display_start_seconds\t30\tdefault\n" +
		"launch_check_seconds\t5\tdefault\n" +
		"network_timeout_seconds\t30\tdefault\n" +
		"update_url\thttps://github.com/scigetorg/sciget/releases/latest\tdefault\n" +
		"warn_missing_checksum\tfalse\tdefault\n" +
		"auto_pull\tfalse\tdefault\n" +
		"parallel_pulls\t3\tdefault\n" +
		"lmod_init_roots\t[\"/cvmfs/software.eessi.io\"]\tdefault\n"
	var keyNames []string
	for _, key := range configKeys {
		if !key.hidden {
			keyNames = append(keyNames, key.name)
		}
	}

	tests := []struct {
		name             string
		args             []string
		before           [][]string        // commands run first, each of which must succeed
		config           string            // written to SCIGET_CONFIG; no file when empty
		catalogs         []testCatalog     // written to catalogs.json, in order
		systemCatalogs   []testCatalog     // written to the system catalogs.json
		systemConfig     string            // written to the system config.json
		wantSystemList   []catalog         // the system catalogs.json afterwards, when set
		wantSystemConfig string            // the system config.json afterwards, when set
		list             string            // written to catalogs.json instead, when set
		readOnlyList     bool              // write catalogs.json with mode 0o400
		lockedCaches     bool              // cache_dir/catalogs allows no deletions
		serve            map[string]string // when set, a test server serves each body at /<name>/apps.json, with testCatalogJSON at /<name>/catalog.json; else 404
		readOnly         bool              // write config with mode 0o400
		env              map[string]string // set after the defaults
		stored           []string          // paths created under the default container_dir
		cached           map[string]string // files written under cache_dir
		sessionStatus    int               // the status a session's shell returns
		wantSession      []string          // the commands in a session's current folder, when set
		session          []sessionTool     // run inside a session holding these tools
		wantTools        []string          // the session's tools afterwards, when set
		wantExec         []string          // argv handed to Apptainer, when set; <store> and <cwd> stand for those paths
		wantConfig       string            // the config file afterwards, when set
		wantList         []catalog         // catalogs.json afterwards, when set
		wantListSame     bool              // catalogs.json is byte for byte as written
		wantCaches       []string          // names of the dirs in cache_dir/catalogs afterwards, when set
		wantRequests     []string          // paths the server was asked for, when set
		wantCode         int
		wantStdout       string // exact, unless wantStdoutHas is set; <store> and <cwd> as in wantExec
		wantStdoutHas    string // checks only that stdout contains this
		wantStdoutLacks  string
		wantStderr       string // exact, unless wantStderrHas is set
		wantStderrHas    string
	}{
		{name: "no arguments", wantCode: 2,
			wantStderr: "sciget: no command given" + usageHint},
		{name: "ui without a terminal", args: []string{"ui"}, wantCode: 1,
			wantStderr: "sciget: sciget ui needs a terminal\n"},
		{name: "help", args: []string{"help"}, wantStdoutHas: helpText},
		{name: "help for a command", args: []string{"help", "version"},
			wantStdoutHas: "Usage:\n  sciget version [flags]\n"},
		{name: "unknown help topic", args: []string{"help", "missing"},
			wantStderrHas: "Unknown help topic [`missing`]\n" + helpText},
		{name: "-h", args: []string{"-h"}, wantStdoutHas: helpText},
		{name: "--help", args: []string{"--help"}, wantStdoutHas: helpText},
		{name: "version", args: []string{"version"}, wantStdout: "sciget " + version + "\n"},
		{name: "--version", args: []string{"--version"}, wantStdout: "sciget " + version + "\n"},
		{name: "-v", args: []string{"-v"}, wantStdout: "sciget " + version + "\n"},
		{name: "--version after a command", args: []string{"missing", "--version"},
			wantStdout: "sciget " + version + "\n"},
		{name: "--version is for the root only", args: []string{"version", "--version"}, wantCode: 2,
			wantStderr: "sciget: unknown flag: --version" + usageHint},
		{name: "single-dash long flag", args: []string{"-version"}, wantCode: 2,
			wantStderr: "sciget: unknown shorthand flag: 'e' in -ersion" + usageHint},
		{name: "unknown command", args: []string{"missing"}, wantCode: 2,
			wantStderr: "sciget: unknown command \"missing\" for \"sciget\"" + usageHint},
		{name: "unknown flag", args: []string{"--bogus"}, wantCode: 2,
			wantStderr: "sciget: unknown flag: --bogus" + usageHint},
		{name: "version takes no arguments", args: []string{"version", "x"}, wantCode: 2,
			wantStderr: "sciget: unknown command \"x\" for \"sciget version\"" + usageHint},
		{name: "completion", args: []string{"completion", "bash"},
			wantStdoutHas: "bash completion V2 for sciget"},
		{name: "completion takes no arguments", args: []string{"completion", "bash", "x"}, wantCode: 2,
			wantStderr: "sciget: unknown command \"x\" for \"sciget completion bash\"" + usageHint},

		{name: "find hides a tool named for another architecture", args: []string{"find", "ants"},
			catalogs:   []testCatalog{{name: "neuroimaging", apps: `{"ants_arm64": {"apps": {"ants_arm64 2.6.5": {"version": "1"}}}}`}},
			wantStderr: "No containers match \"ants\".\n"},
		{name: "find with arch_from_names off shows it", args: []string{"find", "ants"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: `{"ants_arm64": {"apps": {"ants_arm64 2.6.5": {"version": "1"}}}}`}},
			config:   `{"arch_from_names": false}`, wantStdoutHas: "ants_arm64/2.6.5"},
		{name: "find no match", args: []string{"find", "spm"}, catalogs: neuroimaging,
			wantStderr: "No containers match \"spm\".\n"},
		{name: "find no match joins words", args: []string{"find", "spm", "12"}, catalogs: neuroimaging,
			wantStderr: "No containers match \"spm 12\".\n"},
		{name: "info unknown", args: []string{"info", "fsl/9"}, catalogs: neuroimaging, wantCode: 1,
			wantStderr: "sciget: no container named \"fsl/9\"; to list versions, run: sciget find fsl; to update the catalogs, run: sciget refresh\n"},
		{name: "info", args: []string{"info", "fsl/6.0.3"}, catalogs: neuroimaging,
			wantStdout: "Name:        fsl/6.0.3\nCatalog:     neuroimaging\nDescription: (none)\nBuild:       20200905 (fsl_6.0.3_20200905)\nCategories:  image registration\nLicence:     (not stated)\nDOI:         (none)\nGUI:         yes\nLocation:    not on this machine\n"},
		{name: "info missing argument", args: []string{"info"}, wantCode: 2,
			wantStderr: "sciget: accepts 1 arg(s), received 0" + usageHint},
		{name: "info completes names", args: []string{"__complete", "info", "fsl/"}, catalogs: neuroimaging,
			wantStdout: "fsl/6.0.3\tbuilt 20200905\n:4\n", wantStderrHas: "Completion ended with directive"},

		{name: "apptainer hidden from help", args: []string{"--help"}, wantStdoutHas: "info ", wantStdoutLacks: "apptainer"},
		{name: "apptainer exec", args: []string{"apptainer", "exec", "fsl/6.0.3", "bet", "--help"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			wantExec: []string{"/bin/sh", "--silent", "exec", "--cleanenv", "--pwd", "<cwd>", "<store>/" + fslStored, "bet", "--help"}},
		{name: "apptainer shell", args: []string{"apptainer", "shell", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			wantExec: []string{"/bin/sh", "--silent", "shell", "--cleanenv", "--pwd", "<cwd>", "--env", "PS1=[fsl/6.0.3] Apptainer> ", "<store>/" + fslStored}},
		{name: "apptainer dry run", args: []string{"apptainer", "exec", "--dry-run", "fsl/6.0.3", "bet", "", "it's"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			wantStdout: "/bin/sh --silent exec --cleanenv --pwd <cwd> <store>/" + fslStored + " bet '' 'it'\\''s'\n"},
		{name: "apptainer dry run with display and extra args", args: []string{"apptainer", "shell", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh", "apptainer_extra_args": ["--writable-tmpfs"]}`,
			stored: []string{fslStored}, env: map[string]string{"DISPLAY": ":1"},
			wantStdout: "/bin/sh --silent shell --cleanenv --env DISPLAY=:1 --pwd <cwd> --writable-tmpfs " + fslPrompt + "<store>/" + fslStored + "\n"},
		{name: "apptainer catalog args", args: []string{"apptainer", "shell", "--dry-run", "fsl/6.0.3"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: fuseCatalog}}, config: `{"apptainer_path": "/bin/sh"}`,
			stored:     []string{fslStored},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> --bind /dev/fuse " + fslPrompt + "<store>/" + fslStored + "\n"},
		{name: "apptainer catalog args turned off", args: []string{"apptainer", "shell", "--dry-run", "fsl/6.0.3"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: fuseCatalog}},
			config:   `{"apptainer_path": "/bin/sh", "use_catalog_args": false}`, stored: []string{fslStored},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> " + fslPrompt + "<store>/" + fslStored + "\n"},
		{name: "apptainer exec with overridden settings", args: []string{"apptainer", "exec", "--dry-run", "fsl/6.0.3", "true"},
			catalogs: neuroimaging, stored: []string{fslStored},
			config: `{"apptainer_path": "/bin/sh", "apptainer_global_args": ["--debug"],
				"apptainer_exec_args": ["--contain", "{env}", "{xauthority}", "{tmp}"], "apptainer_pass_env": ["MYVAR"],
				"xauthority_var": "MYXAUTH", "tmp_vars": ["MYTMP"], "tmp_target": "/scratch"}`,
			env: map[string]string{"MYVAR": "v", "MYXAUTH": filepath.Join(physicalCwd, "main_test.go"), "MYTMP": "/t", "DISPLAY": ":0"},
			wantStdout: "/bin/sh --debug exec --contain --env MYVAR=v --bind <cwd>/main_test.go:<cwd>/main_test.go:ro" +
				" --env MYXAUTH=<cwd>/main_test.go --bind /t:/scratch <store>/" + fslStored + " true\n"},
		{name: "apptainer shell with overridden settings", args: []string{"apptainer", "shell", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, stored: []string{fslStored},
			config:     `{"apptainer_path": "/bin/sh", "apptainer_global_args": [], "apptainer_shell_args": ["--no-home"]}`,
			wantStdout: "/bin/sh shell --no-home " + fslPrompt + "<store>/" + fslStored + "\n"},
		{name: "apptainer display with a comma", args: []string{"apptainer", "shell", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			env:        map[string]string{"DISPLAY": "a,b"},
			wantStdout: "APPTAINERENV_DISPLAY=a,b /bin/sh --silent shell --cleanenv --pwd <cwd> " + fslPrompt + "<store>/" + fslStored + "\n"},
		{name: "apptainer display with comma and dollar", args: []string{"apptainer", "shell", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			env: map[string]string{"DISPLAY": "a,$(id)"}, wantCode: 1,
			wantStderr: "sciget: cannot pass DISPLAY to the container: its value contains \"$\"\n"},
		{name: "apptainer exec unknown name", args: []string{"apptainer", "exec", "fsl/9", "bet"},
			catalogs: neuroimaging, wantCode: 1,
			wantStderr: "sciget: no container named \"fsl/9\"; to list versions, run: sciget find fsl; to update the catalogs, run: sciget refresh\n"},
		{name: "apptainer shell unknown name", args: []string{"apptainer", "shell", "fsl/9"},
			catalogs: neuroimaging, wantCode: 1,
			wantStderr: "sciget: no container named \"fsl/9\"; to list versions, run: sciget find fsl; to update the catalogs, run: sciget refresh\n"},
		{name: "apptainer unknown verb", args: []string{"apptainer", "exex", "fsl/6.0.3", "bet"}, wantCode: 2,
			wantStderr: "sciget: unknown command \"exex\" for \"sciget apptainer\"" + usageHint},
		{name: "apptainer alone shows help", args: []string{"apptainer"}, wantStdoutHas: "Run containers with Apptainer"},
		{name: "apptainer exec not on this machine", args: []string{"apptainer", "exec", "fsl/6.0.3", "bet"},
			catalogs: neuroimaging, wantCode: 1, wantStderr: "sciget: fsl/6.0.3 is not on this machine; to download it, run: sciget pull fsl/6.0.3, or let sciget download when needed: sciget config set auto_pull true\n"},
		{name: "apptainer exec not on this machine, no mirrors", args: []string{"apptainer", "exec", "fsl/6.0.3", "bet"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: fslCatalog, noMirrors: true}}, wantCode: 1,
			wantStderr: "sciget: fsl/6.0.3 hasn't been downloaded. Catalog \"neuroimaging\" has no download mirrors, so there is nothing to run until the share has it or the catalog adds downloadUrls.\n"},
		{name: "apptainer dry run not on this machine, no mirrors", args: []string{"apptainer", "exec", "--dry-run", "fsl/6.0.3", "bet"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: fslCatalog, noMirrors: true}}, wantCode: 1,
			wantStderrHas: "has no download mirrors, so there is nothing to run"},
		{name: "apptainer not found", args: []string{"apptainer", "shell", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "no-such-apptainer"}`, stored: []string{fslStored},
			wantCode: 1, wantStderr: "sciget: apptainer not found: \"no-such-apptainer\"; install Apptainer or set apptainer_path\n"},
		{name: "apptainer flag before the name", args: []string{"apptainer", "exec", "--bind", "/x", "fsl/6.0.3", "bet"},
			catalogs: neuroimaging, wantCode: 2, wantStderrHas: "unknown flag: --bind"},
		{name: "apptainer exec needs a command", args: []string{"apptainer", "exec", "fsl/6.0.3"},
			catalogs: neuroimaging, wantCode: 2, wantStderrHas: "requires at least 2 arg(s)"},
		{name: "apptainer shell takes one name", args: []string{"apptainer", "shell", "fsl/6.0.3", "bash"},
			catalogs: neuroimaging, wantCode: 2, wantStderrHas: "accepts 1 arg(s), received 2"},

		{name: "exec in help", args: []string{"--help"}, wantStdoutHas: "  exec        Run a command in a container, or with modules loaded\n"},
		{name: "shell in help", args: []string{"--help"}, wantStdoutHas: "  shell       Open a shell with containers' commands, or inside a container\n"},
		{name: "exec", args: []string{"exec", "fsl/6.0.3", "bet", "--help"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			wantExec: []string{"/bin/sh", "--silent", "exec", "--cleanenv", "--pwd", "<cwd>", "<store>/" + fslStored, "bet", "--help"}},
		{name: "shell opens a session", args: []string{"shell", "fsl/6.0.3"}, env: map[string]string{"SHELL": "/bin/sh"},
			catalogs: neuroimaging, stored: []string{fslStored},
			cached:        map[string]string{"commands/neuroimaging/fsl/6.0.3/20200905.json": `{"found": ["bet", "flirt", "sciget"], "env": ["FSLDIR=BASEPATH/opt/fsl", "PS1=x"]}`},
			wantSession:   []string{"bet", "flirt"},
			wantStderrHas: "sciget session: fsl/6.0.3. Add more: sciget add <tool/version>. Type exit to return.\n"},
		{name: "a session's status passes through silently", args: []string{"shell", "fsl/6.0.3"}, env: map[string]string{"SHELL": "/bin/sh"},
			catalogs: neuroimaging, stored: []string{fslStored}, sessionStatus: 7, wantCode: 7,
			cached:        map[string]string{"commands/neuroimaging/fsl/6.0.3/20200905.json": `{"found": ["bet", "flirt", "sciget"], "env": ["FSLDIR=BASEPATH/opt/fsl", "PS1=x"]}`},
			wantStderrHas: "sciget session: fsl/6.0.3."},
		{name: "a session with no tools", args: []string{"shell"}, env: map[string]string{"SHELL": "/bin/sh"},
			catalogs: neuroimaging, wantSession: []string{},
			wantStderr: "sciget session: no tools yet. Add more: sciget add <tool/version>. Type exit to return.\n"},
		{name: "session list in a session", args: []string{"session", "list"}, session: []sessionTool{fslTool, antsTool},
			wantStdout: "fsl/6.0.3\tneuroimaging\t2\nants/2.5\tneuroimaging\t1\n"},
		{name: "session list with no tools", args: []string{"session"}, session: []sessionTool{},
			wantStdout: "No tools in this session. Add one with: sciget add <tool/version>\n"},
		{name: "session which", args: []string{"session", "which", "bet"}, session: []sessionTool{fslTool, antsTool},
			wantStdout: "bet: ants/2.5 (catalog neuroimaging)\n  hides fsl/6.0.3 (catalog neuroimaging)\n"},
		{name: "session which of no tool's command", args: []string{"session", "which", "ls"}, session: []sessionTool{fslTool}, wantCode: 1,
			wantStderr: "sciget: no tool in this session provides ls\n"},
		{name: "session remove from the middle", args: []string{"session", "remove", "fsl"}, session: []sessionTool{fslTool, antsTool},
			wantTools: []string{"ants/2.5"}, wantSession: []string{"bet"}, wantStderr: "Removed fsl/6.0.3\n"},
		{name: "session remove of a tool not loaded", args: []string{"session", "remove", "fsl", "afni"}, session: []sessionTool{fslTool},
			wantCode: 1, wantTools: []string{"fsl/6.0.3"}, wantStderr: "sciget: afni is not loaded in this session; see: sciget session list\n"},
		{name: "session clear", args: []string{"session", "clear"}, session: []sessionTool{fslTool, antsTool},
			wantTools: []string{}, wantSession: []string{}, wantStderr: "Removed fsl/6.0.3\nRemoved ants/2.5\n"},
		{name: "add in a session", args: []string{"add", "fsl/6.0.3"}, session: []sessionTool{antsTool},
			catalogs: neuroimaging, stored: []string{fslStored},
			cached:    map[string]string{"commands/neuroimaging/fsl/6.0.3/20200905.json": `{"found": ["bet", "flirt"]}`},
			wantTools: []string{"ants/2.5", "fsl/6.0.3"}, wantSession: []string{"bet", "flirt"},
			wantStderr: "Added fsl/6.0.3: 2 commands\nNote: fsl/6.0.3 now provides bet instead of ants/2.5\n"},
		{name: "session add of a tool loaded exactly needs nothing", args: []string{"session", "add", "fsl/6.0.3"}, session: []sessionTool{fslTool},
			catalogs: neuroimaging, wantTools: []string{"fsl/6.0.3"}, wantStderr: "fsl/6.0.3 is already loaded\n"},
		{name: "add of a module entry in a session", args: []string{"add", "gromacs/2025.2"}, session: []sessionTool{fslTool},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}}, wantCode: 1,
			wantTools: []string{"fsl/6.0.3"}, wantStderrHas: "is a module, which a session cannot hold"},
		{name: "session list outside a session", args: []string{"session"},
			wantStdout: "Not in a sciget session. Start one with: sciget shell <tool/version>...\n"},
		{name: "add outside a session", args: []string{"add", "fsl/6.0.3"}, wantCode: 1,
			wantStderr: "sciget: not in a sciget session; start one with: sciget shell <tool/version>...\n"},
		{name: "session remove outside a session", args: []string{"session", "remove", "fsl"}, wantCode: 1,
			wantStderr: "sciget: not in a sciget session; start one with: sciget shell <tool/version>...\n"},
		{name: "an ended session", args: []string{"session", "clear"}, env: map[string]string{"SCIGET_SESSION": "/tmp/nowhere"}, wantCode: 1,
			wantStderr: "sciget: this sciget session has ended; start a new one with: sciget shell <tool/version>...\n"},
		{name: "shell --dry-run needs --container", args: []string{"shell", "--dry-run", "fsl/6.0.3"}, catalogs: neuroimaging, wantCode: 2,
			wantStderr: "sciget: --dry-run needs --container, or one module catalog entry" + usageHint},
		{name: "shell --container takes one name", args: []string{"shell", "--container", "fsl/6.0.3", "afni/1"}, wantCode: 2,
			wantStderr: "sciget: --container accepts 1 arg(s), received 2" + usageHint},
		{name: "a session holds no module entry", args: []string{"shell", "fsl/6.0.3", "gromacs/2025.2"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: fslCatalog}, {name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			wantCode: 1, wantStderrHas: "gromacs/2025.2 in catalog eessi is a module, which a session cannot hold; load it with: source "},
		{name: "shell --container refuses a module entry", args: []string{"shell", "--container", "gromacs/2025.2"},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}}, wantCode: 1,
			wantStderr: "sciget: gromacs/2025.2 in catalog eessi is a module, not a container; open it with: sciget shell --catalog eessi gromacs/2025.2\n"},
		{name: "shell --container", args: []string{"shell", "--container", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			wantExec: []string{"/bin/sh", "--silent", "shell", "--cleanenv", "--pwd", "<cwd>", "--env", "PS1=[fsl/6.0.3] Apptainer> ", "<store>/" + fslStored}},
		{name: "shell --container dry run names the container in the prompt", args: []string{"shell", "--container", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> " + fslPrompt + "<store>/" + fslStored + "\n"},
		{name: "the prompt gives way to APPTAINERENV_PS1", args: []string{"shell", "--container", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			env:        map[string]string{"APPTAINERENV_PS1": "mine> "},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> <store>/" + fslStored + "\n"},
		{name: "the prompt gives way to SINGULARITYENV_PS1", args: []string{"apptainer", "shell", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			env:        map[string]string{"SINGULARITYENV_PS1": "mine> "},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> <store>/" + fslStored + "\n"},
		{name: "the prompt gives way to an empty APPTAINERENV_PS1", args: []string{"shell", "--container", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			env:        map[string]string{"APPTAINERENV_PS1": ""},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> <store>/" + fslStored + "\n"},
		{name: "the prompt gives way to an env file", args: []string{"shell", "--container", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh", "apptainer_extra_args": ["--env-file", "my.env"]}`,
			stored:     []string{fslStored},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> --env-file my.env <store>/" + fslStored + "\n"},
		{name: "PS1 in a bind path keeps the prompt", args: []string{"shell", "--container", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh", "apptainer_extra_args": ["--bind", "/a,PS1=b"]}`,
			stored:     []string{fslStored},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> --bind /a,PS1=b " + fslPrompt + "<store>/" + fslStored + "\n"},
		{name: "the prompt gives way to configured arguments", args: []string{"shell", "--container", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh", "apptainer_extra_args": ["--env", "PS1=mine"]}`,
			stored:     []string{fslStored},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> --env PS1=mine <store>/" + fslStored + "\n"},
		{name: "the prompt gives way to catalog arguments", args: []string{"shell", "--container", "--dry-run", "fsl/6.0.3"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: `{"fsl": {"apps": {"fsl 6.0.3": {"version": "20200905", "apptainer_args": ["--env=A=1,PS1=x"]}}}}`}},
			config:   `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			wantStdout: "/bin/sh --silent shell --cleanenv --pwd <cwd> --env=A=1,PS1=x <store>/" + fslStored + "\n"},
		{name: "the prompt gives way to PS1 in apptainer_pass_env", args: []string{"shell", "--container", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh", "apptainer_pass_env": ["PS1"]}`,
			stored: []string{fslStored}, env: map[string]string{"PS1": "mine> "},
			wantStdout: "/bin/sh --silent shell --cleanenv --env 'PS1=mine> ' --pwd <cwd> <store>/" + fslStored + "\n"},
		{name: "the prompt gives way to PS1 with a comma in apptainer_pass_env", args: []string{"shell", "--container", "--dry-run", "fsl/6.0.3"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh", "apptainer_pass_env": ["PS1"]}`,
			stored: []string{fslStored}, env: map[string]string{"PS1": "[a,b]> "},
			wantStdout: "APPTAINERENV_PS1='[a,b]> ' /bin/sh --silent shell --cleanenv --pwd <cwd> <store>/" + fslStored + "\n"},
		{name: "exec has no prompt", args: []string{"exec", "--dry-run", "fsl/6.0.3", "bet"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			wantStdout: "/bin/sh --silent exec --cleanenv --pwd <cwd> <store>/" + fslStored + " bet\n"},
		{name: "exec --catalog runs a shadowed copy", args: []string{"exec", "--dry-run", "--catalog", "neuroimaging", "fsl/6.0.3", "bet"},
			catalogs: []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			config:   `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored, "fsl_6.0.3_20240101/fsl_6.0.3_20240101.simg"},
			wantStdout: "/bin/sh --silent exec --cleanenv --pwd <cwd> <store>/" + fslStored + " bet\n"},
		{name: "hidden apptainer exec takes --catalog", args: []string{"apptainer", "exec", "--dry-run", "--catalog", "neuroimaging", "fsl/6.0.3", "bet"},
			catalogs: []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			config:   `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored, "fsl_6.0.3_20240101/fsl_6.0.3_20240101.simg"},
			wantStdout: "/bin/sh --silent exec --cleanenv --pwd <cwd> <store>/" + fslStored + " bet\n"},
		{name: "--catalog after the name goes to the command", args: []string{"exec", "--dry-run", "fsl/6.0.3", "bet", "--catalog", "x"},
			catalogs: neuroimaging, config: `{"apptainer_path": "/bin/sh"}`, stored: []string{fslStored},
			wantStdout: "/bin/sh --silent exec --cleanenv --pwd <cwd> <store>/" + fslStored + " bet --catalog x\n"},
		{name: "exec --catalog of an unknown catalog", args: []string{"exec", "--catalog", "nope", "fsl/6.0.3", "bet"},
			catalogs: neuroimaging, wantCode: 1, wantStderr: "sciget: no catalog named \"nope\"; run 'sciget catalog list'\n"},
		{name: "exec --catalog not on this machine names the catalog", args: []string{"exec", "--catalog", "mylab", "fsl/6.0.3", "bet"},
			catalogs: []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}}, wantCode: 1,
			wantStderr: "sciget: fsl/6.0.3 is not on this machine; to download it, run: sciget pull --catalog mylab fsl/6.0.3, or let sciget download when needed: sciget config set auto_pull true\n"},
		{name: "exec --catalog unknown name names the catalog", args: []string{"exec", "--catalog", "neuroimaging", "fsl/9", "bet"},
			catalogs: neuroimaging, wantCode: 1,
			wantStderr: "sciget: no container named \"fsl/9\"; to list versions, run: sciget find --catalog neuroimaging fsl; to update the catalogs, run: sciget refresh\n"},
		{name: "--catalog completes the catalogs in use", args: []string{"__complete", "exec", "--catalog", ""},
			catalogs:   []testCatalog{{name: "mylab", apps: labCatalog}, {name: "off", apps: labCatalog, unused: true}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "mylab\nneuroimaging\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "names after --catalog include its shadowed ones", args: []string{"__complete", "info", "--catalog", "neuroimaging", "fsl/"},
			catalogs:   []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "fsl/6.0.3\tbuilt 20200905\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "names after an unknown --catalog", args: []string{"__complete", "info", "--catalog", "nope", "fsl/"},
			catalogs: neuroimaging, wantStdout: ":1\n", wantStderrHas: "Completion ended with directive"},
		{name: "info --catalog shows a shadowed copy", args: []string{"info", "--catalog", "neuroimaging", "fsl/6.0.3"},
			catalogs:      []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdoutHas: "Catalog:     neuroimaging\nDescription: (none)\nBuild:       20200905"},
		{name: "info --catalog shows that catalog alone", args: []string{"info", "--catalog", "mylab", "fsl/6.0.3"},
			catalogs:      []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdoutHas: "Catalog:     mylab\n", wantStdoutLacks: "also in"},
		{name: "pull --catalog not in use", args: []string{"pull", "--catalog", "mylab", "fsl/6.0.3"},
			catalogs: []testCatalog{{name: "mylab", apps: labCatalog, unused: true}, {name: "neuroimaging", apps: fslCatalog}}, wantCode: 1,
			wantStderr: "sciget: catalog \"mylab\" is not in use; run: sciget catalog use mylab\n"},
		{name: "a catalog name with a space is quoted in hints", args: []string{"find", "--catalog", "My Lab"},
			catalogs: []testCatalog{{name: "My Lab", apps: labCatalog, unused: true}, {name: "neuroimaging", apps: fslCatalog}}, wantCode: 1,
			wantStderr: "sciget: catalog \"My Lab\" is not in use; run: sciget catalog use 'My Lab'\n"},
		{name: "install --catalog of an unknown catalog", args: []string{"install", "--catalog", "nope", "fsl/6.0.3"},
			catalogs: neuroimaging, wantCode: 1, wantStderr: "sciget: no catalog named \"nope\"; run 'sciget catalog list'\n"},

		{name: "find lists a module entry", args: []string{"find", "gromacs"},
			catalogs:   []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			wantStdout: "gromacs/2025.2\teessi\tchemistry\t\t\n"},
		{name: "a module entry shadows a container of the same name", args: []string{"find", "gromacs"},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"},
				{name: "neuroimaging", apps: `{"gromacs": {"apps": {"gromacs 2025.2": {"version": "20250101"}}}}`}},
			wantStdout: "gromacs/2025.2\teessi\tchemistry\t\t\ngromacs/2025.2\tneuroimaging\t\t\t(shadowed)\n"},
		{name: "a container shadows a module entry of the same name", args: []string{"find", "gromacs"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: `{"gromacs": {"apps": {"gromacs 2025.2": {"version": "20250101"}}}}`},
				{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			wantStdout: "gromacs/2025.2\tneuroimaging\t\t\t\ngromacs/2025.2\teessi\tchemistry\t\t(shadowed)\n"},
		{name: "pull completes no module entries", args: []string{"__complete", "pull", "gromacs/"},
			catalogs:   []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			wantStdout: ":4\n", wantStderrHas: "Completion ended with directive"},
		{name: "install completes containers, not module entries", args: []string{"__complete", "install", ""},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"},
				{name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "fsl/\n:6\n", wantStderrHas: "Completion ended with directive"},
		{name: "module names complete with their description", args: []string{"__complete", "exec", "gromacs/"},
			catalogs:   []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			wantStdout: "gromacs/2025.2\tMolecular dynamics\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "a GPU build is hidden without a GPU", args: []string{"find", "gromacs"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"gpu_cuda_check": ["/no-such-gpu"]}`, wantStdout: "gromacs/2026.2\teessi\t\t\t\n"},
		{name: "find --all shows a GPU build marked", args: []string{"find", "--all", "cuda"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"gpu_cuda_check": ["/no-such-gpu"]}`, wantStdout: "gromacs/2026.2-cuda\teessi\t\t\t(NVIDIA GPU)\n"},
		{name: "a GPU build is listed when every check path matches", args: []string{"find", "gromacs"},
			catalogs:   []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:     `{"gpu_cuda_check": ["` + physicalCwd + `/main_*.go", "` + physicalCwd + `/go.mod"]}`,
			wantStdout: "gromacs/2026.2\teessi\t\t\t\ngromacs/2026.2-cuda\teessi\t\t\t(NVIDIA GPU)\n"},
		{name: "one check path missing means no GPU", args: []string{"find", "gromacs"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"gpu_cuda_check": ["` + physicalCwd + `/go.mod", "/no-such-gpu"]}`, wantStdout: "gromacs/2026.2\teessi\t\t\t\n"},
		{name: "an empty gpu_cuda_check skips the check", args: []string{"find", "cuda"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"gpu_cuda_check": []}`, wantStdout: "gromacs/2026.2-cuda\teessi\t\t\t(NVIDIA GPU)\n"},
		{name: "a container wins over a GPU build that cannot run here", args: []string{"find", "--all", "cuda"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"},
				{name: "neuroimaging", apps: `{"gromacs": {"apps": {"gromacs 2026.2-cuda": {"version": "20260101"}}}}`}},
			config:     `{"gpu_cuda_check": ["/no-such-gpu"]}`,
			wantStdout: "gromacs/2026.2-cuda\teessi\t\t\t(NVIDIA GPU, shadowed)\ngromacs/2026.2-cuda\tneuroimaging\t\t\t\n"},
		{name: "a GPU build does not complete without a GPU", args: []string{"__complete", "exec", "gromacs/"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"gpu_cuda_check": ["/no-such-gpu"]}`, wantStdout: "gromacs/2026.2\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "exec refuses a GPU build without a GPU, before the init check", args: []string{"exec", "--dry-run", "gromacs/2026.2-cuda", "gmx"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/no-init"}},
			config:   `{"gpu_cuda_check": ["/no-such-gpu"]}`, wantCode: 1,
			wantStderr: "sciget: gromacs/2026.2-cuda needs an NVIDIA GPU (cuda), and none was found on this machine\n"},
		{name: "exec runs a GPU build with a GPU", args: []string{"exec", "--dry-run", "gromacs/2026.2-cuda", "gmx"},
			catalogs:      []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:        `{"gpu_cuda_check": ["` + physicalCwd + `/go.mod"], "lmod_init_roots": ["` + physicalCwd + `"]}`,
			wantStdoutHas: " gromacs/2026.2-cuda 2 EESSI/2025.06 GROMACS/2026.2-foss-2025b-CUDA-12.9.1 -- gmx\n"},
		{name: "info of a GPU build without a GPU", args: []string{"info", "gromacs/2026.2-cuda"},
			catalogs:      []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:        `{"gpu_cuda_check": ["/no-such-gpu"]}`,
			wantStdoutHas: "Modules:     EESSI/2025.06 GROMACS/2026.2-foss-2025b-CUDA-12.9.1\nGPU:         NVIDIA (cuda), none found on this machine\nInit:"},
		{name: "--catalog reaches a shadowed GPU build and still refuses it", args: []string{"exec", "--dry-run", "--catalog", "eessi", "gromacs/2026.2-cuda", "gmx"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"},
				{name: "neuroimaging", apps: `{"gromacs": {"apps": {"gromacs 2026.2-cuda": {"version": "20260101"}}}}`}},
			config: `{"gpu_cuda_check": ["/no-such-gpu"]}`, wantCode: 1,
			wantStderr: "sciget: gromacs/2026.2-cuda needs an NVIDIA GPU (cuda), and none was found on this machine\n"},
		{name: "shell refuses a GPU build without a GPU", args: []string{"shell", "gromacs/2026.2-cuda"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"gpu_cuda_check": ["/no-such-gpu"]}`, wantCode: 1, wantStderrHas: "needs an NVIDIA GPU (cuda)"},
		{name: "hidden apptainer exec refuses a GPU build without a GPU", args: []string{"apptainer", "exec", "gromacs/2026.2-cuda", "gmx"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"gpu_cuda_check": ["/no-such-gpu"]}`, wantCode: 1, wantStderrHas: "needs an NVIDIA GPU (cuda)"},
		{name: "info of a GPU build with a GPU", args: []string{"info", "gromacs/2026.2-cuda"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"gpu_cuda_check": ["` + physicalCwd + `/go.mod"]}`, wantStdoutHas: "\nGPU:         NVIDIA (cuda)\nInit:"},
		{name: "find marks a module entry with launchers", args: []string{"find", "octave"},
			catalogs:   []testCatalog{{name: "eessi", apps: guiApps, init: physicalCwd + "/main_test.go"}},
			wantStdout: "octave/11.1.0\teessi\t\tyes\t\n"},
		{name: "info lists a module entry's launchers", args: []string{"info", "octave/11.1.0"},
			catalogs:      []testCatalog{{name: "eessi", apps: guiApps, init: physicalCwd + "/main_test.go"}},
			wantStdoutHas: "Modules:     EESSI/2025.06 Octave/11.1.0-foss-2025b\nGUI:         GNU Octave (octave --gui), Octave CLI (octave)\nInit:"},
		{name: "gpu_cuda_check must be absolute", args: []string{"config", "set", "gpu_cuda_check", `["dev/nvidia0"]`},
			config: "{}", wantCode: 2, wantStderrHas: "must be an absolute path"},
		{name: "gpu_cuda_check is checked after a star", args: []string{"config", "set", "gpu_cuda_check", `["/dev/nvidia*["]`},
			config: "{}", wantCode: 2, wantStderrHas: "is not a valid pattern"},
		{name: "gpu_cuda_check is checked in every element", args: []string{"config", "set", "gpu_cuda_check", `["/dev/*[/x"]`},
			config: "{}", wantCode: 2, wantStderrHas: "is not a valid pattern"},
		{name: "gpu_cuda_check must be valid patterns", args: []string{"config", "set", "gpu_cuda_check", `["/dev/nvidia["]`},
			config: "{}", wantCode: 2, wantStderrHas: "is not a valid pattern"},
		{name: "a container entry's gpu key is ignored", args: []string{"find", "fsl"},
			catalogs:   []testCatalog{{name: "neuroimaging", apps: `{"fsl": {"apps": {"fsl 6.0.3": {"version": "20200905", "gpu": "cuda"}}}}`}},
			wantStdout: "fsl/6.0.3\tneuroimaging\t\t\t\n"},
		{name: "lmod_init_roots must be absolute", args: []string{"config", "set", "lmod_init_roots", `["cvmfs"]`},
			config: "{}", wantCode: 2, wantStderrHas: "must be an absolute path"},
		{name: "info of a module entry whose init is missing", args: []string{"info", "gromacs/2025.2"},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/no-init"}},
			config:   `{"lmod_init_roots": ["` + physicalCwd + `"]}`, wantStdoutHas: "Init:        " + physicalCwd + "/no-init (not found)\n"},
		{name: "info of a module entry whose init is outside lmod_init_roots", args: []string{"info", "gromacs/2025.2"},
			catalogs:      []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			wantStdoutHas: "Init:        " + physicalCwd + "/main_test.go (not under lmod_init_roots)\n"},
		{name: "info of a module entry", args: []string{"info", "gromacs/2025.2"},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"lmod_init_roots": ["` + physicalCwd + `"]}`,
			wantStdout: "Name:        gromacs/2025.2\nCatalog:     eessi\nDescription: Molecular dynamics\nCategories:  chemistry\n" +
				"Modules:     EESSI/2025.06 GROMACS/2025.2-foss-2025a\nInit:        <cwd>/main_test.go\n" +
				"Load:        source <cwd>/main_test.go && module load EESSI/2025.06 && module load GROMACS/2025.2-foss-2025a\n" +
				"Run:         sciget exec --catalog eessi gromacs/2025.2 <command>\n"},
		{name: "exec of a module entry hands over to bash", args: []string{"exec", "--dry-run", "gromacs/2025.2", "gmx", "--version"},
			catalogs:      []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			config:        `{"lmod_init_roots": ["` + physicalCwd + `"]}`,
			wantStdoutHas: " sciget " + physicalCwd + "/main_test.go gromacs/2025.2 2 EESSI/2025.06 GROMACS/2025.2-foss-2025a -- gmx --version\n"},
		{name: "exec of a module entry with init outside lmod_init_roots", args: []string{"exec", "gromacs/2025.2", "gmx"},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}}, wantCode: 1,
			wantStderrHas: "is not under lmod_init_roots; to trust it, add its folder to that setting"},
		{name: "exec of a module entry whose init is missing", args: []string{"exec", "gromacs/2025.2", "gmx"},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/no-init"}},
			config:   `{"lmod_init_roots": ["` + physicalCwd + `"]}`, wantCode: 1,
			wantStderr: "sciget: init script not found: " + physicalCwd + "/no-init; nothing to run until it is mounted\n"},
		{name: "hidden apptainer exec runs a module entry", args: []string{"apptainer", "exec", "--dry-run", "gromacs/2025.2", "gmx"},
			catalogs:      []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			config:        `{"lmod_init_roots": ["` + physicalCwd + `"]}`,
			wantStdoutHas: " sciget " + physicalCwd + "/main_test.go gromacs/2025.2 2 EESSI/2025.06 GROMACS/2025.2-foss-2025a -- gmx\n"},
		{name: "hidden apptainer exec runs the module when its catalog is first",
			args: []string{"apptainer", "exec", "--dry-run", "gromacs/2025.2", "gmx"},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"},
				{name: "neuroimaging", apps: gromacsCatalog}},
			config:        `{"lmod_init_roots": ["` + physicalCwd + `"]}`,
			wantStdoutHas: " sciget " + physicalCwd + "/main_test.go gromacs/2025.2 2 "},
		{name: "hidden apptainer exec runs the container when its catalog is first",
			args: []string{"apptainer", "exec", "--dry-run", "gromacs/2025.2", "gmx"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: gromacsCatalog},
				{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			config: `{"apptainer_path": "/bin/sh"}`, stored: []string{gromacsStored},
			wantStdoutHas: "gromacs_2025.2_20250101.simg gmx\n", wantStdoutLacks: "--norc"},
		{name: "hidden apptainer shell runs a module entry", args: []string{"apptainer", "shell", "--dry-run", "gromacs/2025.2"},
			catalogs:      []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			config:        `{"lmod_init_roots": ["` + physicalCwd + `"]}`,
			wantStdoutHas: " sciget " + physicalCwd + "/main_test.go gromacs/2025.2 2 EESSI/2025.06 GROMACS/2025.2-foss-2025a --\n"},
		{name: "install refuses a module entry before downloading", args: []string{"install", "fsl/6.0.3", "gromacs/2025.2"},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}, {name: "neuroimaging", apps: fslCatalog}},
			wantCode: 1, wantStderr: "sciget: gromacs/2025.2 in catalog eessi is a module; there is nothing to download\n"},
		{name: "find matches a module entry's description", args: []string{"find", "molecular"},
			catalogs:   []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}},
			wantStdout: "gromacs/2025.2\teessi\tchemistry\t\t\n"},
		{name: "pull refuses a module entry before downloading", args: []string{"pull", "fsl/6.0.3", "gromacs/2025.2"},
			catalogs: []testCatalog{{name: "eessi", apps: moduleApps, init: physicalCwd + "/main_test.go"}, {name: "neuroimaging", apps: fslCatalog}},
			wantCode: 1, wantStderr: "sciget: gromacs/2025.2 in catalog eessi is a module; there is nothing to download\n"},
		{name: "find without catalogs", args: []string{"find"}, wantCode: 1, wantStderr: noCatalogs},
		{name: "find with none in use", args: []string{"find"}, wantCode: 1, wantStderr: noneInUse,
			catalogs: []testCatalog{{name: "neuroimaging", apps: fslCatalog, unused: true}}},
		{name: "find before a refresh", args: []string{"find"}, wantCode: 1,
			catalogs:      []testCatalog{{name: "neuroimaging"}},
			wantStderrHas: "/catalogs/neuroimaging-"},
		{name: "find", args: []string{"find", "fsl"}, catalogs: neuroimaging,
			wantStdout: "fsl/6.0.3\tneuroimaging\timage registration\tyes\t\n"},
		{name: "find --all", args: []string{"find", "--all", "fsl"}, catalogs: neuroimaging,
			wantStdout: "fsl/6.0.3\tneuroimaging\timage registration\tyes\t\n" +
				"fsl/6.0.3_arm64\tneuroimaging\timage registration\t\t\n"},
		{name: "find marks a shadowed copy", args: []string{"find", "fsl"},
			catalogs:   []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "fsl/6.0.3\tmylab\t\t\t\nfsl/6.0.3\tneuroimaging\timage registration\tyes\t(shadowed)\n"},
		{name: "find follows catalog order", args: []string{"find", "fsl"},
			catalogs:   []testCatalog{{name: "neuroimaging", apps: fslCatalog}, {name: "mylab", apps: labCatalog}},
			wantStdout: "fsl/6.0.3\tneuroimaging\timage registration\tyes\t\nfsl/6.0.3\tmylab\t\t\t(shadowed)\n"},
		{name: "find follows a reorder by catalog use", before: [][]string{{"catalog", "use", "mylab"}},
			args:       []string{"find", "fsl"},
			catalogs:   []testCatalog{{name: "neuroimaging", apps: fslCatalog}, {name: "mylab", apps: labCatalog}},
			wantStdout: "fsl/6.0.3\tmylab\t\t\t\nfsl/6.0.3\tneuroimaging\timage registration\tyes\t(shadowed)\n"},
		{name: "an unreadable catalog's hint", args: []string{"find", "fsl"},
			catalogs: []testCatalog{{name: "a", apps: `{"epoch": {"apps": {"epoch 1:2.0": {"version": "1"}}}}`}, {name: "neuroimaging", apps: fslCatalog}},
			wantCode: 1, wantStderrHas: "; to stop using it, run: sciget catalog unuse a\n"},
		{name: "a hidden copy still shadows", args: []string{"find", "fsl"},
			catalogs:   []testCatalog{{name: "a", apps: hiddenCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "fsl/6.0.3\tneuroimaging\timage registration\tyes\t(shadowed)\n"},
		{name: "a copy for another machine yields to a hidden one for this machine", args: []string{"info", "fsl/6.0.3"},
			catalogs:      []testCatalog{{name: "a", apps: armCatalog}, {name: "b", apps: hiddenCatalog}},
			wantStdoutHas: "Catalog:     b (also in: a, shadowed)\n"},
		{name: "a copy for another machine yields to one for this machine", args: []string{"info", "fsl/6.0.3"},
			catalogs:      []testCatalog{{name: "a", apps: armCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdoutHas: "Catalog:     neuroimaging (also in: a, shadowed)\n"},
		{name: "with no copy for this machine, the first listing wins", args: []string{"find", "--all", "fsl"},
			catalogs:   []testCatalog{{name: "a", apps: armCatalog}, {name: "b", apps: armCatalog}},
			wantStdout: "fsl/6.0.3\ta\t\t\t\nfsl/6.0.3\tb\t\t\t(shadowed)\n"},
		{name: "arch_amd64 can name another spelling", args: []string{"find", "fsl"},
			catalogs: []testCatalog{{name: "a", apps: `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1", "architecture": "k8"}}}}`}},
			config:   `{"arch_amd64": ["k8"]}`, wantStdout: "fsl/6.0.3\ta\t\t\t\n"},
		{name: "hidden settings are not completed", args: []string{"__complete", "config", "get", "arch_"},
			wantStdout: "arch_from_names\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "a hidden setting changed from its default is listed", args: []string{"config", "list"},
			config: `{"arch_any": []}`, wantStdoutHas: "arch_any\t[]\tuser\n"},
		{name: "a hidden setting can still be read", args: []string{"config", "get", "arch_any"},
			wantStdout: "[\"any\",\"all\",\"noarch\"]\n"},
		{name: "find --catalog lists a shadowed copy, with no note", args: []string{"find", "--catalog", "neuroimaging", "fsl"},
			catalogs:   []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "fsl/6.0.3\tneuroimaging\timage registration\tyes\t\n"},
		{name: "find --catalog ignores a catalog not refreshed", args: []string{"find", "--catalog", "neuroimaging", "fsl"},
			catalogs:   []testCatalog{{name: "mylab"}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "fsl/6.0.3\tneuroimaging\timage registration\tyes\t\n"},
		{name: "find --catalog empty", args: []string{"find", "--catalog", ""}, catalogs: neuroimaging, wantCode: 2,
			wantStderr: "sciget: --catalog must not be empty" + usageHint},
		{name: "find skips catalogs not in use", args: []string{"find", "fsl"},
			catalogs:   []testCatalog{{name: "mylab", apps: labCatalog, unused: true}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "fsl/6.0.3\tneuroimaging\timage registration\tyes\t\n"},
		{name: "find --json", args: []string{"find", "--json", "fsl"}, catalogs: neuroimaging,
			wantStdout: `[{"name":"fsl/6.0.3","tool":"fsl","version":"6.0.3","catalog":"neuroimaging","categories":["image registration"],` +
				`"description":"","launchers":[{"label":"fsleyes","args":["fsleyes"]}],"gpu":"","shadowed":false,"hidden":false}]` + "\n"},
		{name: "find --json no match", args: []string{"find", "--json", "spm"}, catalogs: neuroimaging, wantStdout: "[]\n"},
		{name: "find --json --all marks hidden", args: []string{"find", "--json", "--all", "fsl/6.0.3_arm64"}, catalogs: neuroimaging,
			wantStdout: `[{"name":"fsl/6.0.3_arm64","tool":"fsl","version":"6.0.3_arm64","catalog":"neuroimaging","categories":["image registration"],` +
				`"description":"","launchers":[],"gpu":"","shadowed":false,"hidden":true}]` + "\n"},
		{name: "find --json marks a shadowed copy", args: []string{"find", "--json", "fsl"},
			catalogs: []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: `[{"name":"fsl/6.0.3","tool":"fsl","version":"6.0.3","catalog":"mylab","categories":[],"description":"",` +
				`"launchers":[],"gpu":"","shadowed":false,"hidden":false},` +
				`{"name":"fsl/6.0.3","tool":"fsl","version":"6.0.3","catalog":"neuroimaging","categories":["image registration"],` +
				`"description":"","launchers":[{"label":"fsleyes","args":["fsleyes"]}],"gpu":"","shadowed":true,"hidden":false}]` + "\n"},
		{name: "find --json --catalog has no shadowed copy", args: []string{"find", "--json", "--catalog", "neuroimaging", "fsl"},
			catalogs: []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: `[{"name":"fsl/6.0.3","tool":"fsl","version":"6.0.3","catalog":"neuroimaging","categories":["image registration"],` +
				`"description":"","launchers":[{"label":"fsleyes","args":["fsleyes"]}],"gpu":"","shadowed":false,"hidden":false}]` + "\n"},
		{name: "find --json matches a container's description", args: []string{"find", "--json", "surface"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: `{"freesurfer": {"description": "Cortical surface\nreconstruction.", "apps": {"freesurfer 7.4.1": {"version": "1"}}}}`}},
			wantStdout: `[{"name":"freesurfer/7.4.1","tool":"freesurfer","version":"7.4.1","catalog":"neuroimaging","categories":[],` +
				`"description":"Cortical surface reconstruction.","launchers":[],"gpu":"","shadowed":false,"hidden":false}]` + "\n"},
		{name: "find --json lists a module entry's launchers", args: []string{"find", "--json", "octave"},
			catalogs:      []testCatalog{{name: "eessi", apps: guiApps, init: physicalCwd + "/main_test.go"}},
			wantStdoutHas: `"launchers":[{"label":"GNU Octave","args":["octave","--gui"]},{"label":"Octave CLI","args":["octave"]}],"gpu":""`},
		{name: "find --json --all marks a GPU build", args: []string{"find", "--json", "--all", "cuda"},
			catalogs: []testCatalog{{name: "eessi", apps: gpuApps, init: physicalCwd + "/main_test.go"}},
			config:   `{"gpu_cuda_check": ["/no-such-gpu"]}`, wantStdoutHas: `"gpu":"cuda","shadowed":false,"hidden":true}]`},
		{name: "find --json with a broken catalog prints nothing", args: []string{"find", "--json", "fsl"},
			catalogs: []testCatalog{{name: "a", apps: `{"epoch": {"apps": {"epoch 1:2.0": {"version": "1"}}}}`}, {name: "neuroimaging", apps: fslCatalog}},
			wantCode: 1, wantStderrHas: "; to stop using it, run: sciget catalog unuse a\n"},
		{name: "info shows a container's description", args: []string{"info", "fsl/6.0.3"},
			catalogs:      []testCatalog{{name: "neuroimaging", apps: `{"fsl": {"description": "FSL\ntools.", "apps": {"fsl 6.0.3": {"version": "1"}}}}`}},
			wantStdoutHas: "Catalog:     neuroimaging\nDescription: FSL tools.\nBuild:"},
		{name: "find with one catalog not downloaded", args: []string{"find"}, wantCode: 1,
			catalogs:      []testCatalog{{name: "mylab"}, {name: "neuroimaging", apps: fslCatalog}},
			wantStderrHas: "/catalogs/mylab-"},
		{name: "find completes versions", args: []string{"__complete", "find", "fsl/"}, catalogs: neuroimaging,
			wantStdout: "fsl/6.0.3\tbuilt 20200905\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "find completes the copy that runs", args: []string{"__complete", "find", "fsl/"},
			catalogs:   []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "fsl/6.0.3\tbuilt 20240101\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "find --all completes hidden versions", args: []string{"__complete", "find", "--all", "fsl/"},
			catalogs: neuroimaging, wantStdout: "fsl/6.0.3\tbuilt 20200905\nfsl/6.0.3_arm64\tbuilt 20260101\n:4\n",
			wantStderrHas: "Completion ended with directive"},
		{name: "find completes tool names", args: []string{"__complete", "find", "fs"}, catalogs: neuroimaging,
			wantStdout: "fsl/\n:6\n", wantStderrHas: "Completion ended with directive"},
		{name: "find completion without catalogs", args: []string{"__complete", "find", "fs"},
			wantStdout: ":1\n", wantStderrHas: "Completion ended with directive: ShellCompDirectiveError"},
		{name: "find reads cache_dir from the config", args: []string{"find"},
			config: `{"cache_dir": "/nowhere"}`, catalogs: []testCatalog{{name: "neuroimaging"}}, wantCode: 1,
			wantStderrHas: "sciget: no catalog at /nowhere/catalogs/neuroimaging-"},
		{name: "find with a broken config", args: []string{"find"}, catalogs: neuroimaging,
			config: `{"cache-dir": "/c"}`, wantCode: 1, wantStderrHas: "sciget: reading config "},
		{name: "find with a broken list", args: []string{"find"}, list: "{", wantCode: 1,
			wantStderrHas: "sciget: reading catalogs "},
		{name: "find completion with a broken config", args: []string{"__complete", "find", "fs"},
			catalogs: neuroimaging, config: "{", wantStdout: ":1\n",
			wantStderrHas: "Completion ended with directive: ShellCompDirectiveError"},

		{name: "refresh", args: []string{"refresh"}, catalogs: []testCatalog{{name: "neuroimaging"}},
			serve: map[string]string{"neuroimaging": fslCatalog}, wantStdout: "Catalog \"neuroimaging\" updated.\n"},
		{name: "refresh over max_catalog_size", args: []string{"refresh"}, catalogs: []testCatalog{{name: "neuroimaging"}},
			config: `{"max_catalog_size": 10}`, serve: map[string]string{"neuroimaging": fslCatalog}, wantCode: 1,
			wantStderrHas: "is larger than max_catalog_size (10 bytes)"},
		{name: "refresh when up to date", args: []string{"refresh"}, catalogs: neuroimaging,
			serve: map[string]string{"neuroimaging": fslCatalog}, wantStdout: "Catalog \"neuroimaging\" is up to date.\n"},
		{name: "refresh in order", args: []string{"refresh"},
			catalogs:     []testCatalog{{name: "mylab"}, {name: "neuroimaging", apps: fslCatalog}},
			serve:        map[string]string{"mylab": labCatalog, "neuroimaging": fslCatalog},
			wantRequests: []string{"/mylab/catalog.json", "/mylab/apps.json", "/neuroimaging/catalog.json", "/neuroimaging/apps.json"},
			wantStdout:   "Catalog \"mylab\" updated.\nCatalog \"neuroimaging\" is up to date.\n"},
		{name: "refresh carries on after a failure", args: []string{"refresh"},
			catalogs: []testCatalog{{name: "cryoem"}, {name: "neuroimaging"}},
			serve:    map[string]string{"neuroimaging": fslCatalog}, wantCode: 1,
			wantStdout:    "Catalog \"neuroimaging\" updated.\n",
			wantStderrHas: "sciget: catalog \"cryoem\": downloading catalog: http://127.0.0.1:"},
		{name: "refresh with two failures", args: []string{"refresh"},
			catalogs: []testCatalog{{name: "a"}, {name: "b"}}, serve: map[string]string{}, wantCode: 1,
			wantStderrHas: "/a/catalog.json returned 404 Not Found\nsciget: catalog \"b\": "},
		{name: "refresh skips catalogs not in use", args: []string{"refresh"},
			catalogs:     []testCatalog{{name: "old", unused: true}, {name: "neuroimaging"}},
			serve:        map[string]string{"old": fslCatalog, "neuroimaging": fslCatalog},
			wantRequests: []string{"/neuroimaging/catalog.json", "/neuroimaging/apps.json"},
			wantStdout:   "Catalog \"neuroimaging\" updated.\n"},
		{name: "refresh without catalogs", args: []string{"refresh"}, wantCode: 1, wantStderr: noCatalogs},
		{name: "refresh with none in use", args: []string{"refresh"}, wantCode: 1, wantStderr: noneInUse,
			catalogs: []testCatalog{{name: "neuroimaging", unused: true}}},
		{name: "refresh takes no arguments", args: []string{"refresh", "x"}, wantCode: 2,
			wantStderr: "sciget: unknown command \"x\" for \"sciget refresh\"" + usageHint},
		{name: "refresh with a broken config", args: []string{"refresh"}, config: `{"bogus": "x"}`, wantCode: 1,
			wantStderrHas: `unknown key "bogus"`},

		{name: "catalog add", args: []string{"catalog", "add", "neuroimaging", exampleURL("neuroimaging")},
			wantStdout: "Catalog \"neuroimaging\" added at the top. Run 'sciget refresh' to download it.\n",
			wantList:   []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true}}},
		{name: "catalog add puts it first", args: []string{"catalog", "add", "mylab", exampleURL("mylab")},
			catalogs:   []testCatalog{{name: "neuroimaging"}},
			wantStdout: "Catalog \"mylab\" added at the top. Run 'sciget refresh' to download it.\n",
			wantList: []catalog{{Name: "mylab", URL: exampleURL("mylab"), Use: true},
				{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true}}},
		{name: "catalog add --append", args: []string{"catalog", "add", "--append", "mylab", exampleURL("mylab")},
			catalogs:   []testCatalog{{name: "neuroimaging"}},
			wantStdout: "Catalog \"mylab\" added at the bottom. Run 'sciget refresh' to download it.\n",
			wantList: []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true},
				{Name: "mylab", URL: exampleURL("mylab"), Use: true}}},
		{name: "catalog add the same again", catalogs: []testCatalog{{name: "mylab"}, {name: "neuroimaging", unused: true}},
			args:         []string{"catalog", "add", "neuroimaging", exampleURL("neuroimaging")},
			wantListSame: true,
			wantStdout:   "Catalog \"neuroimaging\" already exists with the same settings; nothing to do.\n",
			wantList: []catalog{{Name: "mylab", URL: exampleURL("mylab"), Use: true},
				{Name: "neuroimaging", URL: exampleURL("neuroimaging")}}},
		{name: "catalog add a name with another URL", catalogs: []testCatalog{{name: "neuroimaging"}},
			args: []string{"catalog", "add", "neuroimaging", mirrorURL}, wantCode: 1, wantListSame: true,
			wantStderr: "sciget: catalog \"neuroimaging\" already exists with different settings; use --force-update to replace it, or choose another name\n",
			wantList:   []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true}}},
		{name: "catalog add --force-update", args: []string{"catalog", "add", "--force-update", "neuroimaging", mirrorURL},
			catalogs:   []testCatalog{{name: "mylab", apps: labCatalog}, {name: "neuroimaging", apps: fslCatalog}},
			wantStdout: "Catalog \"neuroimaging\" added at the top. Run 'sciget refresh' to download it.\n",
			wantList: []catalog{{Name: "neuroimaging", URL: mirrorURL, Use: true},
				{Name: "mylab", URL: exampleURL("mylab"), Use: true}},
			wantCaches: []string{"mylab"}},
		{name: "catalog add --force-update with a read-only list", readOnlyList: true,
			args:     []string{"catalog", "add", "--force-update", "neuroimaging", mirrorURL},
			catalogs: neuroimaging, wantCode: 1, wantStderrHas: "sciget: writing catalogs: ",
			wantList:   []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true}},
			wantCaches: []string{"neuroimaging"}},
		{name: "catalog add --force-update with a locked cache", lockedCaches: true,
			args:     []string{"catalog", "add", "--force-update", "neuroimaging", mirrorURL},
			catalogs: neuroimaging, wantCode: 1, wantStderrHas: "sciget: removing catalog cache: ",
			wantList: []catalog{{Name: "neuroimaging", URL: mirrorURL, Use: true}}},
		{name: "catalog add a name differing only in case", args: []string{"catalog", "add", "NeuroImaging", mirrorURL},
			catalogs: neuroimaging, wantCode: 1,
			wantStderr: "sciget: catalog \"NeuroImaging\" differs from \"neuroimaging\" only in case; choose another name\n",
			wantList:   []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true}}},
		{name: "a missing name's hint quotes the catalog", args: []string{"info", "--catalog", "My Lab", "fsl/9"},
			catalogs: []testCatalog{{name: "My Lab", apps: labCatalog}}, wantCode: 1,
			wantStderr: "sciget: no container named \"fsl/9\"; to list versions, run: sciget find --catalog 'My Lab' fsl; " +
				"to update the catalogs, run: sciget refresh\n"},
		{name: "catalog add a bad name", args: []string{"catalog", "add", "lab:2", exampleURL("mylab")}, wantCode: 2,
			wantStderr: "sciget: invalid catalog name \"lab:2\": must not have \"/\", \"\\\", \"..\", \":\" " +
				"or a control character" + usageHint},
		{name: "catalog add a missing file", args: []string{"catalog", "add", "mylab", "example.org/apps.json"}, wantCode: 1,
			wantStderr: "sciget: reading catalog: open " + filepath.Join(cwd, "example.org", "apps.json") + ": no such file or directory\n"},
		{name: "catalog add another scheme", args: []string{"catalog", "add", "mylab", "ftp://example.org/apps.json"}, wantCode: 2,
			wantStderr: "sciget: invalid catalog URL: must start with https:// or http://" + usageHint},
		{name: "catalog add a plain http URL", args: []string{"catalog", "add", "mylab", "http://mirror.local/apps.json"}, wantCode: 2,
			wantStderr: "sciget: invalid catalog URL: must use https; plain http is allowed only to this machine (localhost)" + usageHint},
		{name: "catalog add plain http to this machine is read", args: []string{"catalog", "add", "mylab", "http://localhost:1/catalog.json"},
			wantCode: 1, wantStderrHas: `sciget: downloading catalog: Get "http://localhost:1/catalog.json"`},
		{name: "catalog add a URL with credentials", args: []string{"catalog", "add", "mylab", "https://u:p@e.org/a.json"},
			wantCode: 2, wantStderr: "sciget: invalid catalog URL: must not contain credentials" + usageHint},
		{name: "catalog add without a URL", args: []string{"catalog", "add", "mylab"}, wantCode: 2,
			wantStderr: "sciget: accepts 2 arg(s), received 1" + usageHint},
		{name: "catalog add share", args: []string{"catalog", "add", "--dir", "/share", "--layout", "{tool}/{version}/{date}", "neuroimaging", exampleURL("neuroimaging")},
			wantStdout: "Catalog \"neuroimaging\" added at the top. Run 'sciget refresh' to download it.\n",
			wantList:   []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true, Dir: "/share", Layout: "{tool}/{version}/{date}"}}},
		{name: "catalog relative dir", args: []string{"catalog", "add", "--dir", "share", "a", exampleURL("a")},
			wantStdout: "Catalog \"a\" added at the top. Run 'sciget refresh' to download it.\n",
			wantList:   []catalog{{Name: "a", URL: exampleURL("a"), Use: true, Dir: filepath.Join(cwd, "share")}}},
		{name: "catalog empty layout", args: []string{"catalog", "add", "--dir", "/share", "--layout", "", "a", exampleURL("a")}, wantCode: 2,
			wantStderrHas: "sciget: invalid layout:"},

		{name: "catalog share no-op", catalogs: []testCatalog{{name: "neuroimaging", dir: "/share", layout: "{tool}/{version}/{date}"}},
			args: []string{"catalog", "add", "--dir", "/share", "--layout", "{tool}/{version}/{date}", "neuroimaging", exampleURL("neuroimaging")}, wantListSame: true,
			wantStdout: "Catalog \"neuroimaging\" already exists with the same settings; nothing to do.\n"},
		{name: "catalog share change needs force", catalogs: []testCatalog{{name: "neuroimaging"}},
			args: []string{"catalog", "add", "--dir", "/share", "neuroimaging", exampleURL("neuroimaging")}, wantCode: 1, wantListSame: true,
			wantStderrHas: "use --force-update"},
		{name: "catalog share update keeps cache", catalogs: neuroimaging,
			args:       []string{"catalog", "add", "--force-update", "--dir", "/share", "neuroimaging", exampleURL("neuroimaging")},
			wantStdout: "Catalog \"neuroimaging\" added at the top. Run 'sciget refresh' to download it.\n",
			wantList:   []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true, Dir: "/share"}}, wantCaches: []string{"neuroimaging"}},
		{name: "catalog layout change needs force", catalogs: []testCatalog{{name: "neuroimaging", dir: "/share"}},
			args: []string{"catalog", "add", "--dir", "/share", "--layout", "{tool}/{version}/{date}", "neuroimaging", exampleURL("neuroimaging")}, wantCode: 1, wantListSame: true,
			wantStderrHas: "use --force-update"},
		{name: "catalog layout update keeps cache", catalogs: []testCatalog{{name: "neuroimaging", dir: "/share", apps: fslCatalog}},
			args:       []string{"catalog", "add", "--force-update", "--dir", "/share", "--layout", "{tool}/{version}/{date}", "neuroimaging", exampleURL("neuroimaging")},
			wantStdout: "Catalog \"neuroimaging\" added at the top. Run 'sciget refresh' to download it.\n",
			wantList:   []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true, Dir: "/share", Layout: "{tool}/{version}/{date}"}}, wantCaches: []string{"neuroimaging"}},
		{name: "catalog layout requires dir", args: []string{"catalog", "add", "--layout", "{tool}/{version}/{date}", "a", exampleURL("a")}, wantCode: 2,
			wantStderr: "sciget: --layout requires --dir" + usageHint},
		{name: "catalog bad layout", args: []string{"catalog", "add", "--dir", "/share", "--layout", "{name}", "a", exampleURL("a")}, wantCode: 2,
			wantStderrHas: "sciget: invalid layout:"},
		{name: "catalog empty dir", args: []string{"catalog", "add", "--dir", "", "a", exampleURL("a")}, wantCode: 2,
			wantStderr: "sciget: --dir must not be empty" + usageHint},
		{name: "catalog use keeps share", args: []string{"catalog", "use", "a"}, catalogs: []testCatalog{{name: "a", dir: "/share", layout: "{tool}/{version}/{date}", unused: true}},
			wantStdout: "Catalog \"a\" in use at the top. Run 'sciget refresh' to update it.\n",
			wantList:   []catalog{{Name: "a", URL: exampleURL("a"), Use: true, Dir: "/share", Layout: "{tool}/{version}/{date}"}}},
		{name: "catalog unuse keeps share", args: []string{"catalog", "unuse", "a"}, catalogs: []testCatalog{{name: "a", dir: "/share", layout: "{tool}/{version}/{date}"}},
			wantStdout: "Catalog \"a\" no longer in use.\n",
			wantList:   []catalog{{Name: "a", URL: exampleURL("a"), Dir: "/share", Layout: "{tool}/{version}/{date}"}}},

		{name: "catalog remove", args: []string{"catalog", "remove", "neuroimaging"},
			catalogs: []testCatalog{{name: "neuroimaging", apps: fslCatalog},
				{name: "neuro", url: exampleURL("neuroimaging"), apps: fslCatalog}, {name: "mylab", apps: labCatalog}},
			wantStdout: "Catalog \"neuroimaging\" removed.\n",
			wantList: []catalog{{Name: "neuro", URL: exampleURL("neuroimaging"), Use: true},
				{Name: "mylab", URL: exampleURL("mylab"), Use: true}},
			wantCaches: []string{"mylab", "neuro"}},
		{name: "catalog remove the last one", args: []string{"catalog", "remove", "neuroimaging"},
			catalogs: neuroimaging, wantStdout: "Catalog \"neuroimaging\" removed.\n",
			wantList: []catalog{}, wantCaches: []string{}},
		{name: "catalog remove an unknown name", args: []string{"catalog", "remove", "x"}, wantCode: 1,
			wantStderr: "sciget: no catalog named \"x\"\n"},
		{name: "catalog use", args: []string{"catalog", "use", "mylab"},
			catalogs:   []testCatalog{{name: "neuroimaging"}, {name: "mylab", unused: true}},
			wantStdout: "Catalog \"mylab\" in use at the top. Run 'sciget refresh' to update it.\n",
			wantList: []catalog{{Name: "mylab", URL: exampleURL("mylab"), Use: true},
				{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true}}},
		{name: "catalog use --append", args: []string{"catalog", "use", "--append", "mylab"},
			catalogs:   []testCatalog{{name: "mylab"}, {name: "neuroimaging"}},
			wantStdout: "Catalog \"mylab\" in use at the bottom. Run 'sciget refresh' to update it.\n",
			wantList: []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging"), Use: true},
				{Name: "mylab", URL: exampleURL("mylab"), Use: true}}},
		{name: "catalog use an unknown name", args: []string{"catalog", "use", "x"}, wantCode: 1,
			wantStderr: "sciget: no catalog named \"x\"\n"},
		{name: "catalog unuse", args: []string{"catalog", "unuse", "neuroimaging"},
			catalogs:   []testCatalog{{name: "neuroimaging", apps: fslCatalog}, {name: "mylab"}},
			wantStdout: "Catalog \"neuroimaging\" no longer in use.\n",
			wantList: []catalog{{Name: "neuroimaging", URL: exampleURL("neuroimaging")},
				{Name: "mylab", URL: exampleURL("mylab"), Use: true}},
			wantCaches: []string{"neuroimaging"}},
		{name: "catalog unuse an unknown name", args: []string{"catalog", "unuse", "x"}, wantCode: 1,
			wantStderr: "sciget: no catalog named \"x\"\n"},
		{name: "catalog add a domains file", args: []string{"catalog", "add", "sci", domainsURL},
			wantStdout: "Catalog \"sci-eeg\" added at the top.\nCatalog \"sci-neuro\" added at the top. Run 'sciget refresh' to download them.\n",
			wantList: []catalog{{Name: "sci-eeg", URL: domainsURL, Domain: "eeg", Use: true},
				{Name: "sci-neuro", URL: domainsURL, Domain: "neuro", Use: true}}},
		{name: "catalog add a domains file --append", args: []string{"catalog", "add", "--append", "sci", domainsURL},
			catalogs:   []testCatalog{{name: "mylab"}},
			wantStdout: "Catalog \"sci-eeg\" added at the bottom.\nCatalog \"sci-neuro\" added at the bottom. Run 'sciget refresh' to download them.\n",
			wantList: []catalog{{Name: "mylab", URL: exampleURL("mylab"), Use: true},
				{Name: "sci-eeg", URL: domainsURL, Domain: "eeg", Use: true},
				{Name: "sci-neuro", URL: domainsURL, Domain: "neuro", Use: true}}},
		{name: "catalog add a domains file again adds only new keys", args: []string{"catalog", "add", "sci", domainsURL},
			catalogs: []testCatalog{{name: "sci-eeg", url: domainsURL, domain: "eeg"}},
			wantStdout: "Catalog \"sci-eeg\" already exists with the same settings; nothing to do.\n" +
				"Catalog \"sci-neuro\" added at the top. Run 'sciget refresh' to download it.\n",
			wantList: []catalog{{Name: "sci-neuro", URL: domainsURL, Domain: "neuro", Use: true},
				{Name: "sci-eeg", URL: domainsURL, Domain: "eeg", Use: true}}},
		{name: "catalog add a domains file with a key of another domain", args: []string{"catalog", "add", "sci", domainsURL},
			catalogs: []testCatalog{{name: "sci-eeg", url: domainsURL, domain: "neuro"}}, wantCode: 1, wantListSame: true,
			wantStderr: "sciget: catalog \"sci-eeg\" already exists with different settings; use --force-update to replace it, or choose another name\n"},
		{name: "catalog add a domains file with a system name", args: []string{"catalog", "add", "sci", domainsURL},
			list: "[]", systemCatalogs: []testCatalog{{name: "sci-neuro"}}, wantCode: 1, wantListSame: true,
			wantStderrHas: "sciget: catalog \"sci-neuro\" is set by "},
		{name: "catalog add a domains file with an empty domain", args: []string{"catalog", "add", "sci", placeholderURL},
			wantStdout: "Catalog \"sci-neuro\" added at the top.\n" +
				"Catalog \"sci-soon\" added at the top. It has no apps list yet. Run 'sciget refresh' to download them.\n",
			wantList: []catalog{{Name: "sci-neuro", URL: placeholderURL, Domain: "neuro", Use: true},
				{Name: "sci-soon", URL: placeholderURL, Domain: "soon", Use: true}}},
		{name: "catalog add an empty catalog", args: []string{"catalog", "add", "soon", emptyURL},
			wantStdout: "Catalog \"soon\" added at the top. It has no apps list yet. Run 'sciget refresh' to download it.\n",
			wantList:   []catalog{{Name: "soon", URL: emptyURL, Use: true}}},
		{name: "refresh an empty domain", args: []string{"refresh"},
			catalogs: []testCatalog{{name: "sci-neuro", url: placeholderURL, domain: "neuro"},
				{name: "sci-soon", url: placeholderURL, domain: "soon"}},
			wantStdout: "Catalog \"sci-neuro\" updated.\nCatalog \"sci-soon\" updated. It has no apps list yet.\n"},
		{name: "find beside an empty catalog", args: []string{"find", "fsl"},
			before: [][]string{{"refresh"}},
			catalogs: []testCatalog{{name: "sci-soon", url: placeholderURL, domain: "soon"},
				{name: "sci-neuro", url: placeholderURL, domain: "neuro"}},
			wantStdoutHas: "fsl/6.0.3"},
		{name: "catalog add an invalid catalog JSON", args: []string{"catalog", "add", "bad", badURL}, wantCode: 1,
			wantStderr: "sciget: " + badURL + " is not a valid catalog JSON: schemaVersion must be 1 or 2\n"},
		{name: "catalog add a module catalog", args: []string{"catalog", "add", "eessi", moduleURL},
			wantStdout: "Catalog \"eessi\" added at the top. Run 'sciget refresh' to download it.\n"},
		{name: "catalog add a module catalog with a share", args: []string{"catalog", "add", "eessi", moduleURL, "--dir", "/srv/share"},
			wantCode: 1, wantStderr: "sciget: " + moduleURL + " is a module catalog, which has no share; add it without --dir\n"},
		{name: "catalog add a relative file", args: []string{"catalog", "add", "rel", relativeURL},
			wantStdout: "Catalog \"rel\" added at the top. Run 'sciget refresh' to download it.\n",
			wantList:   []catalog{{Name: "rel", URL: exampleURL("relative"), Use: true}}},
		{name: "refresh a domain of a domains file", args: []string{"refresh"},
			catalogs:   []testCatalog{{name: "sci-neuro", url: domainsURL, domain: "neuro"}},
			wantStdout: "Catalog \"sci-neuro\" updated.\n"},
		{name: "find after refreshing a domain", args: []string{"find", "fsl"},
			before:        [][]string{{"refresh"}},
			catalogs:      []testCatalog{{name: "sci-neuro", url: domainsURL, domain: "neuro"}},
			wantStdoutHas: "fsl/6.0.3"},
		{name: "catalog list shows a domain", args: []string{"catalog", "list"},
			catalogs:   []testCatalog{{name: "sci-neuro", url: domainsURL, domain: "neuro"}},
			wantStdout: "sci-neuro\t1\tuser\t" + domainsURL + "#neuro\t\n"},
		{name: "download_urls is no longer a setting", args: []string{"find"}, config: `{"download_urls": []}`,
			catalogs: neuroimaging, wantCode: 1, wantStderrHas: `unknown key "download_urls"`},
		{name: "catalog list", args: []string{"catalog", "list"},
			catalogs: []testCatalog{{name: "mylab"}, {name: "old", unused: true}, {name: "neuroimaging"}},
			wantStdout: "mylab\t1\tuser\t" + exampleURL("mylab") + "\t\nold\t-\tuser\t" + exampleURL("old") +
				"\t\nneuroimaging\t2\tuser\t" + exampleURL("neuroimaging") + "\t\n"},
		{name: "catalog alone lists", args: []string{"catalog"}, catalogs: []testCatalog{{name: "mylab"}},
			wantStdout: "mylab\t1\tuser\t" + exampleURL("mylab") + "\t\n"},
		{name: "catalog list with a broken list", args: []string{"catalog", "list"}, list: "{", wantCode: 1,
			wantStderrHas: "sciget: reading catalogs "},
		{name: "catalog use completes names", args: []string{"__complete", "catalog", "use", "n"},
			catalogs:   []testCatalog{{name: "mylab"}, {name: "neuroimaging"}},
			wantStdout: "neuroimaging\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "catalog remove completes names", args: []string{"__complete", "catalog", "remove", ""},
			catalogs:   []testCatalog{{name: "mylab"}, {name: "neuroimaging"}},
			wantStdout: "mylab\nneuroimaging\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "catalog unuse completes names", args: []string{"__complete", "catalog", "unuse", "m"},
			catalogs:   []testCatalog{{name: "mylab"}, {name: "neuroimaging"}},
			wantStdout: "mylab\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "catalog completion with a broken list", args: []string{"__complete", "catalog", "use", ""},
			list: "{", wantStdout: ":1\n", wantStderrHas: "Completion ended with directive: ShellCompDirectiveError"},

		// The system layer: catalogs and settings an admin set with --system.
		{name: "catalog list with a system catalog", args: []string{"catalog", "list"},
			catalogs: []testCatalog{{name: "mylab"}}, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout: "mylab\t1\tuser\t" + exampleURL("mylab") + "\t\nneuro\t2\tsystem\t" + exampleURL("neuro") + "\t\n"},
		{name: "a user catalog hides a system one of the same name", args: []string{"catalog", "list"},
			catalogs: []testCatalog{{name: "neuro", url: labURL}}, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout: "neuro\t1\tuser\t" + labURL + "\t\n"},
		{name: "catalog unuse of a system catalog records only that", args: []string{"catalog", "unuse", "neuro"},
			systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout:     "Catalog \"neuro\" no longer in use.\n", wantList: []catalog{{Name: "neuro"}}},
		{name: "an unused system catalog is listed as unused", args: []string{"catalog", "list"},
			before: [][]string{{"catalog", "unuse", "neuro"}}, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout: "neuro\t-\tsystem\t" + exampleURL("neuro") + "\t\n"},
		{name: "catalog use of a system catalog", args: []string{"catalog", "use", "neuro"},
			list: `[{"name": "neuro", "use": false}]`, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout: "Catalog \"neuro\" in use. Run 'sciget refresh' to update it.\n",
			wantList:   []catalog{{Name: "neuro", Use: true}}},
		{name: "catalog use --append of a system catalog", args: []string{"catalog", "use", "--append", "neuro"},
			systemCatalogs: []testCatalog{{name: "neuro"}}, wantCode: 2,
			wantStderrHas: "--append cannot move it"},
		{name: "a switch for a system catalog that has gone is ignored", args: []string{"catalog", "list"},
			list: `[{"name": "neuro", "use": false}]`, wantStdout: ""},
		{name: "catalog remove of a system catalog", args: []string{"catalog", "remove", "neuro"},
			systemCatalogs: []testCatalog{{name: "neuro"}}, wantCode: 1,
			wantStderrHas: "catalogs.json; an admin can change it with --system\n"},
		{name: "catalog remove of a switch shows the system catalog", args: []string{"catalog", "remove", "neuro"},
			list: `[{"name": "neuro", "use": false}]`, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout: "Catalog \"neuro\" removed.\n", wantList: []catalog{}},
		{name: "catalog remove of a shadow keeps the cache it shares", args: []string{"catalog", "remove", "neuro"},
			catalogs: []testCatalog{{name: "neuro", apps: "[]"}}, systemCatalogs: []testCatalog{{name: "neuro", apps: "[]"}},
			wantStdout: "Catalog \"neuro\" removed.\n", wantCaches: []string{"neuro"}},
		{name: "catalog add of a system name", args: []string{"catalog", "add", "neuro", labURL},
			systemCatalogs: []testCatalog{{name: "neuro"}}, wantCode: 1, wantStderrHas: "catalogs.json; choose another name\n"},
		{name: "catalog add of a system name even with --force-update",
			args:           []string{"catalog", "add", "--force-update", "neuro", labURL},
			systemCatalogs: []testCatalog{{name: "neuro"}}, wantCode: 1, wantStderrHas: "choose another name"},
		{name: "catalog add of a system catalog as it is", args: []string{"catalog", "add", "neuro", exampleURL("neuro")},
			systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout:     "Catalog \"neuro\" already exists with the same settings; nothing to do.\n"},
		{name: "catalog add --append stays before system catalogs", args: []string{"catalog", "list"},
			before:         [][]string{{"catalog", "add", "--append", "mylab", exampleURL("mylab")}},
			systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout:     "mylab\t1\tuser\t" + exampleURL("mylab") + "\t\nneuro\t2\tsystem\t" + exampleURL("neuro") + "\t\n"},
		{name: "only system catalogs, none in use", args: []string{"find"},
			list: `[{"name": "neuro", "use": false}]`, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantCode: 1, wantStderr: "sciget: no catalogs in use; run 'sciget catalog use <name>'\n"},
		{name: "catalog add --system", args: []string{"catalog", "add", "--system", "neuro", exampleURL("neuro")},
			wantStdout:     "Catalog \"neuro\" added at the top. Run 'sciget refresh' to download it.\n",
			wantSystemList: []catalog{{Name: "neuro", URL: exampleURL("neuro"), Use: true}}, wantCaches: []string{}},
		{name: "catalog add --system ignores a broken user list",
			args: []string{"catalog", "add", "--system", "neuro", exampleURL("neuro")}, list: "{", config: "{",
			wantStdout:     "Catalog \"neuro\" added at the top. Run 'sciget refresh' to download it.\n",
			wantSystemList: []catalog{{Name: "neuro", URL: exampleURL("neuro"), Use: true}}},
		{name: "catalog add --system --force-update keeps caches",
			args:           []string{"catalog", "add", "--system", "--force-update", "neuro", labURL},
			systemCatalogs: []testCatalog{{name: "neuro", apps: "[]"}},
			wantStdout:     "Catalog \"neuro\" added at the top. Run 'sciget refresh' to download it.\n",
			wantSystemList: []catalog{{Name: "neuro", URL: labURL, Use: true}}, wantCaches: []string{"neuro"}},
		{name: "catalog remove --system keeps caches", args: []string{"catalog", "remove", "--system", "neuro"},
			systemCatalogs: []testCatalog{{name: "neuro", apps: "[]"}},
			wantStdout:     "Catalog \"neuro\" removed.\n", wantSystemList: []catalog{}, wantCaches: []string{"neuro"}},
		{name: "catalog unuse --system", args: []string{"catalog", "unuse", "--system", "neuro"},
			systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout:     "Catalog \"neuro\" no longer in use.\n", wantSystemList: []catalog{{Name: "neuro", URL: exampleURL("neuro")}}},
		{name: "catalog use --system --append", args: []string{"catalog", "use", "--system", "--append", "neuro"},
			systemCatalogs: []testCatalog{{name: "neuro"}, {name: "other"}},
			wantStdout:     "Catalog \"neuro\" in use at the bottom. Run 'sciget refresh' to update it.\n",
			wantSystemList: []catalog{{Name: "other", URL: exampleURL("other"), Use: true}, {Name: "neuro", URL: exampleURL("neuro"), Use: true}}},
		{name: "catalog remove completes only the user's", args: []string{"__complete", "catalog", "remove", ""},
			catalogs: []testCatalog{{name: "mylab"}}, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout: "mylab\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "catalog use completes system catalogs too", args: []string{"__complete", "catalog", "use", ""},
			catalogs: []testCatalog{{name: "mylab"}}, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout: "mylab\nneuro\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "--system completes the system's", args: []string{"__complete", "catalog", "remove", "--system", ""},
			catalogs: []testCatalog{{name: "mylab"}}, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout: "neuro\n:4\n", wantStderrHas: "Completion ended with directive"},
		{name: "config get of a system value prints only the value", args: []string{"config", "get", "display_start_command"},
			systemConfig: `{"display_start_command": ["/s"]}`, wantStdout: "[\"/s\"]\n"},
		{name: "config list names the system as the source", args: []string{"config", "list"},
			systemConfig: `{"display_start_command": ["/s"]}`, wantStdoutHas: "display_start_command\t[\"/s\"]\tsystem\n"},
		{name: "a user value wins over the system's", args: []string{"config", "get", "auto_pull"},
			config: `{"auto_pull": true}`, systemConfig: `{"auto_pull": false}`, wantStdout: "true\n"},
		{name: "config set --system", args: []string{"config", "set", "--system", "auto_pull", "true"},
			wantSystemConfig: "{\n  \"auto_pull\": true\n}\n"},
		{name: "config set --system keeps the user's file out", args: []string{"config", "set", "--system", "auto_pull", "true"},
			config: `{"parallel_pulls": 2}`, wantConfig: `{"parallel_pulls": 2}`, wantSystemConfig: "{\n  \"auto_pull\": true\n}\n"},
		{name: "config set --system of a per-user key", args: []string{"config", "set", "--system", "cache_dir", "/c"},
			wantCode: 2, wantStderr: "sciget: cache_dir can only be set per user" + usageHint},
		{name: "a per-user key in the system file", args: []string{"config", "get", "auto_pull"},
			systemConfig: `{"container_dir": "/c"}`, wantCode: 1, wantStderrHas: "container_dir can only be set per user\n"},
		{name: "an invalid system file", args: []string{"config", "list"},
			systemConfig: "{", wantCode: 1, wantStderrHas: "sciget: reading config "},
		{name: "config unset --system", args: []string{"config", "unset", "--system", "auto_pull"},
			systemConfig: `{"auto_pull": true}`, wantSystemConfig: "{}\n"},
		{name: "config unset of a key only the system sets writes nothing", args: []string{"config", "unset", "auto_pull"},
			config: "{ }", systemConfig: `{"auto_pull": true}`, wantConfig: "{ }"},
		{name: "config set does not copy system values", args: []string{"config", "set", "parallel_pulls", "2"},
			config: "{}", systemConfig: `{"auto_pull": true}`, wantConfig: "{\n  \"parallel_pulls\": 2\n}\n"},
		{name: "doctor names a user catalog hiding a system one", args: []string{"doctor"},
			catalogs: []testCatalog{{name: "neuro", url: labURL}}, systemCatalogs: []testCatalog{{name: "neuro"}},
			wantStdout: "Your catalog neuro hides the system catalog of the same name (" + exampleURL("neuro") + "). Fix it with:\n" +
				"  sciget catalog remove neuro\n"},
		{name: "doctor names a setting equal to the system's", args: []string{"doctor"},
			config: `{"auto_pull": true}`, systemConfig: `{"auto_pull": true}`,
			wantStdoutHas: "Your config sets auto_pull to the same value as "},
		{name: "doctor accepts a deliberate override", args: []string{"doctor"},
			config: `{"auto_pull": true}`, systemConfig: `{"auto_pull": false}`, wantStdout: "No problems found.\n"},

		{name: "config lists", args: []string{"config"}, config: `{"cache_dir": "/c"}`, env: map[string]string{"XDG_DATA_HOME": "/data"},
			wantStdout: "cache_dir\t/c\tuser\n" + otherDefaults},
		{name: "config list", args: []string{"config", "list"}, config: `{"cache_dir": "/c"}`, env: map[string]string{"XDG_DATA_HOME": "/data"},
			wantStdout: "cache_dir\t/c\tuser\n" + otherDefaults},
		{name: "config with an unknown subcommand", args: []string{"config", "bogus"}, wantCode: 2,
			wantStderr: "sciget: unknown command \"bogus\" for \"sciget config\"" + usageHint},
		{name: "config get a default", args: []string{"config", "get", "cache_dir"},
			wantStdoutHas: string(filepath.Separator) + "sciget\n"},
		{name: "config get an override", args: []string{"config", "get", "cache_dir"},
			config: `{"cache_dir": "/c"}`, wantStdout: "/c\n"},
		// Each platform words this differently, but every message ends in
		// "defined", so a usage hint after it would fail the row.
		{name: "config get with a broken environment", args: []string{"config", "get", "cache_dir"},
			env: map[string]string{"XDG_CACHE_HOME": "", "HOME": "", "LocalAppData": ""}, wantCode: 1,
			wantStderrHas: "defined\n"},
		{name: "config get an unknown key", args: []string{"config", "get", "cache-dir"}, wantCode: 2,
			wantStderr: "sciget: unknown key \"cache-dir\"; valid keys: " + strings.Join(keyNames, ", ") + usageHint},
		{name: "config get without a key", args: []string{"config", "get"}, wantCode: 2,
			wantStderr: "sciget: accepts 1 arg(s), received 0" + usageHint},
		{name: "config set", args: []string{"config", "set", "cache_dir", "/c"},
			wantConfig: "{\n  \"cache_dir\": \"/c\"\n}\n"},
		{name: "config set a list", args: []string{"config", "set", "apptainer_extra_args", `[ "--nv" ]`},
			wantConfig: "{\n  \"apptainer_extra_args\": [\n    \"--nv\"\n  ]\n}\n"},
		{name: "config set a number", args: []string{"config", "set", "max_catalog_size", "1024"},
			wantConfig: "{\n  \"max_catalog_size\": 1024\n}\n"},
		{name: "config set a bool", args: []string{"config", "set", "use_catalog_args", "false"},
			wantConfig: "{\n  \"use_catalog_args\": false\n}\n"},
		{name: "config set a list that is not JSON", args: []string{"config", "set", "apptainer_extra_args", "x"}, wantCode: 2,
			wantStderr: "sciget: invalid apptainer_extra_args: must be a JSON array of strings" + usageHint},
		{name: "config set a bool that is not true or false", args: []string{"config", "set", "use_catalog_args", "yes"}, wantCode: 2,
			wantStderr: "sciget: invalid use_catalog_args: must be true or false" + usageHint},
		{name: "config set a size over the cap", args: []string{"config", "set", "max_catalog_size", "2199023255552"}, wantCode: 2,
			wantStderr: "sciget: invalid max_catalog_size: must be from 1 to 1099511627776 (1 TiB)" + usageHint},
		{name: "config set an unknown placeholder", args: []string{"config", "set", "apptainer_exec_args", `["{foo}"]`}, wantCode: 2,
			wantStderr: "sciget: invalid apptainer_exec_args: \"{foo}\" is not a known placeholder" + usageHint},
		{name: "config set a placeholder outside the verb args", args: []string{"config", "set", "apptainer_extra_args", `["{pwd}"]`}, wantCode: 2,
			wantStderr: "sciget: invalid apptainer_extra_args: \"{pwd}\" must not contain { or }" + usageHint},
		{name: "config get a list", args: []string{"config", "get", "apptainer_global_args"}, wantStdout: "[\"--silent\"]\n"},
		{name: "config with a value of the wrong type", args: []string{"config", "get", "apptainer_extra_args"},
			config: `{"apptainer_extra_args": "--nv"}`, wantCode: 1,
			wantStderrHas: "invalid apptainer_extra_args: must be a JSON array of strings"},
		{name: "config set on a read-only file", args: []string{"config", "set", "cache_dir", "/d"},
			config: `{"cache_dir": "/c"}`, readOnly: true, wantCode: 1,
			wantStderrHas: "sciget: writing config: ", wantConfig: `{"cache_dir": "/c"}`},
		{name: "config set leaves a file that is not a config", args: []string{"config", "set", "cache_dir", "/c"},
			config: "export X=1\n", wantCode: 1, wantStderrHas: "sciget: reading config ",
			wantConfig: "export X=1\n"},
		{name: "config set leaves a config with an unknown key", args: []string{"config", "set", "cache_dir", "/c"},
			config: `{"CACHE_DIR": "/x"}`, wantCode: 1,
			wantStderrHas: `unknown key "CACHE_DIR"`, wantConfig: `{"CACHE_DIR": "/x"}`},
		{name: "config unset of a key that is not set writes nothing", args: []string{"config", "unset", "cache_dir"},
			config: "{ }", wantConfig: "{ }"},
		{name: "config set an empty value", args: []string{"config", "set", "cache_dir", ""}, wantCode: 2,
			wantStderr: "sciget: invalid cache_dir: must be an absolute path" + usageHint},
		{name: "config list takes no arguments", args: []string{"config", "list", "x"}, wantCode: 2,
			wantStderr: "sciget: unknown command \"x\" for \"sciget config list\"" + usageHint},
		{name: "config unset", args: []string{"config", "unset", "cache_dir"},
			config: `{"cache_dir": "/c"}`, wantConfig: "{}\n"},
		{name: "config completes keys", args: []string{"__complete", "config", "get", "c"},
			wantStdout: "cache_dir\ncontainer_dir\ncontainer_layout\n:4\n", wantStderrHas: "Completion ended with directive"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if (tt.readOnly || tt.readOnlyList || tt.lockedCaches) && os.Geteuid() == 0 {
				t.Skip("root ignores file modes")
			}
			setCacheHome(t, t.TempDir())
			t.Setenv("XDG_DATA_HOME", t.TempDir())
			cache, err := os.UserCacheDir()
			if err != nil {
				t.Fatal(err)
			}
			cacheDir := filepath.Join(cache, "sciget")
			configFile := filepath.Join(t.TempDir(), "config.json")
			listFile := filepath.Join(filepath.Dir(configFile), "catalogs.json")
			t.Setenv("SCIGET_CONFIG", configFile)
			// The placeholders read these; rows set them through env.
			for _, k := range []string{"DISPLAY", "XAUTHORITY", "TMP", "TMPDIR", "TEMP", "TEMPDIR", "SCIGET_SESSION"} {
				t.Setenv(k, "")
			}
			// Set, even empty, these give the prompt to the caller.
			for _, k := range []string{"APPTAINERENV_PS1", "SINGULARITYENV_PS1"} {
				t.Setenv(k, "")
				os.Unsetenv(k)
			}
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			store := filepath.Join(os.Getenv("XDG_DATA_HOME"), "sciget", "containers")
			for _, p := range tt.stored {
				if err := os.MkdirAll(filepath.Join(store, p), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for name, body := range tt.cached {
				path := filepath.Join(cacheDir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var execArgs []string
			runApptainer = func(path string, args, env []string) error {
				execArgs = args
				return nil
			}
			defer func() { runApptainer = execApptainer }()
			var session []string
			runSession = func(path string, argv, env []string, lock *os.File) error {
				dir := ""
				for _, kv := range env {
					if v, ok := strings.CutPrefix(kv, "SCIGET_SESSION="); ok {
						dir = v
					}
				}
				entries, err := os.ReadDir(filepath.Join(dir, "current"))
				if err != nil {
					t.Fatal(err)
				}
				session = []string{}
				for _, e := range entries {
					session = append(session, e.Name())
				}
				if tt.sessionStatus != 0 {
					return exitStatus(tt.sessionStatus)
				}
				return nil
			}
			defer func() { runSession = runSessionShell }()

			base := ""
			var requests []string
			if tt.serve != nil {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests = append(requests, r.URL.Path)
					name, file, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
					body, ok := tt.serve[name]
					if file == "catalog.json" {
						body = testCatalogJSON
					}
					if !ok || file != "catalog.json" && file != "apps.json" {
						http.NotFound(w, r)
						return
					}
					io.WriteString(w, body)
				}))
				defer srv.Close()
				base = srv.URL
			}

			if tt.config != "" {
				mode := os.FileMode(0o600)
				if tt.readOnly {
					mode = 0o400
				}
				if err := os.WriteFile(configFile, []byte(tt.config), mode); err != nil {
					t.Fatal(err)
				}
			}
			sysDir := t.TempDir()
			setSystemDir(t, sysDir)
			if tt.systemConfig != "" {
				if err := os.WriteFile(filepath.Join(sysDir, "config.json"), []byte(tt.systemConfig), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// buildList returns the catalogs as JSON, writing each one's
			// apps.json into the cache.
			buildList := func(tcs []testCatalog) string {
				var catalogs []catalog
				for _, tc := range tcs {
					c := catalog{Name: tc.name, URL: tc.url, Domain: tc.domain, Use: !tc.unused, Dir: tc.dir, Layout: tc.layout}
					switch {
					case c.URL != "":
					case base != "":
						c.URL = base + "/" + tc.name + "/catalog.json"
					default:
						c.URL = exampleURL(tc.name)
					}
					catalogs = append(catalogs, c)
					if tc.apps != "" {
						dir := c.dir(cacheDir)
						if err := os.MkdirAll(dir, 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(dir, "apps.json"), []byte(tc.apps), 0o644); err != nil {
							t.Fatal(err)
						}
						catalogJSON := testCatalogJSON
						if tc.noMirrors {
							catalogJSON = `{"schemaVersion": 1, "appJsonUrl": "apps.json"}`
						}
						if tc.init != "" {
							catalogJSON = `{"schemaVersion": 2, "appJsonUrl": "apps.json", "init": "` + tc.init + `"}`
						}
						if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(catalogJSON), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}
				data, err := json.Marshal(catalogs)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			list := tt.list
			if tt.catalogs != nil {
				list = buildList(tt.catalogs)
			}
			if tt.systemCatalogs != nil {
				if err := os.WriteFile(filepath.Join(sysDir, "catalogs.json"), []byte(buildList(tt.systemCatalogs)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if list != "" {
				mode := os.FileMode(0o600)
				if tt.readOnlyList {
					mode = 0o400
				}
				if err := os.WriteFile(listFile, []byte(list), mode); err != nil {
					t.Fatal(err)
				}
			}
			if tt.lockedCaches {
				locked := filepath.Join(cacheDir, "catalogs")
				if err := os.Chmod(locked, 0o555); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(locked, 0o755) })
			}

			for _, args := range tt.before {
				var out bytes.Buffer
				if code := run(args, &out, &out); code != 0 {
					t.Fatalf("%q exited %d: %s", args, code, out.String())
				}
			}
			sessionDir := ""
			if tt.session != nil {
				sessionDir = filepath.Join(cacheDir, "sessions", sessionPrefix()+"t")
				if err := os.MkdirAll(sessionDir, 0o700); err != nil {
					t.Fatal(err)
				}
				st := sessionState{Vars: map[string]sessionVar{}, Tools: tt.session}
				if err := rebuildSession(sessionDir, &st, "/sciget", io.Discard); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SCIGET_SESSION", sessionDir)
				t.Setenv("SCIGET_APPLIED", "1")
			}
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			if sessionDir != "" {
				if entries, err := os.ReadDir(filepath.Join(sessionDir, "current")); err == nil {
					session = []string{}
					for _, e := range entries {
						session = append(session, e.Name())
					}
				}
				if tt.wantTools != nil {
					st, err := readSession(sessionDir)
					var names []string
					for _, tool := range st.Tools {
						names = append(names, tool.Name)
					}
					if err != nil || !slices.Equal(names, tt.wantTools) {
						t.Errorf("session tools %q, %v; want %q", names, err, tt.wantTools)
					}
				}
			}
			if tt.wantSession != nil && !slices.Equal(session, tt.wantSession) {
				t.Errorf("session commands = %q, want %q", session, tt.wantSession)
			}
			paths := strings.NewReplacer("<store>", store, "<cwd>", physicalCwd)
			if tt.wantExec != nil {
				want := slices.Clone(tt.wantExec)
				for i, a := range want {
					want[i] = paths.Replace(a)
				}
				if !slices.Equal(execArgs, want) {
					t.Errorf("exec args = %q, want %q", execArgs, want)
				}
			} else if execArgs != nil {
				t.Errorf("exec args = %q, want no hand-over", execArgs)
			}
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			got := stdout.String()
			if tt.wantStdoutLacks != "" && strings.Contains(got, tt.wantStdoutLacks) {
				t.Errorf("stdout contains %q: %q", tt.wantStdoutLacks, got)
			}
			if tt.wantStdoutHas != "" {
				if !strings.Contains(got, tt.wantStdoutHas) {
					t.Errorf("stdout = %q, want it to contain %q", got, tt.wantStdoutHas)
				}
			} else if want := paths.Replace(tt.wantStdout); got != want {
				t.Errorf("stdout = %q, want %q", got, want)
			}
			got = stderr.String()
			if tt.wantStderrHas != "" {
				if !strings.Contains(got, tt.wantStderrHas) {
					t.Errorf("stderr = %q, want it to contain %q", got, tt.wantStderrHas)
				}
			} else if got != tt.wantStderr {
				t.Errorf("stderr = %q, want %q", got, tt.wantStderr)
			}
			if tt.wantConfig != "" {
				data, err := os.ReadFile(configFile)
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != tt.wantConfig {
					t.Errorf("config file = %q, want %q", data, tt.wantConfig)
				}
			}
			// The setup writes compact JSON and sciget indents it, so any
			// rewrite changes the bytes.
			if tt.wantListSame {
				data, err := os.ReadFile(listFile)
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != list {
					t.Errorf("catalogs.json rewritten: %q, want %q", data, list)
				}
			}
			if tt.wantList != nil {
				catalogs, err := loadCatalogList(listFile)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(catalogs, tt.wantList) {
					t.Errorf("catalogs.json = %v, want %v", catalogs, tt.wantList)
				}
			}
			if tt.wantSystemList != nil {
				catalogs, err := loadCatalogList(filepath.Join(sysDir, "catalogs.json"))
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(catalogs, tt.wantSystemList) {
					t.Errorf("system catalogs.json = %v, want %v", catalogs, tt.wantSystemList)
				}
			}
			if tt.wantSystemConfig != "" {
				data, err := os.ReadFile(filepath.Join(sysDir, "config.json"))
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != tt.wantSystemConfig {
					t.Errorf("system config.json = %q, want %q", data, tt.wantSystemConfig)
				}
			}
			if tt.wantCaches != nil {
				entries, err := os.ReadDir(filepath.Join(cacheDir, "catalogs"))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				names := []string{}
				for _, e := range entries {
					names = append(names, e.Name()[:strings.LastIndex(e.Name(), "-")])
				}
				slices.Sort(names)
				if !slices.Equal(names, tt.wantCaches) {
					t.Errorf("cache dirs = %q, want %q", names, tt.wantCaches)
				}
			}
			if tt.wantRequests != nil && !slices.Equal(requests, tt.wantRequests) {
				t.Errorf("requests = %q, want %q", requests, tt.wantRequests)
			}
		})
	}
}

// setConfigHome points the user config directory at dir on every platform
// os.UserConfigDir supports.
func setConfigHome(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"XDG_CONFIG_HOME", "HOME", "AppData"} {
		t.Setenv(name, dir)
	}
}

// setCacheHome points the user cache directory at dir on every platform
// os.UserCacheDir supports, so no test reads or writes a real cache.
func setCacheHome(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, dir)
	}
}

func TestExitCode(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantCode   int
		wantStderr string
	}{
		{name: "no error"},
		{name: "wrapped usage error", err: fmt.Errorf("x: %w", usageError{"y"}), wantCode: 2,
			wantStderr: "sciget: x: y\nRun 'sciget help' for usage.\n"},
		{name: "ordinary error", err: errors.New("download failed"), wantCode: 1,
			wantStderr: "sciget: download failed\n"},
		{name: "joined errors, one per line", err: errors.Join(errors.New("a failed"), errors.New("b failed")),
			wantCode: 1, wantStderr: "sciget: a failed\nsciget: b failed\n"},
		{name: "two-line usage error", err: usageError{"a\nb"}, wantCode: 2,
			wantStderr: "sciget: a\nsciget: b\nRun 'sciget help' for usage.\n"},
		{name: "escape sequences removed, lines kept", err: errors.New("404 Not \x1b[31mFound\x1b[0m\nb \x1b]0;x\x07failed"),
			wantCode: 1, wantStderr: "sciget: 404 Not Found\nsciget: b failed\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := exitCode(tt.err, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if got := stderr.String(); got != tt.wantStderr {
				t.Errorf("stderr = %q, want %q", got, tt.wantStderr)
			}
		})
	}
}

func TestOMOPVREFlow(t *testing.T) {
	oldArch := hostArch
	hostArch = "amd64"
	t.Cleanup(func() { hostArch = oldArch })

	base := t.TempDir()
	store := filepath.Join(base, "store")
	cache := filepath.Join(base, "cache")
	cfgPath := filepath.Join(base, "config.json")
	t.Setenv("SCIGET_CONFIG", cfgPath)
	if err := writeConfig(cfgPath, map[string]string{
		"cache_dir": cache, "container_dir": store, "apptainer_path": "/bin/sh",
	}); err != nil {
		t.Fatal(err)
	}

	domainsDir := filepath.Join(base, "repo")
	neuroApps := `{
		"fsl": {"categories": ["imaging"], "apps": {"fsl 6.0.3": {"version": "20200905"}}},
		"rstudio": {"categories": ["ide"], "apps": {"rstudio 2026.11.1": {"version": "20261201"}}}
	}`
	omopApps := `{
		"whiterabbit": {"categories": ["omop", "etl"], "apps": {
			"whiterabbit 1.0.0": {"version": "20261220", "pass_env": ["WHITERABBIT_HEAP", "WHITERABBIT_EXTRA_JDBC_DIR"]},
			"whiteRabbitGUI-whiterabbit 1.0.0": {"version": "20261220", "exec": "whiteRabbit", "pass_env": ["WHITERABBIT_EXTRA_JDBC_DIR", "WHITERABBIT_HEAP"]},
			"Rabbit-in-a-HatGUI-whiterabbit 1.0.0": {"version": "20261220", "exec": "rabbitInAHat", "pass_env": ["WHITERABBIT_HEAP", "WHITERABBIT_EXTRA_JDBC_DIR"]}
		}},
		"usagi": {"categories": ["omop", "vocabulary"], "apps": {
			"usagi 1.4.3": {"version": "20261220", "pass_env": ["USAGI_INDEX_DIR", "USAGI_WORK_DIR", "USAGI_HEAP"]},
			"usagiGUI-usagi 1.4.3": {"version": "20261220", "exec": "usagi", "pass_env": ["USAGI_HEAP", "USAGI_INDEX_DIR", "USAGI_WORK_DIR"]},
			"usagi-build-index-usagi 1.4.3": {"version": "20261220", "exec": "usagi-build-index", "pass_env": ["USAGI_INDEX_DIR", "USAGI_WORK_DIR", "USAGI_HEAP"]}
		}},
		"ohdsihades": {"categories": ["omop", "analytics"], "apps": {
			"ohdsihades 1.23.0": {"version": "20261220", "pass_env": ["OHDSI_SHINY_PORT", "OHDSI_SHINY_HOST", "EUNOMIA_DATA_FOLDER", "DATABASECONNECTOR_JAR_FOLDER"]},
			"ohdsi-shinyGUI-ohdsihades 1.23.0": {"version": "20261220", "exec": "ohdsi-shiny", "pass_env": ["DATABASECONNECTOR_JAR_FOLDER", "EUNOMIA_DATA_FOLDER", "OHDSI_SHINY_HOST", "OHDSI_SHINY_PORT"]}
		}},
		"rstudio": {"categories": ["omop", "ide"], "apps": {"rstudio 2026.11.1": {"version": "20261220"}}}
	}`
	for rel, body := range map[string]string{
		"domains.json": `{"schemaVersion": 1, "domains": {
			"neuroimaging": {"title": "Neuroimaging", "appJsonUrl": "neuroimaging/apps.json"}
		}}`,
		"neuroimaging/apps.json": neuroApps,
		"omop/apps.json":         omopApps,
	} {
		p := filepath.Join(domainsDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	domainsFile := filepath.Join(domainsDir, "domains.json")

	runOK := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		if code := run(args, &out, &errBuf); code != 0 {
			t.Fatalf("sciget %v exited %d: stderr=%q stdout=%q", args, code, errBuf.String(), out.String())
		}
		return out.String()
	}

	// 1. Add initial domains file (only neuroimaging), then add omop upstream and re-run catalog add + refresh.
	runOK("catalog", "add", "neurodesk", domainsFile)
	domainsWithOMOP := `{"schemaVersion": 1, "domains": {
		"neuroimaging": {"title": "Neuroimaging", "appJsonUrl": "neuroimaging/apps.json"},
		"omop": {
			"title": "OMOP",
			"appJsonUrl": "omop/apps.json",
			"passEnv": ["PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGSSLMODE", "PGPASSFILE", "WEBAPI_URL", "NEURODESK_WEBAPP_PORT", "PGPASSWORD", "LD_PRELOAD", "R_LIBS_USER"]
		}
	}}`
	if err := os.WriteFile(domainsFile, []byte(domainsWithOMOP), 0o644); err != nil {
		t.Fatal(err)
	}
	addOut := runOK("catalog", "add", "--append", "neurodesk", domainsFile)
	if !strings.Contains(addOut, `Catalog "neurodesk-neuroimaging" already exists with the same settings; nothing to do.`) ||
		!strings.Contains(addOut, `Catalog "neurodesk-omop" added at the bottom.`) {
		t.Fatalf("unexpected catalog add output: %q", addOut)
	}
	runOK("refresh")

	// 2. Cross-domain precedence: neurodesk-neuroimaging was added first, so it wins rstudio; --catalog selects omop.
	findRStudio := runOK("find", "rstudio")
	if !strings.Contains(findRStudio, "rstudio/2026.11.1\tneurodesk-neuroimaging\t") ||
		!strings.Contains(findRStudio, "rstudio/2026.11.1\tneurodesk-omop\tomop, ide\t\t(shadowed)") {
		t.Errorf("unexpected rstudio precedence:\n%s", findRStudio)
	}
	infoOMOPRStudio := runOK("info", "--catalog", "neurodesk-omop", "rstudio/2026.11.1")
	if !strings.Contains(infoOMOPRStudio, "Catalog:     neurodesk-omop\n") ||
		!strings.Contains(infoOMOPRStudio, "Build:       20261220") {
		t.Errorf("unexpected info --catalog neurodesk-omop rstudio:\n%s", infoOMOPRStudio)
	}

	// 3. find --json emits preserved hyphenated OMOP GUI launcher labels.
	findJSON := runOK("find", "--json", "--catalog", "neurodesk-omop")
	var items []jsonContainer
	if err := json.Unmarshal([]byte(findJSON), &items); err != nil {
		t.Fatalf("decoding find --json: %v", err)
	}
	launchersByTool := map[string][]string{}
	for _, item := range items {
		for _, l := range item.Launchers {
			launchersByTool[item.Tool] = append(launchersByTool[item.Tool], l.Label)
		}
	}
	if want := []string{"Rabbit-in-a-Hat", "whiteRabbit"}; !slices.Equal(launchersByTool["whiterabbit"], want) {
		t.Errorf("whiterabbit launchers = %q, want %q", launchersByTool["whiterabbit"], want)
	}
	if want := []string{"ohdsi-shiny"}; !slices.Equal(launchersByTool["ohdsihades"], want) {
		t.Errorf("ohdsihades launchers = %q, want %q", launchersByTool["ohdsihades"], want)
	}
	if want := []string{"usagi-build-index", "usagi"}; !slices.Equal(launchersByTool["usagi"], want) {
		t.Errorf("usagi launchers = %q, want %q", launchersByTool["usagi"], want)
	}

	// 4. sciget info displays filtered allowed catalog passEnv and notes skipped names.
	usagiInfo := runOK("info", "usagi/1.4.3")
	wantPassRow := "Pass env:    PGHOST, PGPORT, PGDATABASE, PGUSER, PGSSLMODE, PGPASSFILE, WEBAPI_URL, NEURODESK_WEBAPP_PORT, USAGI_HEAP, USAGI_INDEX_DIR, USAGI_WORK_DIR (skipped: PGPASSWORD, LD_PRELOAD, R_LIBS_USER)\n"
	if !strings.Contains(usagiInfo, wantPassRow) {
		t.Errorf("usagi info missing expected Pass env row:\n%s", usagiInfo)
	}

	// 5. Stage fake images and test exec & shell --container dry-run env forwarding and isolation.
	for _, rel := range []string{
		"fsl_6.0.3_20200905/fsl_6.0.3_20200905.simg",
		"usagi_1.4.3_20261220/usagi_1.4.3_20261220.simg",
	} {
		p := filepath.Join(store, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"DISPLAY", "XAUTHORITY", "TMP", "TMPDIR", "TEMP", "TEMPDIR",
		"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGSSLMODE", "PGPASSFILE", "WEBAPI_URL",
		"NEURODESK_WEBAPP_PORT", "USAGI_INDEX_DIR", "USAGI_WORK_DIR", "USAGI_HEAP",
		"PGPASSWORD", "LD_PRELOAD", "R_LIBS_USER"} {
		t.Setenv(k, "")
	}
	t.Setenv("DISPLAY", ":9")
	t.Setenv("PGHOST", "db.omop.internal")
	t.Setenv("PGPASSFILE", "/home/user/.pgpass")
	t.Setenv("USAGI_INDEX_DIR", "/shared/omop/usagi-index")
	t.Setenv("PGPASSWORD", "supersecret")
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("R_LIBS_USER", "/tmp/rlibs")

	usagiExec := runOK("exec", "--dry-run", "usagi/1.4.3", "usagi")
	for _, want := range []string{
		"--env DISPLAY=:9",
		"--env PGHOST=db.omop.internal",
		"--env PGPASSFILE=/home/user/.pgpass",
		"--env USAGI_INDEX_DIR=/shared/omop/usagi-index",
	} {
		if !strings.Contains(usagiExec, want) {
			t.Errorf("usagi exec dry-run missing %q:\n%s", want, usagiExec)
		}
	}
	for _, unwanted := range []string{"PGPASSWORD", "supersecret", "LD_PRELOAD", "R_LIBS_USER", "USAGI_HEAP", "WEBAPI_URL"} {
		if strings.Contains(usagiExec, unwanted) {
			t.Errorf("usagi exec dry-run unexpectedly contained %q:\n%s", unwanted, usagiExec)
		}
	}

	usagiShell := runOK("shell", "--container", "--dry-run", "usagi/1.4.3")
	if !strings.Contains(usagiShell, "--env USAGI_INDEX_DIR=/shared/omop/usagi-index") ||
		!strings.Contains(usagiShell, "--env PGHOST=db.omop.internal") ||
		strings.Contains(usagiShell, "PGPASSWORD") {
		t.Errorf("unexpected usagi shell dry-run:\n%s", usagiShell)
	}

	// Neuroimaging container must NOT receive OMOP variables.
	fslExec := runOK("exec", "--dry-run", "fsl/6.0.3", "bet")
	if !strings.Contains(fslExec, "--env DISPLAY=:9") {
		t.Errorf("fsl exec missing DISPLAY:\n%s", fslExec)
	}
	for _, leaked := range []string{"PGHOST", "PGPASSFILE", "USAGI_INDEX_DIR", "PGPASSWORD"} {
		if strings.Contains(fslExec, leaked) {
			t.Errorf("fsl exec leaked OMOP env var %q:\n%s", leaked, fslExec)
		}
	}

	// Comma-containing catalog variable is forwarded via APPTAINERENV_* instead of --env.
	t.Setenv("PGHOST", "db1.omop.internal,db2.omop.internal")
	commaExec := runOK("exec", "--dry-run", "usagi/1.4.3", "usagi")
	if !strings.HasPrefix(commaExec, "APPTAINERENV_PGHOST=db1.omop.internal,db2.omop.internal /bin/sh ") ||
		strings.Contains(commaExec, "--env PGHOST=") {
		t.Errorf("comma PGHOST dry-run = %q, want APPTAINERENV_PGHOST prefix without --env PGHOST", commaExec)
	}
	// Catalog-requested variable with shell metacharacters still fails closed, even with commas.
	for _, badHost := range []string{"$(id)", "db1,$(id)"} {
		t.Setenv("PGHOST", badHost)
		var badOut, badErr bytes.Buffer
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &badOut, &badErr); code != 1 ||
			!strings.Contains(badErr.String(), `cannot pass PGHOST to the container: its value contains "$"`) {
			t.Errorf("bad PGHOST %q: code=%d stderr=%q, want code 1 with PGHOST error", badHost, code, badErr.String())
		}
	}
	t.Setenv("PGHOST", "db.omop.internal")

	// Disabling use_catalog_args stops catalog passEnv forwarding and notes it in info.
	runOK("config", "set", "use_catalog_args", "false")
	usagiDisabled := runOK("exec", "--dry-run", "usagi/1.4.3", "usagi")
	if strings.Contains(usagiDisabled, "PGHOST") || strings.Contains(usagiDisabled, "USAGI_INDEX_DIR") {
		t.Errorf("use_catalog_args=false still forwarded catalog env:\n%s", usagiDisabled)
	}
	usagiDisabledInfo := runOK("info", "usagi/1.4.3")
	if !strings.Contains(usagiDisabledInfo, "(disabled by use_catalog_args; skipped: PGPASSWORD, LD_PRELOAD, R_LIBS_USER)") {
		t.Errorf("info did not note disabled use_catalog_args and skipped names:\n%s", usagiDisabledInfo)
	}
}

func TestPassEnvCommasAndURICredentials(t *testing.T) {
	base := t.TempDir()
	cache := filepath.Join(base, "cache")
	store := filepath.Join(base, "store")
	cfgPath := filepath.Join(base, "config.json")
	t.Setenv("SCIGET_CONFIG", cfgPath)
	setSystemDir(t, filepath.Join(base, "system"))

	// Create fake apptainer and singularity binaries so LookPath resolves each.
	binDir := filepath.Join(base, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeApptainer := filepath.Join(binDir, "apptainer")
	fakeSingularity := filepath.Join(binDir, "singularity")
	const fakeRuntimeScript = "#!/bin/sh\n" +
		`printf 'APP_PGHOST=%s\nSING_PGHOST=%s\nRESOLVED_PGHOST=%s\nAPP_PGPORT=%s\nAPP_PGOPTIONS=%s\nSING_PGOPTIONS=%s\nRESOLVED_PGOPTIONS=%s\nARGS=%s\n' "${APPTAINERENV_PGHOST-UNSET}" "${SINGULARITYENV_PGHOST-UNSET}" "${APPTAINERENV_PGHOST-${SINGULARITYENV_PGHOST-UNSET}}" "${APPTAINERENV_PGPORT-}" "${APPTAINERENV_PGOPTIONS-UNSET}" "${SINGULARITYENV_PGOPTIONS-UNSET}" "${APPTAINERENV_PGOPTIONS-${SINGULARITYENV_PGOPTIONS-UNSET}}" "$*"` + "\n"
	for _, bin := range []string{fakeApptainer, fakeSingularity} {
		if err := os.WriteFile(bin, []byte(fakeRuntimeScript), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cat := catalog{Name: "omop", URL: exampleURL("omop"), Use: true}
	listPath, err := catalogListPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCatalogList(listPath, []catalog{cat}, false); err != nil {
		t.Fatal(err)
	}
	catDir := cat.dir(cache)
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const catJSON = `{"schemaVersion": 1, "appJsonUrl": "apps.json", "passEnv": ["PGHOST", "PGPORT", "PGDATABASE", "WEBAPI_URL", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT"]}`
	const appsJSON = `{"usagi": {"apps": {"usagi 1.4.3": {"version": "20261220", "pass_env": ["PGOPTIONS"]}}}}`
	if err := os.WriteFile(filepath.Join(catDir, "catalog.json"), []byte(catJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catDir, "apps.json"), []byte(appsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	img := filepath.Join(store, "usagi_1.4.3_20261220", "usagi_1.4.3_20261220.simg")
	if err := os.MkdirAll(filepath.Dir(img), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(img, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	clearEnv := func(t *testing.T) {
		t.Helper()
		for _, k := range []string{
			"DISPLAY", "XAUTHORITY", "TMP", "TMPDIR", "TEMP", "TEMPDIR",
			"PGHOST", "PGPORT", "PGOPTIONS", "PGDATABASE",
			"WEBAPI_URL", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT",
			"PS1", "APPTAINERENV_PS1", "SINGULARITYENV_PS1",
			"APPTAINERENV_PGHOST", "SINGULARITYENV_PGHOST",
			"APPTAINERENV_PGPORT", "SINGULARITYENV_PGPORT",
			"APPTAINERENV_PGOPTIONS", "SINGULARITYENV_PGOPTIONS",
			"APPTAINERENV_OTHER", "SINGULARITYENV_OTHER",
		} {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}

	setConfig := func(t *testing.T, overrides map[string]string) {
		t.Helper()
		cfg := map[string]string{"cache_dir": cache, "container_dir": store}
		for k, v := range overrides {
			cfg[k] = v
		}
		if err := writeConfig(cfgPath, cfg); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("comma values use APPTAINERENV_ and non-comma values stay on --env", func(t *testing.T) {
		clearEnv(t)
		setConfig(t, map[string]string{"apptainer_path": fakeApptainer})
		t.Setenv("PGHOST", "db1,db2")
		t.Setenv("PGPORT", "5432,5433")
		t.Setenv("PGOPTIONS", "-c search_path=cdm,public")
		t.Setenv("PGDATABASE", "omop")
		t.Setenv("APPTAINERENV_PGHOST", "stale-app")
		t.Setenv("SINGULARITYENV_PGHOST", "stale-sing")
		t.Setenv("APPTAINERENV_OTHER", "keep-app")
		t.Setenv("SINGULARITYENV_OTHER", "keep-sing")

		// 1. Dry-run emits valid POSIX shell env overrides and unsets conflicting
		// inherited opposite-prefix variables so replaying matches direct exec.
		var out, errBuf bytes.Buffer
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("dry-run stderr = %q, want empty", errBuf.String())
		}
		wantPrefix := "env -u SINGULARITYENV_PGHOST APPTAINERENV_PGHOST=db1,db2 APPTAINERENV_PGPORT=5432,5433 APPTAINERENV_PGOPTIONS='-c search_path=cdm,public' " + fakeApptainer + " "
		if !strings.HasPrefix(out.String(), wantPrefix) {
			t.Errorf("dry-run stdout = %q\nwant prefix %q", out.String(), wantPrefix)
		}
		if !strings.Contains(out.String(), "--env PGDATABASE=omop") {
			t.Errorf("dry-run missing --env PGDATABASE=omop:\n%s", out.String())
		}
		for _, bad := range []string{"--env PGHOST=", "--env PGPORT=", "--env PGOPTIONS=", "'APPTAINERENV_PGOPTIONS="} {
			if strings.Contains(out.String(), bad) {
				t.Errorf("dry-run unexpectedly contained %q:\n%s", bad, out.String())
			}
		}
		// Pasting the dry-run line into POSIX sh runs the binary with exact env values
		// and clears conflicting SINGULARITYENV_PGHOST from the inherited environment.
		if shOut, err := exec.Command("/bin/sh", "-c", strings.TrimSpace(out.String())).Output(); err != nil {
			t.Fatalf("executing dry-run line in POSIX sh failed: %v", err)
		} else {
			for _, want := range []string{
				"APP_PGHOST=db1,db2\n",
				"SING_PGHOST=UNSET\n",
				"RESOLVED_PGHOST=db1,db2\n",
				"APP_PGPORT=5432,5433\n",
				"APP_PGOPTIONS=-c search_path=cdm,public\n",
				"--env PGDATABASE=omop",
			} {
				if !strings.Contains(string(shOut), want) {
					t.Errorf("POSIX sh dry-run output missing %q:\n%s", want, shOut)
				}
			}
		}

		// 2. Actual runApptainer receives updated child env with conflicting entries stripped.
		var gotArgs, gotEnv []string
		runApptainer = func(path string, args, env []string) error {
			gotArgs, gotEnv = args, env
			return nil
		}
		defer func() { runApptainer = execApptainer }()

		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("exec exited %d: stderr=%q", code, errBuf.String())
		}
		if !slices.Contains(gotArgs, "PGDATABASE=omop") {
			t.Errorf("exec args missing PGDATABASE=omop: %q", gotArgs)
		}
		for _, kv := range []string{
			"APPTAINERENV_PGHOST=db1,db2",
			"APPTAINERENV_PGPORT=5432,5433",
			"APPTAINERENV_PGOPTIONS=-c search_path=cdm,public",
			"APPTAINERENV_OTHER=keep-app",
			"SINGULARITYENV_OTHER=keep-sing",
		} {
			if !slices.Contains(gotEnv, kv) {
				t.Errorf("exec env missing %q", kv)
			}
		}
		for _, kv := range gotEnv {
			if kv == "APPTAINERENV_PGHOST=stale-app" || strings.HasPrefix(kv, "SINGULARITYENV_PGHOST=") {
				t.Errorf("exec env retained conflicting entry %q", kv)
			}
		}
	})

	t.Run("singularity runtime uses SINGULARITYENV_ and strips APPTAINERENV_", func(t *testing.T) {
		clearEnv(t)
		setConfig(t, map[string]string{"apptainer_path": fakeSingularity, "apptainer_pass_env": `["PGHOST","PGOPTIONS"]`})
		t.Setenv("PGHOST", "db1,db2")
		t.Setenv("PGOPTIONS", "-c search_path=cdm,public")
		t.Setenv("APPTAINERENV_PGHOST", "stale")
		t.Setenv("APPTAINERENV_PGOPTIONS", "stale-app")
		t.Setenv("SINGULARITYENV_PGOPTIONS", "stale-sing")

		var out, errBuf bytes.Buffer
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		wantPrefix := "env -u APPTAINERENV_PGHOST -u APPTAINERENV_PGOPTIONS SINGULARITYENV_PGHOST=db1,db2 SINGULARITYENV_PGOPTIONS='-c search_path=cdm,public' " + fakeSingularity + " "
		if !strings.HasPrefix(out.String(), wantPrefix) {
			t.Errorf("singularity dry-run = %q\nwant prefix %q", out.String(), wantPrefix)
		}
		// Replaying the dry-run command in the same shell (where APPTAINERENV_PGHOST=stale
		// is still set) unsets APPTAINERENV_* so a singularity->apptainer symlink resolves
		// db1,db2 instead of stale.
		if shOut, err := exec.Command("/bin/sh", "-c", strings.TrimSpace(out.String())).Output(); err != nil {
			t.Fatalf("executing singularity dry-run line in POSIX sh failed: %v", err)
		} else {
			for _, want := range []string{
				"APP_PGHOST=UNSET\n",
				"SING_PGHOST=db1,db2\n",
				"RESOLVED_PGHOST=db1,db2\n",
				"APP_PGOPTIONS=UNSET\n",
				"SING_PGOPTIONS=-c search_path=cdm,public\n",
				"RESOLVED_PGOPTIONS=-c search_path=cdm,public\n",
			} {
				if !strings.Contains(string(shOut), want) {
					t.Errorf("POSIX sh singularity dry-run output missing %q:\n%s", want, shOut)
				}
			}
		}

		var gotEnv []string
		runApptainer = func(path string, args, env []string) error {
			gotEnv = env
			return nil
		}
		defer func() { runApptainer = execApptainer }()

		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("exec exited %d: stderr=%q", code, errBuf.String())
		}
		if !slices.Contains(gotEnv, "SINGULARITYENV_PGHOST=db1,db2") ||
			!slices.Contains(gotEnv, "SINGULARITYENV_PGOPTIONS=-c search_path=cdm,public") {
			t.Errorf("singularity exec env missing expected SINGULARITYENV_ entries")
		}
		for _, kv := range gotEnv {
			if strings.HasPrefix(kv, "APPTAINERENV_PGHOST=") ||
				strings.HasPrefix(kv, "APPTAINERENV_PGOPTIONS=") ||
				kv == "SINGULARITYENV_PGOPTIONS=stale-sing" {
				t.Errorf("singularity exec env retained conflicting entry %q", kv)
			}
		}
	})

	t.Run("missing {env} placeholder suppresses APPTAINERENV_", func(t *testing.T) {
		clearEnv(t)
		setConfig(t, map[string]string{
			"apptainer_path":      fakeApptainer,
			"apptainer_exec_args": `["--cleanenv"]`,
		})
		t.Setenv("PGHOST", "db1,db2")

		var out, errBuf bytes.Buffer
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if strings.Contains(out.String(), "PGHOST") {
			t.Errorf("dry-run without {env} leaked PGHOST: %q", out.String())
		}

		var gotEnv []string
		runApptainer = func(path string, args, env []string) error {
			gotEnv = env
			return nil
		}
		defer func() { runApptainer = execApptainer }()

		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("exec exited %d: stderr=%q", code, errBuf.String())
		}
		for _, kv := range gotEnv {
			if strings.HasPrefix(kv, "APPTAINERENV_PGHOST=") {
				t.Errorf("exec without {env} injected %q", kv)
			}
		}
	})

	t.Run("shell PS1 with comma in apptainer_pass_env suppresses default prompt", func(t *testing.T) {
		clearEnv(t)
		setConfig(t, map[string]string{
			"apptainer_path":     fakeApptainer,
			"apptainer_pass_env": `["PS1"]`,
		})
		t.Setenv("PS1", "[a,b]> ")

		var gotArgs, gotEnv []string
		runApptainer = func(path string, args, env []string) error {
			gotArgs, gotEnv = args, env
			return nil
		}
		defer func() { runApptainer = execApptainer }()

		var out, errBuf bytes.Buffer
		if code := run([]string{"shell", "--container", "usagi/1.4.3"}, &out, &errBuf); code != 0 {
			t.Fatalf("shell exited %d: stderr=%q", code, errBuf.String())
		}
		if !slices.Contains(gotEnv, "APPTAINERENV_PS1=[a,b]> ") {
			t.Errorf("shell env missing APPTAINERENV_PS1=[a,b]> ")
		}
		for _, a := range gotArgs {
			if strings.HasPrefix(a, "PS1=") {
				t.Errorf("shell args unexpectedly set default PS1: %q", gotArgs)
			}
		}
	})

	t.Run("catalog URI credentials skipped silently while safe values and explicit config pass", func(t *testing.T) {
		clearEnv(t)
		setConfig(t, map[string]string{"apptainer_path": fakeApptainer})
		t.Setenv("WEBAPI_URL", "https://user:s3cr3t@example.org/api")
		t.Setenv("CUSTOM_ENDPOINT", "postgres://u:superpw@h/db")
		t.Setenv("REDIS_ENDPOINT", "--dsn=redis://:redispw@h:6379/0")
		t.Setenv("PGOPTIONS", "-c search_path=cdm,public")

		var out, errBuf bytes.Buffer
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("dry-run stderr = %q, want empty", errBuf.String())
		}
		for _, leaked := range []string{"s3cr3t", "superpw", "redispw", "WEBAPI_URL", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT"} {
			if strings.Contains(out.String(), leaked) || strings.Contains(errBuf.String(), leaked) {
				t.Errorf("dry-run leaked %q: stdout=%q stderr=%q", leaked, out.String(), errBuf.String())
			}
		}
		if !strings.Contains(out.String(), "APPTAINERENV_PGOPTIONS='-c search_path=cdm,public'") {
			t.Errorf("dry-run dropped safe PGOPTIONS: %q", out.String())
		}

		// JDBC password parameters on catalog-sourced vars are also skipped silently.
		t.Setenv("CUSTOM_ENDPOINT", "jdbc:postgresql://h/db?user=u&password=jdbcpw")
		t.Setenv("REDIS_ENDPOINT", "jdbc:sqlserver://h:1433;user=sa;password=mssqlpw")
		t.Setenv("WEBAPI_URL", "https://example.org/reset?password_policy=strict")
		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("JDBC dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("JDBC dry-run stderr = %q, want empty", errBuf.String())
		}
		for _, leaked := range []string{"jdbcpw", "mssqlpw", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT"} {
			if strings.Contains(out.String(), leaked) {
				t.Errorf("JDBC dry-run leaked %q: stdout=%q", leaked, out.String())
			}
		}
		if !strings.Contains(out.String(), "--env 'WEBAPI_URL=https://example.org/reset?password_policy=strict'") {
			t.Errorf("safe password_policy URL missing from dry-run: %q", out.String())
		}

		// Omitted-host libpq URI, percent-encoded query param, semicolon password,
		// and libpq conninfo password on catalog-sourced vars are also skipped silently.
		t.Setenv("PGDATABASE", "postgresql://alice:de,mo@/omop")
		t.Setenv("CUSTOM_ENDPOINT", "postgresql://db/omop?pass%77ord=encpw")
		t.Setenv("REDIS_ENDPOINT", "postgresql://db/omop?password=;semipw")
		t.Setenv("WEBAPI_URL", "host=db.internal password=';conninfopw'")
		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("libpq credential dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("libpq credential dry-run stderr = %q, want empty", errBuf.String())
		}
		for _, leaked := range []string{"de,mo", "encpw", "semipw", "conninfopw", "PGDATABASE", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT", "WEBAPI_URL"} {
			if strings.Contains(out.String(), leaked) {
				t.Errorf("libpq credential dry-run leaked %q: stdout=%q", leaked, out.String())
			}
		}

		// SQL Server braced JDBC values with spaces and PostgreSQL '#' URIs
		// are filtered, while a braced non-password JDBC value stays allowed.
		t.Setenv("PGDATABASE", "postgresql://alice:de#mo@/omop")
		t.Setenv("CUSTOM_ENDPOINT", "postgresql://db/omop?application_name=a#b&password=hashpw")
		t.Setenv("REDIS_ENDPOINT", "jdbc:sqlserver://h;applicationName={My App};user=sa;password=bracepw")
		t.Setenv("WEBAPI_URL", "jdbc:sqlserver://h;applicationName={foo;password=example};user=sa")
		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("braced JDBC/libpq hash dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("braced JDBC/libpq hash dry-run stderr = %q, want empty", errBuf.String())
		}
		for _, leaked := range []string{"de#mo", "hashpw", "bracepw", "PGDATABASE", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT"} {
			if strings.Contains(out.String(), leaked) {
				t.Errorf("braced JDBC/libpq hash dry-run leaked %q: stdout=%q", leaked, out.String())
			}
		}
		if !strings.Contains(out.String(), "--env 'WEBAPI_URL=jdbc:sqlserver://h;applicationName={foo;password=example};user=sa'") {
			t.Errorf("safe braced JDBC URL missing from dry-run: %q", out.String())
		}

		// Non-SQL-Server JDBC URLs with ';' before '?' or literal '{}' braces
		// are filtered, while safe semicolon/query combinations remain allowed.
		t.Setenv("PGDATABASE", "jdbc:postgresql://host/omop;archive?user=alice&password=pathsemipw")
		t.Setenv("CUSTOM_ENDPOINT", "jdbc:h2:mem:test;PASSWORD={}")
		t.Setenv("REDIS_ENDPOINT", "jdbc:h2:mem:test;USER={sa;PASSWORD=h2bracepw}")
		t.Setenv("WEBAPI_URL", "jdbc:postgresql://host/omop;archive?user=alice")
		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("non-sqlserver JDBC dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("non-sqlserver JDBC dry-run stderr = %q, want empty", errBuf.String())
		}
		for _, leaked := range []string{"pathsemipw", "h2bracepw", "PGDATABASE", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT"} {
			if strings.Contains(out.String(), leaked) {
				t.Errorf("non-sqlserver JDBC dry-run leaked %q: stdout=%q", leaked, out.String())
			}
		}
		if !strings.Contains(out.String(), "--env 'WEBAPI_URL=jdbc:postgresql://host/omop;archive?user=alice'") {
			t.Errorf("safe semicolon-path JDBC URL missing from dry-run: %q", out.String())
		}

		// H2 PASSWORD=?demo and '?' before ';' JDBC credentials (including comma
		// values that would otherwise use APPTAINERENV_*) are filtered, while safe
		// H2 properties with '?' before ';' remain allowed.
		t.Setenv("PGDATABASE", "jdbc:h2:mem:test;PASSWORD=?h2qpw")
		t.Setenv("CUSTOM_ENDPOINT", "jdbc:h2:mem:test;USER=sa;CIPHER=AES")
		t.Setenv("REDIS_ENDPOINT", "")
		t.Setenv("WEBAPI_URL", "")
		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("H2 JDBC dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("H2 JDBC dry-run stderr = %q, want empty", errBuf.String())
		}
		for _, leaked := range []string{"h2qpw", "PGDATABASE"} {
			if strings.Contains(out.String(), leaked) {
				t.Errorf("H2 JDBC dry-run leaked %q: stdout=%q", leaked, out.String())
			}
		}
		if !strings.Contains(out.String(), "--env 'CUSTOM_ENDPOINT=jdbc:h2:mem:test;USER=sa;CIPHER=AES'") {
			t.Errorf("safe H2 JDBC URL missing from dry-run: %q", out.String())
		}

		// '?' before ';' in H2 and SQL Server JDBC URLs, plus percent-encoded
		// query params after ';', are filtered across both --env and APPTAINERENV_*.
		t.Setenv("PGDATABASE", "jdbc:h2:mem:test?archive;USER=sa;PASSWORD=h2semipw")
		t.Setenv("CUSTOM_ENDPOINT", "jdbc:h2:mem:test?archive;USER=sa;PASSWORD=de,mo")
		t.Setenv("REDIS_ENDPOINT", "jdbc:sqlserver://h?archive;user=sa;password=mssqlqsemi")
		t.Setenv("WEBAPI_URL", "jdbc:h2:mem:test?archive;USER=sa;CIPHER=AES")
		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("JDBC query-before-semi dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("JDBC query-before-semi dry-run stderr = %q, want empty", errBuf.String())
		}
		for _, leaked := range []string{"h2semipw", "de,mo", "mssqlqsemi", "PGDATABASE", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT"} {
			if strings.Contains(out.String(), leaked) {
				t.Errorf("JDBC query-before-semi dry-run leaked %q: stdout=%q", leaked, out.String())
			}
		}
		if !strings.Contains(out.String(), "--env 'WEBAPI_URL=jdbc:h2:mem:test?archive;USER=sa;CIPHER=AES'") {
			t.Errorf("safe H2 query-before-semi JDBC URL missing from dry-run: %q", out.String())
		}

		// Percent-encoded password query param after ';' is also filtered.
		t.Setenv("PGDATABASE", "jdbc:postgresql://host/omop;archive?user=alice&pass%77ord=encsemipw")
		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("JDBC semi-before-encoded-query dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("JDBC semi-before-encoded-query dry-run stderr = %q, want empty", errBuf.String())
		}
		for _, leaked := range []string{"encsemipw", "PGDATABASE"} {
			if strings.Contains(out.String(), leaked) {
				t.Errorf("JDBC semi-before-encoded-query dry-run leaked %q: stdout=%q", leaked, out.String())
			}
		}

		// Actual runApptainer also does not receive comma-containing H2
		// query-before-semi credentials via APPTAINERENV_*.
		var gotH2Args, gotH2Env []string
		func() {
			orig := runApptainer
			defer func() { runApptainer = orig }()
			runApptainer = func(path string, args, env []string) error {
				gotH2Args, gotH2Env = args, env
				return nil
			}
			out.Reset()
			errBuf.Reset()
			if code := run([]string{"exec", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
				t.Fatalf("JDBC query-before-semi exec exited %d: stderr=%q", code, errBuf.String())
			}
		}()
		for _, a := range gotH2Args {
			for _, leaked := range []string{"encsemipw", "de,mo", "mssqlqsemi", "PGDATABASE", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT"} {
				if strings.Contains(a, leaked) {
					t.Errorf("JDBC query-before-semi exec args leaked %q in %q", leaked, a)
				}
			}
		}
		if !slices.Contains(gotH2Args, "WEBAPI_URL=jdbc:h2:mem:test?archive;USER=sa;CIPHER=AES") {
			t.Errorf("JDBC query-before-semi exec args missing safe WEBAPI_URL: %q", gotH2Args)
		}
		for _, kv := range gotH2Env {
			if strings.HasPrefix(kv, "APPTAINERENV_") || strings.HasPrefix(kv, "SINGULARITYENV_") {
				for _, leaked := range []string{"encsemipw", "de,mo", "mssqlqsemi", "PGDATABASE=", "CUSTOM_ENDPOINT=", "REDIS_ENDPOINT="} {
					if strings.Contains(kv, leaked) {
						t.Errorf("JDBC query-before-semi exec env leaked credential %q", kv)
					}
				}
			}
		}
		t.Setenv("PGDATABASE", "")

		// H2 AUTHZPWD credentials (including comma values) are filtered across
		// --dry-run and both Apptainer and Singularity runApptainer paths, while
		// empty AUTHZPWD= and PgJDBC '?' query values containing ';password='
		// remain allowed.
		t.Setenv("PGDATABASE", "jdbc:h2:mem:test?archive;USER=sa;AUTHREALM=ldap;AUTHZPWD=demo")
		t.Setenv("CUSTOM_ENDPOINT", "jdbc:h2:mem:test?archive;USER=sa;AUTHREALM=ldap;AUTHZPWD=de,mo")
		t.Setenv("REDIS_ENDPOINT", "jdbc:h2:mem:test;USER=sa;AUTHREALM=ldap;AUTHZPWD=")
		t.Setenv("WEBAPI_URL", "jdbc:postgresql://host/db?application_name=a;password=example")
		for _, runtimeCase := range []struct {
			name string
			path string
		}{
			{name: "apptainer", path: fakeApptainer},
			{name: "singularity", path: fakeSingularity},
		} {
			setConfig(t, map[string]string{"apptainer_path": runtimeCase.path})
			out.Reset()
			errBuf.Reset()
			if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
				t.Fatalf("%s AUTHZPWD/PgJDBC dry-run exited %d: stderr=%q", runtimeCase.name, code, errBuf.String())
			}
			if errBuf.Len() != 0 {
				t.Errorf("%s AUTHZPWD/PgJDBC dry-run stderr = %q, want empty", runtimeCase.name, errBuf.String())
			}
			for _, leaked := range []string{"AUTHZPWD=demo", "de,mo", "PGDATABASE", "CUSTOM_ENDPOINT"} {
				if strings.Contains(out.String(), leaked) {
					t.Errorf("%s AUTHZPWD/PgJDBC dry-run leaked %q: stdout=%q", runtimeCase.name, leaked, out.String())
				}
			}
			if !strings.Contains(out.String(), "--env 'REDIS_ENDPOINT=jdbc:h2:mem:test;USER=sa;AUTHREALM=ldap;AUTHZPWD='") {
				t.Errorf("%s dry-run dropped safe empty AUTHZPWD URL: %q", runtimeCase.name, out.String())
			}
			if !strings.Contains(out.String(), "--env 'WEBAPI_URL=jdbc:postgresql://host/db?application_name=a;password=example'") {
				t.Errorf("%s dry-run dropped safe PgJDBC query value containing ';password=': %q", runtimeCase.name, out.String())
			}

			var gotAuthzArgs, gotAuthzEnv []string
			func() {
				orig := runApptainer
				defer func() { runApptainer = orig }()
				runApptainer = func(path string, args, env []string) error {
					gotAuthzArgs, gotAuthzEnv = args, env
					return nil
				}
				out.Reset()
				errBuf.Reset()
				if code := run([]string{"exec", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
					t.Fatalf("%s AUTHZPWD/PgJDBC exec exited %d: stderr=%q", runtimeCase.name, code, errBuf.String())
				}
			}()
			for _, a := range gotAuthzArgs {
				for _, leaked := range []string{"AUTHZPWD=demo", "de,mo", "PGDATABASE", "CUSTOM_ENDPOINT"} {
					if strings.Contains(a, leaked) {
						t.Errorf("%s AUTHZPWD/PgJDBC exec args leaked %q in %q", runtimeCase.name, leaked, a)
					}
				}
			}
			if !slices.Contains(gotAuthzArgs, "REDIS_ENDPOINT=jdbc:h2:mem:test;USER=sa;AUTHREALM=ldap;AUTHZPWD=") {
				t.Errorf("%s AUTHZPWD/PgJDBC exec args missing safe REDIS_ENDPOINT: %q", runtimeCase.name, gotAuthzArgs)
			}
			if !slices.Contains(gotAuthzArgs, "WEBAPI_URL=jdbc:postgresql://host/db?application_name=a;password=example") {
				t.Errorf("%s AUTHZPWD/PgJDBC exec args missing safe WEBAPI_URL: %q", runtimeCase.name, gotAuthzArgs)
			}
			for _, kv := range gotAuthzEnv {
				if strings.HasPrefix(kv, "APPTAINERENV_") || strings.HasPrefix(kv, "SINGULARITYENV_") {
					for _, leaked := range []string{"AUTHZPWD=demo", "de,mo", "PGDATABASE=", "CUSTOM_ENDPOINT="} {
						if strings.Contains(kv, leaked) {
							t.Errorf("%s AUTHZPWD/PgJDBC exec env leaked credential %q", runtimeCase.name, kv)
						}
					}
				}
			}
		}
		setConfig(t, map[string]string{"apptainer_path": fakeApptainer})
		t.Setenv("PGDATABASE", "")

		// Safe URL without credentials IS forwarded.
		t.Setenv("CUSTOM_ENDPOINT", "postgres://u:superpw@h/db")
		t.Setenv("REDIS_ENDPOINT", "--dsn=redis://:redispw@h:6379/0")
		t.Setenv("WEBAPI_URL", "https://example.org:8443/path")
		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("safe URL dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "--env WEBAPI_URL=https://example.org:8443/path") {
			t.Errorf("safe WEBAPI_URL missing from dry-run: %q", out.String())
		}

		// Actual runApptainer also does not receive skipped URI credentials.
		var gotArgs, gotEnv []string
		runApptainer = func(path string, args, env []string) error {
			gotArgs, gotEnv = args, env
			return nil
		}
		defer func() { runApptainer = execApptainer }()

		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("exec exited %d: stderr=%q", code, errBuf.String())
		}
		for _, a := range gotArgs {
			for _, leaked := range []string{"superpw", "redispw", "CUSTOM_ENDPOINT", "REDIS_ENDPOINT"} {
				if strings.Contains(a, leaked) {
					t.Errorf("exec args leaked %q in %q", leaked, a)
				}
			}
		}
		for _, kv := range gotEnv {
			if strings.HasPrefix(kv, "APPTAINERENV_CUSTOM_ENDPOINT=") || strings.HasPrefix(kv, "APPTAINERENV_REDIS_ENDPOINT=") {
				t.Errorf("exec env injected skipped URI credential %q", kv)
			}
		}

		// Explicit apptainer_pass_env opts out of the catalog-only URI credential skip.
		setConfig(t, map[string]string{
			"apptainer_path":     fakeApptainer,
			"apptainer_pass_env": `["CUSTOM_ENDPOINT"]`,
		})
		out.Reset()
		errBuf.Reset()
		if code := run([]string{"exec", "--dry-run", "usagi/1.4.3", "usagi"}, &out, &errBuf); code != 0 {
			t.Fatalf("explicit dry-run exited %d: stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "--env CUSTOM_ENDPOINT=postgres://u:superpw@h/db") {
			t.Errorf("explicit apptainer_pass_env did not forward CUSTOM_ENDPOINT: %q", out.String())
		}
	})
}
