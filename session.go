package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// A host session is the user's own shell with containers' commands on PATH.
// Its folder, <cache_dir>/sessions/<name>, holds session.json (the tools in
// load order and the variables the session manages), bin-<serial>/ (one
// wrapper per command), current (a symlink to the newest bin-<serial>,
// which is on the shell's PATH), env (a log of variable changes the shell
// applies) and the shell's startup files.

// sessionTool is one tool loaded in a session.
type sessionTool struct {
	Catalog  string   `json:"catalog"`
	Name     string   `json:"name"` // tool/version
	Commands []string `json:"commands"`
	Settings []string `json:"settings"` // NAME=value
}

// tool returns the tool part of t's name.
func (t sessionTool) tool() string {
	tool, _, _ := strings.Cut(t.Name, "/")
	return tool
}

// sessionVar is a variable the session manages: whether and what it held
// before the session first set it, and the value the session last applied.
type sessionVar struct {
	HadBase bool   `json:"hadBase"`
	Base    string `json:"base"`
	Applied string `json:"applied"`
}

// sessionState is a session's session.json.
type sessionState struct {
	Serial int                   `json:"serial"`
	Tools  []sessionTool         `json:"tools"`
	Vars   map[string]sessionVar `json:"vars"`
}

// errNotInSession is returned by the commands that change a session when
// none is open.
var errNotInSession = errors.New("not in a sciget session; start one with: sciget shell <tool/version>...")

// sessionsDir returns <cache_dir>/sessions. The folder goes on PATH and,
// for sh, into ENV, so a cache_dir that would split or expand there is
// refused.
func sessionsDir(cfg config) (string, error) {
	cacheDir, _, err := cfg.get("cache_dir")
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(cacheDir, ":$`\\") || printable(cacheDir) != cacheDir {
		return "", fmt.Errorf("cache_dir %q cannot hold sessions: it has a \":\", \"$\", \"`\", \"\\\" or control character", printable(cacheDir))
	}
	return filepath.Join(cacheDir, "sessions"), nil
}

// currentSession returns the folder of the session this process runs in,
// or "" when SCIGET_SESSION is unset. A value that is not a live session
// folder is an error.
func currentSession(cfg config) (string, error) {
	dir := os.Getenv("SCIGET_SESSION")
	if dir == "" {
		return "", nil
	}
	parent, err := sessionsDir(cfg)
	if err != nil {
		return "", err
	}
	ended := errors.New("this sciget session has ended; start a new one with: sciget shell <tool/version>...")
	if filepath.Clean(dir) != dir || filepath.Dir(dir) != parent {
		return "", ended
	}
	// A folder, not a link, that this user owns, holding a regular file.
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !ownedByUser(info) {
		return "", ended
	}
	if info, err := os.Lstat(filepath.Join(dir, "session.json")); err != nil || !info.Mode().IsRegular() {
		return "", ended
	}
	return dir, nil
}

// readSession reads dir's session.json.
func readSession(dir string) (sessionState, error) {
	var st sessionState
	data, err := os.ReadFile(filepath.Join(dir, "session.json"))
	if err == nil {
		err = json.Unmarshal(data, &st)
	}
	if err != nil {
		return sessionState{}, fmt.Errorf("reading the session: %w", err)
	}
	if st.Vars == nil {
		st.Vars = map[string]sessionVar{}
	}
	return st, nil
}

