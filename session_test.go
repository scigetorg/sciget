package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAddTools(t *testing.T) {
	fsl := sessionTool{Catalog: "neuro", Name: "fsl/6.0.3", Commands: []string{"bet", "flirt"}}
	fsl4 := sessionTool{Catalog: "neuro", Name: "fsl/6.0.4", Commands: []string{"bet"}}
	ants := sessionTool{Catalog: "neuro", Name: "ants/2.5", Commands: []string{"bet", "antsRegistration"}}
	labFsl := sessionTool{Catalog: "lab", Name: "fsl/6.0.3"}
	tests := []struct {
		name      string
		loaded    []sessionTool
		add       []sessionTool
		wantNames []string
		wantOut   string
	}{
		{name: "added", add: []sessionTool{fsl}, wantNames: []string{"fsl/6.0.3"}, wantOut: "Added fsl/6.0.3: 2 commands\n"},
		{name: "a later tool's commands win, with a note", loaded: []sessionTool{fsl}, add: []sessionTool{ants},
			wantNames: []string{"fsl/6.0.3", "ants/2.5"},
			wantOut:   "Added ants/2.5: 2 commands\nNote: ants/2.5 now provides bet instead of fsl/6.0.3\n"},
		{name: "a new version replaces and moves to the end", loaded: []sessionTool{fsl, ants}, add: []sessionTool{fsl4},
			wantNames: []string{"ants/2.5", "fsl/6.0.4"},
			wantOut:   "Replaced fsl/6.0.3 with fsl/6.0.4\nNote: fsl/6.0.4 now provides bet instead of ants/2.5\n"},
		{name: "another catalog's copy replaces", loaded: []sessionTool{fsl}, add: []sessionTool{labFsl},
			wantNames: []string{"fsl/6.0.3"}, wantOut: "Replaced fsl/6.0.3 from catalog neuro with the copy from lab\n"},
		{name: "an exact re-add changes nothing", loaded: []sessionTool{fsl, ants}, add: []sessionTool{fsl},
			wantNames: []string{"fsl/6.0.3", "ants/2.5"}, wantOut: "fsl/6.0.3 is already loaded\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := sessionState{Tools: slices.Clone(tt.loaded)}
			var out bytes.Buffer
			addTools(&st, tt.add, &out)
			var names []string
			for _, tool := range st.Tools {
				names = append(names, tool.Name)
			}
			if !slices.Equal(names, tt.wantNames) || out.String() != tt.wantOut {
				t.Errorf("tools %q, output %q; want %q, %q", names, out.String(), tt.wantNames, tt.wantOut)
			}
		})
	}
}

