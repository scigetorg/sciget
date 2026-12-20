package main

import (
	"cmp"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseModuleCatalog(t *testing.T) {
	for _, tt := range []struct {
		name    string
		json    string
		want    []string // "name [modules] description" per entry
		wantErr string
	}{
		{name: "entries, sorted", json: `[
			{"name": "gromacs", "version": "2025.2", "modules": ["EESSI/2025.06", "GROMACS/2025.2-foss-2025a"]},
			{"name": "fsl", "version": "6.0.7", "description": "FSL", "categories": ["imaging"], "modules": ["EESSI/2025.06", "FSL/6.0.7"]}]`,
			want: []string{"fsl/6.0.7 [EESSI/2025.06 FSL/6.0.7] FSL", "gromacs/2025.2 [EESSI/2025.06 GROMACS/2025.2-foss-2025a]"}},
		{name: "an empty list", json: `[]`, wantErr: "must be a JSON array of entries"},
		{name: "null", json: `null`, wantErr: "must be a JSON array of entries"},
		{name: "an object", json: `{}`, wantErr: "cannot unmarshal object"},
		{name: "duplicate", json: `[{"name": "a", "version": "1", "modules": ["A/1"]}, {"name": "a", "version": "1", "modules": ["A/1"]}]`,
			wantErr: "catalog lists a/1 twice"},
		{name: "no modules", json: `[{"name": "a", "version": "1"}]`, wantErr: `module entry "a/1" lists no modules`},
		{name: "a module that is an option", json: `[{"name": "a", "version": "1", "modules": ["-x"]}]`,
			wantErr: `invalid module name "-x"`},
		{name: "a module that is a path", json: `[{"name": "a", "version": "1", "modules": ["/tmp/x.lua"]}]`,
			wantErr: `invalid module name "/tmp/x.lua"`},
		{name: "an empty module part", json: `[{"name": "a", "version": "1", "modules": ["A//1"]}]`,
			wantErr: `invalid module name "A//1"`},
		{name: "a name with a slash", json: `[{"name": "a/b", "version": "1", "modules": ["A/1"]}]`,
			wantErr: `needs a name and a version without "/", ":" or ".."`},
		{name: "a version with a colon", json: `[{"name": "a", "version": "1:bin", "modules": ["A/1"]}]`,
			wantErr: `needs a name and a version without "/", ":" or ".."`},
		{name: "no version", json: `[{"name": "a", "modules": ["A/1"]}]`, wantErr: `needs a name and a version`},
		{name: "a description of several lines becomes one", json: `[{"name": "a", "version": "1", "description": "Line one.\n  Line\ttwo.", "modules": ["A/1"]}]`,
			want: []string{"a/1 [A/1] Line one. Line two."}},
		{name: "unknown pass_env field on module entry is ignored", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "pass_env": ["PGHOST"]}]`,
			want: []string{"a/1 [A/1]"}},
		{name: "a GPU build", json: `[{"name": "a", "version": "1-cuda", "gpu": "cuda", "modules": ["A/1-CUDA-12"]}]`,
			want: []string{"a/1-cuda [A/1-CUDA-12] gpu=cuda"}},
		{name: "an escaped cuda", json: `[{"name": "a", "version": "1", "gpu": "c\u0075da", "modules": ["A/1"]}]`,
			want: []string{"a/1 [A/1] gpu=cuda"}},
		{name: "gpu rocm", json: `[{"name": "a", "version": "1", "gpu": "rocm", "modules": ["A/1"]}]`,
			wantErr: `module entry "a/1" has a gpu other than "cuda"`},
		{name: "gpu empty", json: `[{"name": "a", "version": "1", "gpu": "", "modules": ["A/1"]}]`, wantErr: "has a gpu other than"},
		{name: "gpu null", json: `[{"name": "a", "version": "1", "gpu": null, "modules": ["A/1"]}]`, wantErr: "has a gpu other than"},
		{name: "gpu true", json: `[{"name": "a", "version": "1", "gpu": true, "modules": ["A/1"]}]`, wantErr: "has a gpu other than"},
		{name: "a control character", json: `[{"name": "a", "version": "1", "description": "\u001b[2J", "modules": ["A/1"]}]`,
			wantErr: "has a control character"},
		{name: "launchers in catalog order, spaces in exec collapsed", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "Octave", "exec": " octave   --gui "}, {"label": "An Editor", "exec": "ed", "icon": "x"}]}]`,
			want: []string{"a/1 [A/1] gui=Octave:octave --gui,An Editor:ed"}},
		{name: "launchers null", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": null}]`,
			wantErr: `module entry "a/1": launchers must be a non-empty array`},
		{name: "launchers empty", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": []}]`,
			wantErr: "launchers must be a non-empty array"},
		{name: "launchers an object", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": {"label": "A", "exec": "a"}}]`,
			wantErr: "launchers must be a non-empty array"},
		{name: "a null launcher", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [null]}]`,
			wantErr: `launcher label "" is empty`},
		{name: "a blank label", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": " ", "exec": "a"}]}]`,
			wantErr: "is empty, has spaces at an end"},
		{name: "a label with a space at an end", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A ", "exec": "a"}]}]`,
			wantErr: "is empty, has spaces at an end"},
		{name: "a label with a format character", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A\u200e", "exec": "a"}]}]`,
			wantErr: "has a control character"},
		{name: "a repeated label", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A", "exec": "a"}, {"label": "A", "exec": "b"}]}]`,
			wantErr: `launcher "A" is listed twice`},
		{name: "no exec", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A"}]}]`,
			wantErr: `launcher "A" needs an exec that starts with a program name`},
		{name: "an exec that is a path", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A", "exec": "/tmp/x"}]}]`,
			wantErr: "not a path or an option"},
		{name: "an exec that is an option", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A", "exec": "-x"}]}]`,
			wantErr: "not a path or an option"},
		{name: "an exec of a dot", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A", "exec": "."}]}]`,
			wantErr: "not a path or an option"},
		{name: "an exec with a newline", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A", "exec": "a\n--gui"}]}]`,
			wantErr: `launcher "A" has a control character in its exec`},
		{name: "an exec of dots", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A", "exec": ".."}]}]`,
			wantErr: "not a path or an option"},
		{name: "an exec with a shell character", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A", "exec": "sh -c $(id)"}]}]`,
			wantErr: `launcher "A" has an exec argument longer than 128 characters or with a character outside`},
		{name: "an exec argument with a path", json: `[{"name": "a", "version": "1", "modules": ["A/1"], "launchers": [{"label": "A", "exec": "a --file=/data/x.txt"}]}]`,
			want: []string{"a/1 [A/1] gui=A:a --file=/data/x.txt"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cs, err := parseModuleCatalog([]byte(tt.json))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, c := range cs {
				line := strings.TrimSpace(c.name() + " [" + strings.Join(c.modules, " ") + "] " + c.description)
				if c.gpu != "" {
					line += " gpu=" + c.gpu
				}
				var guis []string
				for _, e := range c.entries {
					guis = append(guis, e.label+":"+e.exec)
				}
				if c.graphical != (len(guis) > 0) {
					t.Errorf("%s: graphical = %v with %d launchers", c.name(), c.graphical, len(guis))
				}
				if len(guis) > 0 {
					line += " gui=" + strings.Join(guis, ",")
				}
				got = append(got, line)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("entries = %q, want %q", got, tt.want)
			}
		})
	}
}