// prepareTools resolves names and makes each container ready: on the
// machine (asking or pulling as exec does) with its commands listed. A
// container among loaded is taken from there as it is. It changes no
// session, so a failure leaves the session as it was. Notes go to stderr.
func prepareTools(cfg config, names []string, catalogName string, loaded []sessionTool, stderr io.Writer) ([]sessionTool, error) {
	if len(names) == 0 {
		return nil, nil
	}
	containers, err := readContainers(catalogName)
	if err != nil {
		return nil, err
	}
	var cs []container
	for _, name := range names {
		c, err := lookupContainer(containers, name, catalogName)
		if err != nil {
			return nil, err
		}
		if len(c.modules) > 0 {
			return nil, fmt.Errorf("%s in catalog %s is a module, which a session cannot hold; load it with: %s",
				c.name(), c.catalog, loadLine(c))
		}
		if i := slices.IndexFunc(cs, func(x container) bool { return x.tool == c.tool }); i >= 0 {
			if cs[i].name() == c.name() && cs[i].catalog == c.catalog {
				continue
			}
			return nil, fmt.Errorf("%s and %s are versions of one tool; add one", cs[i].name(), c.name())
		}
		cs = append(cs, c)
	}

	excludes, err := cfg.getList("finder_excludes")
	if err != nil {
		return nil, err
	}
	apptainer, _, err := cfg.get("apptainer_path")
	if err != nil {
		return nil, err
	}
	// A wrapper with either name would be found instead of the program it
	// names when the session's own commands run.
	ownNames := []string{"sciget", filepath.Base(apptainer)}
	interactive := isTerminal(os.Stdin) && isTerminal(stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var tools []sessionTool
	for _, c := range cs {
		if i := slices.IndexFunc(loaded, func(t sessionTool) bool { return t.Catalog == c.catalog && t.Name == c.name() }); i >= 0 {
			tools = append(tools, loaded[i])
			continue
		}
		loc, err := locate(cfg, c)
		var missing notOnMachineError
		if errors.As(err, &missing) {
			loc, err = pullOnRun(cfg, c, os.Stdin, stderr, interactive)
		}
		if errors.As(err, &missing) {
			missing.catalog = catalogName
			return nil, missing
		}
		if err != nil {
			return nil, err
		}
		var list commandList
		if loc.older {
			// The command cache is keyed by the catalog's build, not this one.
			list, err = runFinder(ctx, cfg, loc.path)
		} else {
			list, err = listCommands(ctx, cfg, c, loc)
		}
		if err != nil {
			return nil, err
		}
		commands, skipped := moduleCommands(list, excludes)
		for _, name := range skipped {
			fmt.Fprintf(stderr, "sciget: %s: skipped command %q: not a safe command name\n", c.name(), printable(name))
		}
		commands = slices.DeleteFunc(commands, func(name string) bool {
			if slices.Contains(ownNames, name) {
				fmt.Fprintf(stderr, "sciget: %s: skipped command %q: it would hide sciget's own\n", c.name(), name)
				return true
			}
			return false
		})
		settings, skippedSettings := hostSettings(list)
		for _, s := range skippedSettings {
			fmt.Fprintf(stderr, "sciget: %s: skipped %s\n", c.name(), s)
		}
		settings = slices.DeleteFunc(settings, func(s string) bool {
			if strings.ContainsAny(s, "\r\n\x00") {
				name, _, _ := strings.Cut(s, "=")
				fmt.Fprintf(stderr, "sciget: %s: skipped setting %q: its value has a line break\n", c.name(), name)
				return true
			}
			return false
		})
		tools = append(tools, sessionTool{Catalog: c.catalog, Name: c.name(), Commands: commands, Settings: settings})
	}
	return tools, nil
}

// addTools adds tools to st in order: a tool already loaded in another
// version or from another catalog is replaced and moves to the end; one
// loaded exactly is left as it is. It reports each change to w.
func addTools(st *sessionState, tools []sessionTool, w io.Writer) {
	for _, t := range tools {
		i := slices.IndexFunc(st.Tools, func(x sessionTool) bool { return x.tool() == t.tool() })
		switch {
		case i >= 0 && st.Tools[i].Name == t.Name && st.Tools[i].Catalog == t.Catalog:
			fmt.Fprintf(w, "%s is already loaded\n", t.Name)
			continue
		case i >= 0 && st.Tools[i].Name == t.Name:
			fmt.Fprintf(w, "Replaced %s from catalog %s with the copy from %s\n", t.Name, st.Tools[i].Catalog, t.Catalog)
			st.Tools = slices.Delete(st.Tools, i, i+1)
		case i >= 0:
			fmt.Fprintf(w, "Replaced %s with %s\n", st.Tools[i].Name, t.Name)
			st.Tools = slices.Delete(st.Tools, i, i+1)
		default:
			fmt.Fprintf(w, "Added %s: %d commands\n", t.Name, len(t.Commands))
		}
		for _, earlier := range st.Tools {
			var hidden []string
			for _, name := range earlier.Commands {
				if slices.Contains(t.Commands, name) {
					hidden = append(hidden, name)
				}
			}
			if len(hidden) > 0 {
				fmt.Fprintf(w, "Note: %s now provides %s instead of %s\n", t.Name, shortList(hidden), earlier.Name)
			}
		}
		st.Tools = append(st.Tools, t)
	}
}

// removeTools removes the loaded tools that names give, each a tool or
// tool/version. A name not loaded fails the whole call.
func removeTools(st *sessionState, names []string, w io.Writer) error {
	for _, name := range names {
		if !slices.ContainsFunc(st.Tools, func(t sessionTool) bool { return t.Name == name || t.tool() == name }) {
			return fmt.Errorf("%s is not loaded in this session; see: sciget session list", name)
		}
	}
	for _, name := range names {
		st.Tools = slices.DeleteFunc(st.Tools, func(t sessionTool) bool {
			if t.Name == name || t.tool() == name {
				fmt.Fprintf(w, "Removed %s\n", t.Name)
				return true
			}
			return false
		})
	}
	return nil
}

// shortList returns the first five names, joined, and how many more.
func shortList(names []string) string {
	if len(names) <= 5 {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:5], ", "), len(names)-5)
}