func TestRemoveTools(t *testing.T) {
	loaded := []sessionTool{{Name: "fsl/6.0.3"}, {Name: "ants/2.5"}, {Name: "afni/24"}}
	tests := []struct {
		name      string
		remove    []string
		wantNames []string
		wantErr   string
	}{
		{name: "by tool, from the middle", remove: []string{"ants"}, wantNames: []string{"fsl/6.0.3", "afni/24"}},
		{name: "by tool/version", remove: []string{"fsl/6.0.3", "afni"}, wantNames: []string{"ants/2.5"}},
		{name: "one not loaded fails them all", remove: []string{"fsl", "spm"},
			wantNames: []string{"fsl/6.0.3", "ants/2.5", "afni/24"}, wantErr: "spm is not loaded in this session"},
		{name: "another version is not loaded", remove: []string{"fsl/6.0.4"},
			wantNames: []string{"fsl/6.0.3", "ants/2.5", "afni/24"}, wantErr: "fsl/6.0.4 is not loaded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := sessionState{Tools: slices.Clone(loaded)}
			err := removeTools(&st, tt.remove, &bytes.Buffer{})
			var names []string
			for _, tool := range st.Tools {
				names = append(names, tool.Name)
			}
			if !slices.Equal(names, tt.wantNames) {
				t.Errorf("tools %q, want %q", names, tt.wantNames)
			}
			if (err == nil) != (tt.wantErr == "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestVariableRecords(t *testing.T) {
	tests := []struct {
		name        string
		env         map[string]string // set in this process; "-" unsets
		vars        map[string]sessionVar
		values      map[string]string
		wantRecords []string
		wantVars    map[string]sessionVar
		wantOut     string
	}{
		{name: "a new variable keeps its earlier value", env: map[string]string{"FSLDIR": "/host"},
			values:      map[string]string{"FSLDIR": "/opt/fsl"},
			wantRecords: []string{"FSLDIR=/opt/fsl"},
			wantVars:    map[string]sessionVar{"FSLDIR": {HadBase: true, Base: "/host", Applied: "/opt/fsl"}}},
		{name: "one that was unset", env: map[string]string{"FSLDIR": "-"},
			values:      map[string]string{"FSLDIR": "/opt/fsl"},
			wantRecords: []string{"FSLDIR=/opt/fsl"},
			wantVars:    map[string]sessionVar{"FSLDIR": {Applied: "/opt/fsl"}}},
		{name: "an unchanged value gets no record", env: map[string]string{"FSLDIR": "/opt/fsl"},
			vars:     map[string]sessionVar{"FSLDIR": {Applied: "/opt/fsl"}},
			values:   map[string]string{"FSLDIR": "/opt/fsl"},
			wantVars: map[string]sessionVar{"FSLDIR": {Applied: "/opt/fsl"}}},
		{name: "a changed value", env: map[string]string{"FSLDIR": "/opt/fsl"},
			vars:        map[string]sessionVar{"FSLDIR": {HadBase: true, Base: "/host", Applied: "/opt/fsl"}},
			values:      map[string]string{"FSLDIR": "/opt/fsl2"},
			wantRecords: []string{"FSLDIR=/opt/fsl2"},
			wantVars:    map[string]sessionVar{"FSLDIR": {HadBase: true, Base: "/host", Applied: "/opt/fsl2"}}},
		{name: "restored when no tool sets it", env: map[string]string{"FSLDIR": "/opt/fsl"},
			vars:        map[string]sessionVar{"FSLDIR": {HadBase: true, Base: "/host", Applied: "/opt/fsl"}},
			wantRecords: []string{"FSLDIR=/host"}, wantVars: map[string]sessionVar{}},
		{name: "unset again when it was unset", env: map[string]string{"FSLDIR": "/opt/fsl"},
			vars:        map[string]sessionVar{"FSLDIR": {Applied: "/opt/fsl"}},
			wantRecords: []string{"-FSLDIR"}, wantVars: map[string]sessionVar{}},
		{name: "a value the user changed is left", env: map[string]string{"FSLDIR": "/mine"},
			vars:     map[string]sessionVar{"FSLDIR": {HadBase: true, Base: "/host", Applied: "/opt/fsl"}},
			wantVars: map[string]sessionVar{}, wantOut: "Note: left FSLDIR as you set it\n"},
		{name: "an earlier value with a line break is not managed", env: map[string]string{"FSLDIR": "a\nb"},
			values:   map[string]string{"FSLDIR": "/opt/fsl"},
			wantVars: map[string]sessionVar{}, wantOut: "Note: left FSLDIR as it is: its value has a line break, which a session cannot restore\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
				if v == "-" {
					os.Unsetenv(k)
				}
			}
			st := sessionState{Vars: map[string]sessionVar{}}
			for k, v := range tt.vars {
				st.Vars[k] = v
			}
			var out bytes.Buffer
			records := variableRecords(&st, tt.values, os.LookupEnv, &out)
			if !slices.Equal(records, tt.wantRecords) {
				t.Errorf("records %q, want %q", records, tt.wantRecords)
			}
			if len(st.Vars) != len(tt.wantVars) {
				t.Errorf("vars %v, want %v", st.Vars, tt.wantVars)
			}
			for k, v := range tt.wantVars {
				if st.Vars[k] != v {
					t.Errorf("vars[%s] = %+v, want %+v", k, st.Vars[k], v)
				}
			}
			if out.String() != tt.wantOut {
				t.Errorf("output %q, want %q", out.String(), tt.wantOut)
			}
		})
	}
}

func TestSessionPrompt(t *testing.T) {
	tests := []struct {
		name  string
		tools []sessionTool
		want  string
	}{
		{name: "no tools"},
		{name: "one", tools: []sessionTool{{Name: "fsl/6.0.3"}}, want: "sciget fsl/6.0.3"},
		{name: "the newest and a count", tools: []sessionTool{{Name: "fsl/6.0.3"}, {Name: "ants/2.5"}}, want: "sciget ants/2.5 +1"},
		{name: "prompt code removed", tools: []sessionTool{{Name: "x/1$(id)`id`\\w%n"}}, want: "sciget x/1__id__id__w_n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sessionPrompt(tt.tools); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRebuildSession(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FSLDIR", "/host")
	st := sessionState{Vars: map[string]sessionVar{}, Tools: []sessionTool{
		{Catalog: "neuro", Name: "fsl/6.0.3", Commands: []string{"bet", "flirt"}, Settings: []string{"FSLDIR=/opt/fsl"}},
		{Catalog: "neuro", Name: "ants/2.5", Commands: []string{"bet"}},
	}}
	if err := rebuildSession(dir, &st, "/sciget", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	bet, err := os.ReadFile(filepath.Join(dir, "current", "bet"))
	if err != nil || !strings.Contains(string(bet), "--catalog neuro -- ants/2.5 bet") {
		t.Errorf("bet wrapper %q, %v; want ants's", bet, err)
	}
	st.Tools = st.Tools[1:]        // remove fsl
	t.Setenv("FSLDIR", "/opt/fsl") // as the shell applied it
	if err := rebuildSession(dir, &st, "/sciget", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"bin-2", "current", "env", "session.json"}; !slices.Equal(names, want) {
		t.Errorf("folder holds %q, want %q", names, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "current", "flirt")); err == nil {
		t.Error("flirt is still in the session")
	}
	env, _ := os.ReadFile(filepath.Join(dir, "env"))
	want := "1 FSLDIR=/opt/fsl\n1 SCIGET_PROMPT=sciget ants/2.5 +1\n" +
		"2 FSLDIR=/host\n2 SCIGET_PROMPT=sciget ants/2.5\n"
	if string(env) != want {
		t.Errorf("env log %q, want %q", env, want)
	}
}

func TestRebuildSessionFailure(t *testing.T) {
	dir := t.TempDir()
	st := sessionState{Vars: map[string]sessionVar{}, Tools: []sessionTool{{Catalog: "neuro", Name: "fsl/6.0.3", Commands: []string{"bet"}}}}
	if err := rebuildSession(dir, &st, "/sciget", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	// An env log that cannot be appended to fails the next edit before
	// anything is published.
	env := filepath.Join(dir, "env")
	if err := os.Rename(env, env+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(env, 0o700); err != nil {
		t.Fatal(err)
	}
	next := st
	next.Tools = nil
	if err := rebuildSession(dir, &next, "/sciget", &bytes.Buffer{}); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(filepath.Join(dir, "current", "bet")); err != nil {
		t.Errorf("the published commands changed: %v", err)
	}
	if saved, err := readSession(dir); err != nil || len(saved.Tools) != 1 {
		t.Errorf("session.json = %+v, %v; want fsl still", saved, err)
	}
	// Once it can be written again, the same edit goes through.
	os.Remove(env)
	if err := os.Rename(env+".saved", env); err != nil {
		t.Fatal(err)
	}
	next, _ = readSession(dir)
	next.Tools = nil
	if err := rebuildSession(dir, &next, "/sciget", &bytes.Buffer{}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "current", "bet")); err == nil {
		t.Error("bet is still published")
	}
}

func TestReadEnvLog(t *testing.T) {
	dir := t.TempDir()
	log := "1 A=one\n1 B=gone\n2 A=two\n2 -B\n"
	if err := os.WriteFile(filepath.Join(dir, "env"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SCIGET_APPLIED", "1")
	t.Setenv("A", "one")
	t.Setenv("B", "gone")
	t.Setenv("C", "here")
	got, err := readEnvLog(dir)
	if err != nil || got.last != 2 {
		t.Fatalf("last %d, %v; want 2", got.last, err)
	}
	for _, tt := range []struct {
		name, want string
		set        bool
	}{{"A", "two", true}, {"B", "", false}, {"C", "here", true}} {
		if value, set := got.live(tt.name); value != tt.want || set != tt.set {
			t.Errorf("live(%s) = %q, %v; want %q, %v", tt.name, value, set, tt.want, tt.set)
		}
	}
}

func TestSweepSessions(t *testing.T) {
	parent := t.TempDir()
	old := time.Now().Add(-time.Hour)
	make := func(name string, lock bool) string {
		dir := filepath.Join(parent, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if lock {
			if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	ended := make("me-1", true)
	never := make("me-2", false)
	held := make("me-3", true)
	other := make("them-1", true)
	young := filepath.Join(parent, "me-4")
	if err := os.Mkdir(young, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(held, "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := lockShared(f); err != nil {
		t.Fatal(err)
	}
	sweepSessions(parent, "me-")
	for dir, want := range map[string]bool{ended: false, never: false, held: true, other: true, young: true} {
		if _, err := os.Stat(dir); (err == nil) != want {
			t.Errorf("%s kept %v, want %v", filepath.Base(dir), err == nil, want)
		}
	}
}

func TestCurrentSession(t *testing.T) {
	cache := t.TempDir()
	cfg := config{overrides: map[string]string{"cache_dir": cache}}
	live := filepath.Join(cache, "sessions", "s-1")
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(live, filepath.Join(cache, "sessions", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "session.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, value, want, wantErr string
	}{
		{name: "none"},
		{name: "a live session", value: live, want: live},
		{name: "a folder elsewhere", value: t.TempDir(), wantErr: "has ended"},
		{name: "a session folder gone", value: filepath.Join(cache, "sessions", "s-2"), wantErr: "has ended"},
		{name: "the sessions folder itself, by ..", value: filepath.Join(cache, "sessions", "s-1") + "/..", wantErr: "has ended"},
		{name: "a link to a session", value: filepath.Join(cache, "sessions", "link"), wantErr: "has ended"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SCIGET_SESSION", tt.value)
			got, err := currentSession(cfg)
			if got != tt.want || (err == nil) != (tt.wantErr == "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got %q, %v; want %q, %q", got, err, tt.want, tt.wantErr)
			}
		})
	}
	t.Run("a cache_dir that would split PATH", func(t *testing.T) {
		_, err := sessionsDir(config{overrides: map[string]string{"cache_dir": "/a:b"}})
		if err == nil || !strings.Contains(err.Error(), "cannot hold sessions") {
			t.Errorf("error %v", err)
		}
	})
}

func TestSessionShellCommand(t *testing.T) {
	tests := []struct {
		name, shell string
		zdotdir     string
		env         string
		wantPath    string   // the shell's path, when not shell
		wantArgv    []string // with <dir> for the session folder
		wantSet     []string
		wantNote    string
	}{
		{name: "bash", shell: "/bin/bash", wantArgv: []string{"/bin/bash", "--rcfile", "<dir>/bashrc", "-i"}},
		{name: "zsh keeps its ZDOTDIR", shell: "/usr/bin/zsh", zdotdir: "/home/u/.config/zsh",
			wantArgv: []string{"/usr/bin/zsh", "-i"},
			wantSet:  []string{"ZDOTDIR=<dir>/zsh", "SCIGET_HAD_ZDOTDIR=1", "SCIGET_ZDOTDIR=/home/u/.config/zsh"}},
		{name: "dash", shell: "/usr/bin/dash", wantArgv: []string{"/usr/bin/dash", "-i"}, wantSet: []string{"ENV=<dir>/shrc"}},
		{name: "fish falls back to bash on PATH", shell: "/usr/bin/fish", wantNote: "sciget: sessions do not support fish; starting bash",
			wantPath: "<bin>/bash", wantArgv: []string{"<bin>/bash", "--rcfile", "<dir>/bashrc", "-i"}},
		{name: "a relative SHELL is not run", shell: "bash", wantNote: "sciget: sessions do not support bash; starting bash",
			wantPath: "<bin>/bash"},
		{name: "ENV with $HOME expanded", shell: "/bin/dash", env: "$HOME/.dashrc", wantArgv: []string{"/bin/dash", "-i"},
			wantSet: []string{"ENV=<dir>/shrc", "SCIGET_HAD_ENV=1", "SCIGET_ENV=/home/u/.dashrc"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := "/cache/sessions/s-1"
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "bash"), nil, 0o755); err != nil {
				t.Fatal(err)
			}
			// The outer session's commands are not searched: its own bash
			// would be a container's.
			outerBin := "/cache/sessions/s-0/current"
			t.Setenv("SHELL", tt.shell)
			t.Setenv("PATH", outerBin+":"+bin)
			t.Setenv("HOME", "/home/u")
			if tt.env != "" {
				t.Setenv("ENV", tt.env)
			}
			if tt.zdotdir != "" {
				t.Setenv("ZDOTDIR", tt.zdotdir)
			}
			path, argv, env, note := sessionShellCommand(dir, "/sciget", "/cache/sessions/s-0")
			if note != tt.wantNote {
				t.Errorf("note %q, want %q", note, tt.wantNote)
			}
			fill := strings.NewReplacer("<dir>", dir, "<bin>", bin)
			wantPath := tt.shell
			if tt.wantPath != "" {
				wantPath = fill.Replace(tt.wantPath)
			}
			if path != wantPath {
				t.Errorf("path %q, want %q", path, wantPath)
			}
			if tt.wantArgv != nil {
				for i := range tt.wantArgv {
					tt.wantArgv[i] = fill.Replace(tt.wantArgv[i])
				}
				if !slices.Equal(argv, tt.wantArgv) {
					t.Errorf("argv %q, want %q", argv, tt.wantArgv)
				}
			}
			want := append([]string{"PATH=" + bin, "SCIGET_SESSION=" + dir, "SCIGET_SELF=/sciget", "SCIGET_APPLIED=0"}, tt.wantSet...)
			for _, kv := range want {
				if kv = fill.Replace(kv); !slices.Contains(env, kv) {
					t.Errorf("env lacks %q", kv)
				}
			}
		})
	}
}

// TestSessionShell runs the startup code's sync in each shell installed,
// against an env log with values no shell may read as code.
func TestSessionShell(t *testing.T) {
	log := "1 PLAIN=a b  \n" +
		"1 TRICKY=$(touch pwned) `touch pwned` \\w %n ' \" = *\n" +
		"1 GONE=soon\n" +
		"1 RO=new\n" +
		"1 SCIGET_PROMPT=sciget fsl/6.0.3\n" +
		"2 -GONE\n" +
		"2 SCIGET_PROMPT=sciget fsl/6.0.3 +1\n"
	check := `readonly RO=old
PS1='$ '
` + sessionShell + `_sciget_sync
printf 'PLAIN=[%s]\nTRICKY=[%s]\nGONE=[%s]\nRO=[%s]\nPS1=[%s]\napplied=%s\n' "$PLAIN" "$TRICKY" "${GONE-unset}" "$RO" "$PS1" "$SCIGET_APPLIED"
_sciget_sync
printf 'PS1=[%s]\n' "$PS1"
`
	want := "PLAIN=[a b  ]\n" +
		"TRICKY=[$(touch pwned) `touch pwned` \\w %n ' \" = *]\n" +
		"GONE=[unset]\nRO=[old]\nPS1=[(sciget fsl/6.0.3 +1) $ ]\napplied=2\nPS1=[(sciget fsl/6.0.3 +1) $ ]\n"
	for _, shell := range []struct{ name, builtin string }{{"bash", "builtin"}, {"zsh", "builtin"}, {"dash", "command"}, {"sh", "command"}} {
		t.Run(shell.name, func(t *testing.T) {
			path, err := exec.LookPath(shell.name)
			if err != nil {
				t.Skip(shell.name + " not installed")
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "env"), []byte(log), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(path, "-c", "_sciget_b="+shell.builtin+"\n"+check)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "SCIGET_SESSION="+dir, "SCIGET_SELF=/bin/true", "PATH=/usr/bin:/bin")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v: %s", err, stderr.String())
			}
			if string(out) != want {
				t.Errorf("got\n%s\nwant\n%s", out, want)
			}
			if !strings.Contains(stderr.String(), "sciget: could not set RO") {
				t.Errorf("stderr %q lacks the readonly note", stderr.String())
			}
			if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
				t.Error("a value ran as code")
			}
		})
	}
}

// TestStartupFiles starts bash and sh interactively with the session's
// startup files, after user startup files that set -e, move PATH and set a
// variable a tool also sets.
func TestStartupFiles(t *testing.T) {
	for _, shell := range []string{"bash", "dash"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skip(shell + " not installed")
			}
			dir, home := t.TempDir(), t.TempDir()
			if err := writeStartupFiles(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "bin-1"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "bin-1", "bet"), []byte("#!/bin/sh\necho bet ran\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("bin-1", filepath.Join(dir, "current")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "env"), []byte("1 FSLDIR=/opt/fsl\n1 SCIGET_PROMPT=sciget fsl/1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			rc := "set -e\nPATH=/rc/first:$PATH\nFSLDIR=fromrc\nalias sciget=false\n"
			env := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "SCIGET_SESSION=" + dir, "SCIGET_SELF=/bin/echo",
				"SCIGET_APPLIED=0", "SCIGET_SHELL_READY=" + filepath.Join(dir, "ready")}
			argv := []string{path, "-i"}
			if shell == "bash" {
				if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte(rc), 0o600); err != nil {
					t.Fatal(err)
				}
				argv = []string{path, "--rcfile", filepath.Join(dir, "bashrc"), "-i"}
			} else {
				if err := os.WriteFile(filepath.Join(home, ".shrc"), []byte(rc), 0o600); err != nil {
					t.Fatal(err)
				}
				env = append(env, "ENV="+filepath.Join(dir, "shrc"), "SCIGET_HAD_ENV=1", "SCIGET_ENV="+filepath.Join(home, ".shrc"))
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = env
			cmd.Stdin = strings.NewReader("echo PATH=$PATH; echo FSLDIR=$FSLDIR; sciget hello; bet\nexit\n")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v: %s", err, stderr.String())
			}
			// The system's own startup file may print before these.
			want := "PATH=" + dir + "/current:/rc/first:/usr/bin:/bin\nFSLDIR=/opt/fsl\nhello\nbet ran\n"
			if !strings.HasSuffix(string(out), want) {
				t.Errorf("got\n%s\nwant\n%s\nstderr: %s", out, want, stderr.String())
			}
			if _, err := os.Stat(filepath.Join(dir, "ready")); err != nil {
				t.Errorf("no ready file: %v", err)
			}
		})
	}
}

