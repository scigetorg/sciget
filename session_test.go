package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
			wantNames: []string{"fsl/6.0.3"}, wantOut: "Replaced fsl/6.0.3 with fsl/6.0.3\n"},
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
			records := variableRecords(&st, tt.values, &out)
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

func TestCurrentSession(t *testing.T) {
	cache := t.TempDir()
	cfg := config{overrides: map[string]string{"cache_dir": cache}}
	live := filepath.Join(cache, "sessions", "s-1")
	if err := os.MkdirAll(live, 0o700); err != nil {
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
		wantArgv    []string // with <dir> for the session folder
		wantSet     []string
		wantNote    string
	}{
		{name: "bash", shell: "/bin/bash", wantArgv: []string{"/bin/bash", "--rcfile", "<dir>/bashrc", "-i"}},
		{name: "zsh keeps its ZDOTDIR", shell: "/usr/bin/zsh", zdotdir: "/home/u/.config/zsh",
			wantArgv: []string{"/usr/bin/zsh", "-i"},
			wantSet:  []string{"ZDOTDIR=<dir>/zsh", "SCIGET_HAD_ZDOTDIR=1", "SCIGET_ZDOTDIR=/home/u/.config/zsh"}},
		{name: "dash", shell: "/usr/bin/dash", wantArgv: []string{"/usr/bin/dash", "-i"}, wantSet: []string{"ENV=<dir>/shrc"}},
		{name: "fish falls back", shell: "/usr/bin/fish", wantNote: "sciget: sessions do not support fish; starting bash"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := "/cache/sessions/s-1"
			t.Setenv("SHELL", tt.shell)
			t.Setenv("PATH", "/cache/sessions/s-0/current:/usr/bin")
			if tt.zdotdir != "" {
				t.Setenv("ZDOTDIR", tt.zdotdir)
			}
			path, argv, env, note := sessionShellCommand(dir, "/sciget", "/cache/sessions/s-0")
			if note != tt.wantNote {
				t.Errorf("note %q, want %q", note, tt.wantNote)
			}
			if tt.wantArgv != nil {
				for i := range tt.wantArgv {
					tt.wantArgv[i] = strings.ReplaceAll(tt.wantArgv[i], "<dir>", dir)
				}
				if path != tt.shell || !slices.Equal(argv, tt.wantArgv) {
					t.Errorf("path %q, argv %q; want %q", path, argv, tt.wantArgv)
				}
			}
			want := append([]string{"PATH=" + dir + "/current:/usr/bin", "SCIGET_SESSION=" + dir, "SCIGET_SELF=/sciget"}, tt.wantSet...)
			for _, kv := range want {
				if kv = strings.ReplaceAll(kv, "<dir>", dir); !slices.Contains(env, kv) {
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
printf 'PLAIN=[%s]\nTRICKY=[%s]\nGONE=[%s]\nRO=[%s]\nPS1=[%s]\napplied=%s\n' "$PLAIN" "$TRICKY" "${GONE-unset}" "$RO" "$PS1" "$_sciget_applied"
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