// fakeInit is an init script defining a module command that logs to $LOG.
// It also writes to stdout, which sciget must send to stderr.
// FAIL_PURGE, FAIL_LOAD (a module) and NOT_LOADED (a module) make it fail.
// As in Lmod after a purge, a load checks every name before loading any, and
// only a loaded EESSI module makes the others visible.
const fakeInit = `echo "init sees $# arguments" >> "$LOG"
echo "init banner on stdout"
module() {
	case $1 in
	--force) echo "purge" >> "$LOG"; echo "purge on stdout"; [ -z "$FAIL_PURGE" ] ;;
	load) shift
		for m in "$@"; do
			case $m:$LOADED in EESSI/*|*:EESSI/*) ;; *) return 1 ;; esac
			[ "$m" = "$FAIL_LOAD" ] && return 1
		done
		for m in "$@"; do
			LOADED="$LOADED:$m"
		done
		export LOADED
		echo "load $* exact=$LMOD_EXACT_MATCH" >> "$LOG" ;;
	is-loaded) [ "$2" != "$NOT_LOADED" ] && case "$LOADED:" in *":$2:"*) true ;; *) false ;; esac ;;
	esac
}
`

func TestRunModule(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	for _, tt := range []struct {
		name      string
		init      string // the init script; none when empty
		tool      string // the entry\'s name; gromacs when empty
		outside   bool   // the init is not under lmod_init_roots
		initDir   bool   // init names a folder
		env       []string
		bashEnv   bool // BASH_ENV names a script that writes to the log
		command   []string
		stdin     string // fed to the shell when there is no command
		dryRun    bool
		wantOut   string // the command's output, or what --dry-run prints after the script
		wantHas   string // in the output, for a shell, which also prints prompts
		wantLacks string
		wantLog   string
		wantErr   string // in the error or the output
		wantLeft  bool   // runModule returns before bash runs
	}{
		{name: "runs the command with the modules loaded, matched exactly for the load only", init: fakeInit,
			command: []string{"sh", "-c", `printf '%s|%s|%s|%s' "$LOADED" "$1" "$2" "$LMOD_EXACT_MATCH"`, "x", "a b", ""},
			wantOut: ":EESSI/2025.06:GROMACS/2025.2|a b||",
			wantLog: "init sees 0 arguments\npurge\nload EESSI/2025.06 exact=yes\nload GROMACS/2025.2 exact=yes\n"},
		{name: "a command that is a dash is a command", init: fakeInit, command: []string{"-a"}, wantErr: "exec: -a: not found"},
		{name: "BASH_ENV is not run", init: fakeInit, bashEnv: true,
			command: []string{"true"}, wantLog: "init sees 0 arguments\npurge\nload EESSI/2025.06 exact=yes\nload GROMACS/2025.2 exact=yes\n"},
		{name: "init that sets the script's plain variable names", init: fakeInit + "init=x label=x n=0 cmd=(false) modules=(X/1) m=x\n",
			command: []string{"sh", "-c", `printf '%s' "$LOADED"`}, wantOut: ":EESSI/2025.06:GROMACS/2025.2"},
		{name: "a shell has module and names the entry", init: fakeInit,
			stdin: "module is-loaded GROMACS/2025.2 && echo \"ok $SCIGET_ENTRY\"\n", wantHas: "ok gromacs/2025.2"},
		{name: "init is a folder", init: fakeInit, initDir: true, command: []string{"true"}, wantErr: "is not a file", wantLeft: true},
		{name: "a missing command fails even if init sets execfail", init: fakeInit + "shopt -s execfail\n",
			command: []string{"no-such-command-x"}, wantErr: "exit status 127"},
		{name: "an init that fails under errexit still runs", init: fakeInit + "set -e\nfalse\n",
			command: []string{"sh", "-c", `printf '%s' "$LOADED"`}, wantOut: ":EESSI/2025.06:GROMACS/2025.2"},
		{name: "a shell keeps module's helpers when init sets IFS", init: "IFS=:\n" + strings.Replace(fakeInit, "module() {", "helper() { :; }\nmodule() {\n\thelper", 1),
			stdin: "module is-loaded GROMACS/2025.2 && echo \"ok $SCIGET_ENTRY\"\n", wantHas: "ok gromacs/2025.2"},
		{name: "a shell ignores an inherited PROMPT_COMMAND", init: fakeInit, env: []string{"PROMPT_COMMAND=echo hijacked"},
			stdin: "echo \"ok $SCIGET_ENTRY\"\n", wantHas: "ok gromacs/2025.2", wantLacks: "hijacked"},
		{name: "a shell prompt never runs the entry's name", init: fakeInit, tool: "$(echo hac)ked",
			stdin: "true\n", wantLacks: "hacked"},
		{name: "init without module", init: "true\n", command: []string{"true"}, wantErr: "did not set up the module command"},
		{name: "purge fails", init: fakeInit, env: []string{"FAIL_PURGE=1"}, command: []string{"true"}, wantErr: "module purge failed"},
		{name: "load fails", init: fakeInit, env: []string{"FAIL_LOAD=GROMACS/2025.2"}, command: []string{"true"},
			wantErr: "module load GROMACS/2025.2 failed"},
		{name: "a module not loaded", init: fakeInit, env: []string{"NOT_LOADED=EESSI/2025.06"}, command: []string{"true"},
			wantErr: "module EESSI/2025.06 did not load"},
		{name: "init outside lmod_init_roots", init: fakeInit, outside: true, command: []string{"true"},
			wantErr: "is not under lmod_init_roots", wantLeft: true},
		{name: "missing init", command: []string{"true"}, wantErr: "init script not found: ", wantLeft: true},
		{name: "dry run", init: fakeInit, dryRun: true, command: []string{"gmx", "a b"},
			wantOut: " sciget <init> gromacs/2025.2 2 EESSI/2025.06 GROMACS/2025.2 -- gmx 'a b'\n", wantLeft: true},
		{name: "a shell passes no command", init: fakeInit, dryRun: true,
			wantOut: " sciget <init> gromacs/2025.2 2 EESSI/2025.06 GROMACS/2025.2 --\n", wantLeft: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			init := filepath.Join(dir, "init", "bash")
			if tt.init != "" {
				if err := os.MkdirAll(filepath.Dir(init), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(init, []byte(tt.init), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tt.initDir {
				init = filepath.Dir(init)
			}
			roots := `["` + dir + `"]`
			if tt.outside {
				roots = `["/elsewhere"]`
			}
			t.Setenv("SCIGET_CONFIG", filepath.Join(dir, "config.json"))
			if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{"lmod_init_roots": roots}); err != nil {
				t.Fatal(err)
			}
			cfg, err := readConfig()
			if err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(dir, "log")
			t.Setenv("LOG", log)
			if tt.bashEnv {
				bashEnv := filepath.Join(dir, "bashenv")
				if err := os.WriteFile(bashEnv, []byte(`echo bashenv >> "$LOG"`), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("BASH_ENV", bashEnv)
			}
			for _, kv := range tt.env {
				name, value, _ := strings.Cut(kv, "=")
				t.Setenv(name, value)
			}
			ran := false
			var stdout, stderr strings.Builder
			runApptainer = func(path string, args, env []string) error {
				ran = true
				cmd := exec.Command(path, args[1:]...)
				cmd.Env = env
				cmd.Stdin = strings.NewReader(tt.stdin)
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				return cmd.Run()
			}
			defer func() { runApptainer = execApptainer }()
			c := container{tool: cmp.Or(tt.tool, "gromacs"), version: "2025.2", catalog: "eessi", init: init,
				modules: []string{"EESSI/2025.06", "GROMACS/2025.2"}}
			var printed strings.Builder
			err = runModule(cfg, &printed, c, tt.command, tt.dryRun)
			if ran == tt.wantLeft {
				t.Errorf("bash ran: %v, want %v", ran, !tt.wantLeft)
			}
			all := stdout.String() + stderr.String() + printed.String()
			if err != nil {
				all += err.Error()
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(all, tt.wantErr) {
					t.Errorf("error %v, output %q, want %q", err, all, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v, output %q", err, all)
			}
			// Only the command's own output, or what --dry-run prints, is on stdout.
			text := stdout.String() + printed.String()
			if tt.stdin != "" {
				text = all // an interactive shell writes its prompt to stderr
			}
			if tt.wantLacks != "" && strings.Contains(text, tt.wantLacks) {
				t.Errorf("output = %q, want no %q", text, tt.wantLacks)
			}
			if tt.wantHas != "" && !strings.Contains(text, tt.wantHas) {
				t.Errorf("output = %q, want it to contain %q", text, tt.wantHas)
			}
			want := strings.ReplaceAll(tt.wantOut, "<init>", init)
			switch {
			case tt.dryRun || tt.stdin != "":
				// The script and the prompts come first.
				if !strings.HasSuffix(text, want) {
					t.Errorf("output = %q, want it to end with %q", text, want)
				}
			case text != want:
				t.Errorf("stdout = %q, want %q", text, want)
			}
			if tt.wantLog != "" {
				data, _ := os.ReadFile(log)
				if string(data) != tt.wantLog {
					t.Errorf("log = %q, want %q", data, tt.wantLog)
				}
			}
		})
	}
}

func TestModuleEnv(t *testing.T) {
	got := moduleEnv([]string{"PATH=/bin", "BASH_ENV=/x", "ENV=/x", "BASH_FUNC_f%%=() { :; }", "SHELLOPTS=x",
		"BASHOPTS=x", "CDPATH=/x", "POSIXLY_CORRECT=1", "LMOD_RC=/site", "EESSI_VERSION=2023.06"})
	if want := []string{"PATH=/bin", "LMOD_RC=/site", "EESSI_VERSION=2023.06"}; !slices.Equal(got, want) {
		t.Errorf("env = %q, want %q", got, want)
	}
}

func TestUnderRoot(t *testing.T) {
	for _, tt := range []struct {
		p, root string
		want    bool
	}{
		{p: "/cvmfs/software.eessi.io/versions/2025.06/init/bash", root: "/cvmfs/software.eessi.io", want: true},
		{p: "/cvmfs/software.eessi.io", root: "/cvmfs/software.eessi.io", want: true},
		{p: "/cvmfs/software.eessi.io.evil/init", root: "/cvmfs/software.eessi.io"},
		{p: "/cvmfs-evil/init", root: "/cvmfs"},
		{p: "/anything", root: "/", want: true},
		{p: "/cvmfs/x/init", root: "/cvmfs/", want: true},
	} {
		t.Run(tt.p+" in "+tt.root, func(t *testing.T) {
			if got := underRoot(tt.p, tt.root); got != tt.want {
				t.Errorf("underRoot(%q, %q) = %v, want %v", tt.p, tt.root, got, tt.want)
			}
		})
	}
}

// TestRunModuleEESSI runs GROMACS from EESSI 2025.06 for real, with an
// inherited EESSI_VERSION that names another stack. It needs EESSI mounted
// and SCIGET_EESSI_TEST=1.
func TestRunModuleEESSI(t *testing.T) {
	if os.Getenv("SCIGET_EESSI_TEST") != "1" {
		t.Skip("set SCIGET_EESSI_TEST=1 on a machine with EESSI mounted")
	}
	t.Setenv("SCIGET_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("EESSI_VERSION", "2023.06")
	cfg, err := readConfig()
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	runApptainer = func(path string, args, env []string) error {
		cmd := exec.Command(path, args[1:]...)
		cmd.Env = env
		out, err = cmd.CombinedOutput()
		return err
	}
	defer func() { runApptainer = execApptainer }()
	c := container{tool: "gromacs", version: "2025.2", catalog: "eessi-2025.06",
		init:    "/cvmfs/software.eessi.io/versions/2025.06/init/lmod/bash",
		modules: []string{"EESSI/2025.06", "GROMACS/2025.2-foss-2025a"}}
	err = runModule(cfg, io.Discard, c, []string{"sh", "-c", `gmx --version && echo "stack $EESSI_VERSION"`}, false)
	if err != nil || !strings.Contains(string(out), "stack 2025.06") {
		t.Errorf("error = %v, output %s", err, out)
	}
}