func TestRunSessionShell(t *testing.T) {
	if !sessionsSupported {
		t.Skip("sessions need Linux or macOS")
	}
	lock, err := os.OpenFile(filepath.Join(t.TempDir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for _, tt := range []struct {
		name, script string
		want         error
	}{
		{name: "the shell's status, with the lock at descriptor 100", script: "[ -e /dev/fd/100 ] && exit 7", want: exitStatus(7)},
		{name: "a clean exit", script: "exit 0"},
		{name: "a signal is 128 and its number", script: "kill -KILL $$", want: exitStatus(137)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := runSessionShell("/bin/sh", []string{"/bin/sh", "-c", tt.script}, os.Environ(), lock); err != tt.want {
				t.Errorf("got %v, want %v", err, tt.want)
			}
		})
	}
}

func TestStartSessionNested(t *testing.T) {
	if !sessionsSupported {
		t.Skip("sessions need Linux or macOS")
	}
	cache := t.TempDir()
	cfg := config{overrides: map[string]string{"cache_dir": cache}}
	outer := filepath.Join(cache, "sessions", sessionPrefix()+"outer")
	if err := os.MkdirAll(outer, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FSLDIR", "/host")
	st := sessionState{Vars: map[string]sessionVar{}, Tools: []sessionTool{
		{Catalog: "neuro", Name: "fsl/6.0.3", Commands: []string{"bet"}, Settings: []string{"FSLDIR=/opt/fsl"}}}}
	if err := rebuildSession(outer, &st, "/sciget", io.Discard); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SCIGET_SESSION", outer)
	t.Setenv("SCIGET_APPLIED", "1")
	t.Setenv("FSLDIR", "/opt/fsl")
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", filepath.Join(outer, "current")+":/usr/bin:/bin")
	var inner, path string
	runSession = func(_ string, argv, env []string, lock *os.File) error {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, "SCIGET_SESSION="); ok {
				inner = v
			}
			if v, ok := strings.CutPrefix(kv, "PATH="); ok {
				path = v
			}
		}
		log, err := os.ReadFile(filepath.Join(inner, "env"))
		if err != nil {
			t.Fatal(err)
		}
		// The inner shell's startup files may change FSLDIR, so it is
		// set again after them.
		if want := "1 FSLDIR=/opt/fsl\n"; !strings.Contains(string(log), want) {
			t.Errorf("env log %q lacks %q", log, want)
		}
		saved, err := readSession(inner)
		if err != nil || saved.Vars["FSLDIR"].Base != "/host" || len(saved.Tools) != 1 {
			t.Errorf("inner session %+v, %v; want fsl with FSLDIR's base /host", saved, err)
		}
		return nil
	}
	defer func() { runSession = runSessionShell }()
	if err := startSession(cfg, nil, "", io.Discard); err != nil {
		t.Fatal(err)
	}
	if inner == "" || inner == outer || path != "/usr/bin:/bin" {
		t.Errorf("inner %q, PATH %q; want a new folder and the outer's commands off PATH", inner, path)
	}
	if _, err := os.Stat(inner); err == nil {
		t.Error("the inner folder is still there after its shell ended")
	}
}