// foldSession returns which tool provides each command and each variable's
// value: of the tools in load order, the last one listing it wins.
func foldSession(tools []sessionTool) (commands map[string]int, values map[string]string) {
	commands = map[string]int{}
	values = map[string]string{}
	for i, t := range tools {
		for _, name := range t.Commands {
			commands[name] = i
		}
		for _, s := range t.Settings {
			name, value, _ := strings.Cut(s, "=")
			values[name] = value
		}
	}
	return commands, values
}

// rebuildSession writes st's next generation to dir and publishes it: the
// variable changes appended to env, then a new bin-<serial> of wrappers
// calling the sciget binary at self swapped in as current, then
// session.json. A failure before the env log is written leaves the session
// as it was. Variables are judged as the calling shell holds them.
// Notes go to w once published.
func rebuildSession(dir string, st *sessionState, self string, w io.Writer) error {
	log, err := readEnvLog(dir)
	if err != nil {
		return fmt.Errorf("writing the session: %w", err)
	}
	st.Serial = max(st.Serial, log.last) + 1
	commands, values := foldSession(st.Tools)
	bin := fmt.Sprintf("bin-%d", st.Serial)
	binPath := filepath.Join(dir, bin)
	next := filepath.Join(dir, "session.json.next")
	fail := func(err error) error {
		os.RemoveAll(binPath)
		os.Remove(next)
		return fmt.Errorf("writing the session: %w", err)
	}
	os.RemoveAll(binPath) // left by a failed attempt
	if err := os.Mkdir(binPath, 0o755); err != nil {
		return fail(err)
	}
	for name, i := range commands {
		t := st.Tools[i]
		tool, version, _ := strings.Cut(t.Name, "/")
		c := container{catalog: t.Catalog, tool: tool, version: version}
		if err := os.WriteFile(filepath.Join(binPath, name), []byte(wrapperScript(self, c, name)), 0o755); err != nil {
			return fail(err)
		}
	}
	var notes strings.Builder
	records := variableRecords(st, values, log.live, &notes)
	if prompt := sessionPrompt(st.Tools); prompt != "" {
		records = append(records, "SCIGET_PROMPT="+prompt)
	} else {
		records = append(records, "-SCIGET_PROMPT")
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err == nil {
		err = os.WriteFile(next, append(data, '\n'), 0o600)
	}
	if err != nil {
		return fail(err)
	}
	var text strings.Builder
	for _, r := range records {
		fmt.Fprintf(&text, "%d %s\n", st.Serial, r)
	}
	f, err := os.OpenFile(filepath.Join(dir, "env"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err == nil {
		_, err = f.WriteString(text.String())
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return fail(err)
	}
	// One rename each, so the shell sees the old commands or the new, never
	// a mix.
	tmp := filepath.Join(dir, "current.tmp")
	os.Remove(tmp)
	if err := os.Symlink(bin, tmp); err != nil {
		return fmt.Errorf("writing the session: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "current")); err != nil {
		return fmt.Errorf("writing the session: %w", err)
	}
	if err := os.Rename(next, filepath.Join(dir, "session.json")); err != nil {
		return fmt.Errorf("writing the session: %w", err)
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "bin-") && e.Name() != bin {
				os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
	}
	_, err = io.WriteString(w, notes.String())
	return err
}

// envLog is what a session's env log says: its highest serial, and the
// records the calling shell has not applied yet (its SCIGET_APPLIED).
type envLog struct {
	last    int
	pending map[string]*string // nil unsets
}

// readEnvLog reads dir's env log.
func readEnvLog(dir string) (envLog, error) {
	log := envLog{pending: map[string]*string{}}
	data, err := os.ReadFile(filepath.Join(dir, "env"))
	if errors.Is(err, fs.ErrNotExist) {
		return log, nil
	}
	if err != nil {
		return log, err
	}
	applied, _ := strconv.Atoi(os.Getenv("SCIGET_APPLIED"))
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		serialText, rec, _ := strings.Cut(line, " ")
		serial, err := strconv.Atoi(serialText)
		if err != nil {
			continue
		}
		log.last = max(log.last, serial)
		if serial <= applied {
			continue
		}
		if name, ok := strings.CutPrefix(rec, "-"); ok {
			log.pending[name] = nil
		} else {
			name, value, _ := strings.Cut(rec, "=")
			log.pending[name] = &value
		}
	}
	return log, nil
}

// live returns name's value as the calling shell will hold it: this
// process's environment, with the records it has not applied laid over.
func (l envLog) live(name string) (string, bool) {
	if value, ok := l.pending[name]; ok {
		if value == nil {
			return "", false
		}
		return *value, true
	}
	return os.LookupEnv(name)
}

// variableRecords returns the env records that take the shell from st's
// managed variables to values, and updates st: NAME=value to set, -NAME to
// unset. A variable no tool sets any more gets its value from before the
// session back, unless the user has changed it since. live gives a
// variable's value in the shell.
func variableRecords(st *sessionState, values map[string]string, live func(string) (string, bool), w io.Writer) []string {
	var names []string
	for name := range values {
		names = append(names, name)
	}
	for name := range st.Vars {
		if _, ok := values[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var records []string
	for _, name := range names {
		value, want := values[name]
		v, managed := st.Vars[name]
		now, set := live(name)
		switch {
		case want && !managed:
			if strings.ContainsAny(now, "\r\n") {
				fmt.Fprintf(w, "Note: left %s as it is: its value has a line break, which a session cannot restore\n", name)
				continue
			}
			st.Vars[name] = sessionVar{HadBase: set, Base: now, Applied: value}
			records = append(records, name+"="+value)
		case want && value != v.Applied:
			v.Applied = value
			st.Vars[name] = v
			records = append(records, name+"="+value)
		case !want && managed:
			delete(st.Vars, name)
			switch {
			case !set || now != v.Applied:
				fmt.Fprintf(w, "Note: left %s as you set it\n", name)
			case v.HadBase:
				records = append(records, name+"="+v.Base)
			default:
				records = append(records, "-"+name)
			}
		}
	}
	return records
}

// sessionPrompt returns the prompt marker for tools: the newest one and how
// many others, kept to letters, digits, "._+-/" and space so no shell reads
// it as prompt code. It is "" with no tools.
func sessionPrompt(tools []sessionTool) string {
	if len(tools) == 0 {
		return ""
	}
	text := "sciget " + tools[len(tools)-1].Name
	if len(tools) > 1 {
		text += fmt.Sprintf(" +%d", len(tools)-1)
	}
	return strings.Map(func(r rune) rune {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._+-/ ", r)) {
			return r
		}
		return '_'
	}, text)
}

// editSession changes the session in dir: under its edit lock it reads the
// state, lets change edit it and report to its writer, and writes the next
// generation. Reports go to w once the change is published, or at once when
// it changes no tool.
func editSession(dir string, w io.Writer, change func(st *sessionState, w io.Writer) error) error {
	unlock, err := lockEdit(filepath.Join(dir, "edit.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	st, err := readSession(dir)
	if err != nil {
		return err
	}
	before := slices.Clone(st.Tools)
	var report strings.Builder
	if err := change(&st, &report); err != nil {
		return err
	}
	if slices.EqualFunc(before, st.Tools, func(a, b sessionTool) bool { return a.Catalog == b.Catalog && a.Name == b.Name }) {
		_, err := io.WriteString(w, report.String())
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := rebuildSession(dir, &st, self, io.Discard); err != nil {
		return err
	}
	_, err = io.WriteString(w, report.String())
	return err
}

// sessionPrefix starts the name of each session folder this machine makes:
// its host name, since a lock on a shared file system may not be seen from
// other machines.
func sessionPrefix() string {
	host, _ := os.Hostname()
	return strings.Map(func(r rune) rune {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-') {
			return r
		}
		return '_'
	}, host) + "-"
}

// sweepSessions removes this machine's session folders, those starting
// with prefix, that no shell or job holds any more, leaving any less than a
// minute old, which may still be starting.
func sweepSessions(parent, prefix string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := os.Lstat(filepath.Join(parent, e.Name()))
		if err != nil || !strings.HasPrefix(e.Name(), prefix) || !info.IsDir() || !ownedByUser(info) ||
			time.Since(info.ModTime()) < time.Minute {
			continue
		}
		removeUnheld(filepath.Join(parent, e.Name()))
	}
}

// runSession runs the session's shell and returns its status; tests
// replace it.
var runSession = runSessionShell

// startSession opens a host session with names loaded (none is fine) and
// returns when its shell ends, with the shell's status.
func startSession(cfg config, names []string, catalogName string, stderr io.Writer) error {
	if !sessionsSupported {
		return errors.New("host sessions need Linux or macOS")
	}
	parent, err := sessionsDir(cfg)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// Inside a session, the new one starts from a copy of the outer's tools.
	// Its shell's startup files may change their variables again, so each
	// is set again after them, keeping what it held before the session.
	st := sessionState{Vars: map[string]sessionVar{}}
	outer, err := currentSession(cfg)
	if err != nil {
		outer = "" // an ended session: start afresh
	}
	if outer != "" {
		if st, err = readSession(outer); err != nil {
			return err
		}
		st.Serial = 0
		for name, v := range st.Vars {
			v.Applied = "\x00" // no value: env records refuse NUL
			st.Vars[name] = v
		}
	}
	tools, err := prepareTools(cfg, names, catalogName, st.Tools, stderr)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("starting the session: %w", err)
	}
	prefix := sessionPrefix()
	sweepSessions(parent, prefix)
	dir, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return fmt.Errorf("starting the session: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		err = lockShared(lock)
	}
	if err != nil {
		os.RemoveAll(dir)
		return fmt.Errorf("starting the session: %w", err)
	}
	cleanup := func() {
		lock.Close()
		removeUnheld(dir)
	}

	addTools(&st, tools, stderr)
	err = rebuildSession(dir, &st, self, stderr)
	if err == nil {
		err = writeStartupFiles(dir)
	}
	if err != nil {
		cleanup()
		return err
	}
	path, argv, env, note := sessionShellCommand(dir, self, outer)
	if note != "" {
		fmt.Fprintln(stderr, note)
	}
	if path == "" {
		cleanup()
		return errors.New("no shell found for the session: install bash")
	}
	var loaded []string
	for _, t := range st.Tools {
		loaded = append(loaded, t.Name)
	}
	if len(loaded) == 0 {
		loaded = []string{"no tools yet"}
	}
	fmt.Fprintf(stderr, "sciget session: %s. Add more: sciget add <tool/version>. Type exit to return.\n", strings.Join(loaded, ", "))
	err = runSession(path, argv, env, lock)
	cleanup()
	return err
}

// sessionShellCommand returns how to start the user's shell for the
// session in dir: the shell from SHELL when sciget has startup files for
// it, else bash, else sh, with a note when it is not SHELL. outer, when set,
// is the session being nested in, whose commands leave PATH.
func sessionShellCommand(dir, self, outer string) (path string, argv, env []string, note string) {
	var pathEntries []string
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if outer == "" || p != filepath.Join(outer, "current") {
			pathEntries = append(pathEntries, p)
		}
	}
	shell := os.Getenv("SHELL")
	kind := ""
	if filepath.IsAbs(shell) {
		switch filepath.Base(shell) {
		case "bash":
			kind = "bash"
		case "zsh":
			kind = "zsh"
		case "sh", "dash", "ash", "ksh", "ksh93", "mksh", "oksh":
			kind = "sh"
		}
	}
	if kind == "" {
		for _, k := range []string{"bash", "sh"} {
			if p := findExecutable(k, pathEntries); p != "" {
				if shell != "" {
					note = fmt.Sprintf("sciget: sessions do not support %s; starting %s", filepath.Base(shell), k)
				}
				kind, shell = k, p
				break
			}
		}
		if kind == "" {
			return "", nil, nil, ""
		}
	}

	// The session's commands go on PATH after the user's startup files.
	set := map[string]string{
		"PATH":           strings.Join(pathEntries, string(filepath.ListSeparator)),
		"SCIGET_SESSION": dir,
		"SCIGET_SELF":    self,
		"SCIGET_APPLIED": "0",
	}
	// In POSIX mode bash ignores --rcfile.
	drop := []string{"SCIGET_HAD_ZDOTDIR", "SCIGET_ZDOTDIR", "SCIGET_HAD_ENV", "SCIGET_ENV", "POSIXLY_CORRECT"}
	switch kind {
	case "bash":
		argv = []string{shell, "--rcfile", filepath.Join(dir, "bashrc"), "-i"}
	case "zsh":
		argv = []string{shell, "-i"}
		if v, ok := os.LookupEnv("ZDOTDIR"); ok {
			set["SCIGET_HAD_ZDOTDIR"], set["SCIGET_ZDOTDIR"] = "1", v
		}
		set["ZDOTDIR"] = filepath.Join(dir, "zsh")
	case "sh":
		argv = []string{shell, "-i"}
		if v, ok := os.LookupEnv("ENV"); ok {
			// sh expands ENV; the startup file sources it as it is, so the
			// usual $HOME and ~ are expanded here.
			home := os.Getenv("HOME")
			if rest, ok := strings.CutPrefix(v, "~/"); ok {
				v = filepath.Join(home, rest)
			}
			v = strings.NewReplacer("${HOME}", home, "$HOME", home).Replace(v)
			set["SCIGET_HAD_ENV"], set["SCIGET_ENV"] = "1", v
		}
		set["ENV"] = filepath.Join(dir, "shrc")
	}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if _, ok := set[name]; !ok && !slices.Contains(drop, name) {
			env = append(env, kv)
		}
	}
	for name, value := range set {
		env = append(env, name+"="+value)
	}
	return shell, argv, env, note
}

// findExecutable returns the executable file name in the first absolute
// folder of dirs holding one, or "".
func findExecutable(name string, dirs []string) string {
	for _, d := range dirs {
		if !filepath.IsAbs(d) {
			continue
		}
		p := filepath.Join(d, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// writeStartupFiles writes the shells' startup files into dir: each runs
// the user's own first, then sessionShell.
func writeStartupFiles(dir string) error {
	files := map[string]string{
		"bashrc":      bashStartup,
		"zsh/.zshenv": zshEnvStartup,
		"zsh/.zshrc":  zshStartup,
		"shrc":        shStartup,
	}
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("starting the session: %w", err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			return fmt.Errorf("starting the session: %w", err)
		}
	}
	return nil
}

// sessionShell is the fixed shell code every startup file ends with. The
// sciget function runs the binary between two calls of _sciget_sync, which
// applies the env log's records newer than the last it applied, clears the
// shell's command cache and updates the prompt marker. Values reach it only
// as data: the env file and SCIGET_ variables. _sciget_b is "builtin" or
// "command", whichever reaches a builtin in that shell; an export is tried
// in a subshell first, so a readonly variable cannot stop the rest.
const sessionShell = `unalias sciget 2>/dev/null || :
SCIGET_APPLIED=${SCIGET_APPLIED-0}
_sciget_mark=${SCIGET_PROMPT:+"($SCIGET_PROMPT) "}
_sciget_sync() {
	_sciget_status=$?
	_sciget_new=$SCIGET_APPLIED
	if [ -n "${SCIGET_SESSION-}" ] && [ -r "$SCIGET_SESSION/env" ]; then
		while IFS= read -r _sciget_line; do
			_sciget_serial=${_sciget_line%%" "*}
			[ "$_sciget_serial" -gt "$SCIGET_APPLIED" ] 2>/dev/null || continue
			_sciget_rec=${_sciget_line#*" "}
			case $_sciget_rec in
			-*) $_sciget_b unset -v "${_sciget_rec#-}" 2>/dev/null ||
				echo "sciget: could not unset ${_sciget_rec#-}" >&2 ;;
			*)
				if ( $_sciget_b export "$_sciget_rec" ) 2>/dev/null; then
					$_sciget_b export "$_sciget_rec"
				else
					echo "sciget: could not set ${_sciget_rec%%=*}" >&2
				fi ;;
			esac
			_sciget_new=$_sciget_serial
		done < "$SCIGET_SESSION/env"
	fi
	if [ "$_sciget_new" != "$SCIGET_APPLIED" ]; then
		SCIGET_APPLIED=$_sciget_new
		export SCIGET_APPLIED
		hash -r 2>/dev/null || :
	fi
	if [ -n "$_sciget_mark" ]; then
		case ${PS1-} in *"$_sciget_mark"*) PS1=${PS1%%"$_sciget_mark"*}${PS1#*"$_sciget_mark"} ;; esac
	fi
	_sciget_mark=
	if [ -n "${SCIGET_PROMPT-}" ] && [ "${SCIGET_DISABLE_PROMPT-}" != 1 ]; then
		_sciget_mark="($SCIGET_PROMPT) "
		PS1=$_sciget_mark${PS1-}
	fi
	return $_sciget_status
}
sciget() {
	_sciget_sync
	command "$SCIGET_SELF" "$@"
	_sciget_rc=$?
	_sciget_sync
	return $_sciget_rc
}
case ${PATH-} in
"$SCIGET_SESSION/current":*) ;;
*) PATH=$SCIGET_SESSION/current:${PATH-}; export PATH ;;
esac
`

// sessionReady ends every startup file: once the shell is set up it creates
// the file SCIGET_SHELL_READY names, if that does not exist yet, which tells
// the TUI the session started.
const sessionReady = `if [ -n "${SCIGET_SHELL_READY-}" ]; then
	( set -C; : > "$SCIGET_SHELL_READY" ) 2>/dev/null
	unset SCIGET_SHELL_READY
fi
`

const bashStartup = `[ -f "$HOME/.bashrc" ] && . "$HOME/.bashrc"
_sciget_b=builtin
` + sessionShell + `if [[ "$(declare -p PROMPT_COMMAND 2>/dev/null)" == "declare -a"* ]]; then
	PROMPT_COMMAND+=(_sciget_sync)
else
	PROMPT_COMMAND=${PROMPT_COMMAND:+$PROMPT_COMMAND$'\n'}_sciget_sync
fi
_sciget_sync || :
` + sessionReady

// zshEnvStartup puts the user's ZDOTDIR back for their .zshenv, then points
// zsh at the session's .zshrc, which restores it again.
const zshEnvStartup = `if [ -n "${SCIGET_HAD_ZDOTDIR-}" ]; then ZDOTDIR=$SCIGET_ZDOTDIR; else unset ZDOTDIR; fi
[ -f "${ZDOTDIR:-$HOME}/.zshenv" ] && . "${ZDOTDIR:-$HOME}/.zshenv"
_sciget_zdot_set=${ZDOTDIR+1}
_sciget_zdot=${ZDOTDIR-}
ZDOTDIR=$SCIGET_SESSION/zsh
`

const zshStartup = `if [ -n "${_sciget_zdot_set-}" ]; then ZDOTDIR=$_sciget_zdot; else unset ZDOTDIR; fi
unset SCIGET_HAD_ZDOTDIR SCIGET_ZDOTDIR _sciget_zdot_set _sciget_zdot
[ -f "${ZDOTDIR:-$HOME}/.zshrc" ] && . "${ZDOTDIR:-$HOME}/.zshrc"
_sciget_b=builtin
` + sessionShell + `precmd_functions+=(_sciget_sync)
_sciget_sync || :
` + sessionReady

// shStartup restores the user's ENV, so a shell they start inside reads
// their file, not this one, and sources it. sh has no prompt hook: changes
// apply when sciget runs.
const shStartup = `if [ -n "${SCIGET_HAD_ENV-}" ]; then ENV=$SCIGET_ENV; export ENV; else unset ENV; fi
unset SCIGET_HAD_ENV SCIGET_ENV
if [ -n "${ENV-}" ] && [ -f "$ENV" ]; then . "$ENV"; fi
_sciget_b=command
` + sessionShell + `_sciget_sync || :
` + sessionReady