func TestSessionOMOPDeployEnvCollision(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PGHOST", "vre-db.internal")
	t.Setenv("SCIGET_APPLIED", "0")
	st := sessionState{Vars: map[string]sessionVar{}, Tools: []sessionTool{
		{Catalog: "neurodesk-omop", Name: "dbt/1.12.8", Commands: []string{"dbt"}, Settings: []string{"PGHOST=/opt/dbt-default"}},
		{Catalog: "neurodesk-omop", Name: "ohdsihades/1.23.0", Commands: []string{"ohdsi-shiny"}, Settings: []string{"PGHOST=/opt/hades-default"}},
	}}
	if err := rebuildSession(dir, &st, "/sciget", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	// Last-loaded tool wins on collision, while the VRE host value is saved as Base.
	if v := st.Vars["PGHOST"]; !v.HadBase || v.Base != "vre-db.internal" || v.Applied != "/opt/hades-default" {
		t.Fatalf("st.Vars[PGHOST] = %+v, want Base=vre-db.internal Applied=/opt/hades-default", v)
	}
	// Removing both restores the VRE host value.
	t.Setenv("PGHOST", "/opt/hades-default")
	t.Setenv("SCIGET_APPLIED", "1")
	st.Tools = nil
	if err := rebuildSession(dir, &st, "/sciget", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(dir, "env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "2 PGHOST=vre-db.internal\n") {
		t.Errorf("env log did not restore VRE PGHOST:\n%s", log)
	}
}
