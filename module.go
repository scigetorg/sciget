package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// moduleCommands returns the names c's module wraps, sorted: the list's
// Found names not in excludes, and its Kept names. It also returns the names
// skipped because validCommandName refuses them.
func moduleCommands(list commandList, excludes []string) (names, skipped []string) {
	candidates := slices.Clone(list.Kept)
	for _, name := range list.Found {
		if !slices.Contains(excludes, name) {
			candidates = append(candidates, name)
		}
	}
	for _, name := range candidates {
		if validCommandName(name) {
			names = append(names, name)
		} else {
			skipped = append(skipped, name)
		}
	}
	slices.Sort(names)
	slices.Sort(skipped)
	return slices.Compact(names), slices.Compact(skipped)
}

// validCommandName reports whether name may become a wrapper: letters,
// digits, ".", "_", "+" and "-", not starting with "." or "-". A wrapper's
// name is a file name and goes into a shell script and a modulefile.
func validCommandName(name string) bool {
	if name == "" || name[0] == '.' || name[0] == '-' {
		return false
	}
	for _, r := range name {
		if !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("._+-", r)) {
			return false
		}
	}
	return true
}

// moduleInfo is what writeModule reports: the commands wrapped and anything
// it skipped.
type moduleInfo struct {
	commands []string
	skipped  []string // command names and settings left out, each described
}

// writeModule writes c's module, <module_dir>/<catalog>/<tool>/<version>.lua,
// and a wrapper for each command in the build's own folder,
// <module_dir>/.wrappers/<catalog>/<tool>/<version>/<date>/. It first
// deletes the folders of every build of that version, so no earlier wrapper
// is left.
func writeModule(cfg config, c container, list commandList) (moduleInfo, error) {
	moduleDir, _, err := cfg.get("module_dir")
	if err != nil {
		return moduleInfo{}, err
	}
	sciget, _, err := cfg.get("module_sciget")
	if err != nil {
		return moduleInfo{}, err
	}
	excludes, err := cfg.getList("finder_excludes")
	if err != nil {
		return moduleInfo{}, err
	}
	for _, value := range []string{c.catalog, c.tool, c.version, c.buildDate} {
		if unsafeLayoutValue(value) {
			return moduleInfo{}, fmt.Errorf("catalog entry %q has an unsafe module path value %q", c.name(), value)
		}
	}
	var info moduleInfo
	names, skipped := moduleCommands(list, excludes)
	info.commands = names
	for _, name := range skipped {
		info.skipped = append(info.skipped, fmt.Sprintf("command %q: not a safe command name", printable(name)))
	}

	path, wrapperDir := modulePaths(moduleDir, c)
	if err := os.RemoveAll(filepath.Dir(wrapperDir)); err != nil {
		return moduleInfo{}, fmt.Errorf("writing the module for %s: %w", c.name(), err)
	}
	if err := os.MkdirAll(wrapperDir, 0o755); err != nil {
		return moduleInfo{}, fmt.Errorf("writing the module for %s: %w", c.name(), err)
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(wrapperDir, name), []byte(wrapperScript(sciget, c, name)), 0o755); err != nil {
			return moduleInfo{}, fmt.Errorf("writing the module for %s: %w", c.name(), err)
		}
	}

	var b strings.Builder
	b.WriteString("-- Written by sciget install, which rewrites it.\n")
	fmt.Fprintf(&b, "help(%s)\n", luaString(list.Help))
	fmt.Fprintf(&b, "whatis(%s)\n", luaString("Container: "+c.fileName()))
	fmt.Fprintf(&b, "whatis(%s)\n", luaString("Commands: "+strings.Join(names, " ")))
	fmt.Fprintf(&b, "prepend_path(\"PATH\", %s)\n", luaString(wrapperDir))
	settings, skippedSettings := hostSettings(list)
	info.skipped = append(info.skipped, skippedSettings...)
	for _, setting := range settings {
		name, value, _ := strings.Cut(setting, "=")
		fmt.Fprintf(&b, "setenv(%s, %s)\n", luaString(name), luaString(value))
	}

	if err := writeFileAtomic(path, b.String()); err != nil {
		return moduleInfo{}, fmt.Errorf("writing the module for %s: %w", c.name(), err)
	}
	return info, nil
}

// wrapperScript returns the script that runs command in c through sciget,
// the binary at sciget.
func wrapperScript(sciget string, c container, command string) string {
	return "#!/bin/sh\nexec " + shellJoin([]string{sciget, "apptainer", "exec", "--catalog", c.catalog, "--", c.name(), command}) + ` "$@"` + "\n"
}

// hostSettings returns the list's settings that may be set on the host, as
// NAME=value with BASEPATH removed, and the others, each described.
func hostSettings(list commandList) (settings, skipped []string) {
	for _, setting := range list.Env {
		name, value, _ := strings.Cut(setting, "=")
		switch {
		case checkEnvName(name) != nil:
			skipped = append(skipped, fmt.Sprintf("setting %q: not a variable name", printable(name)))
		case reservedEnvName(name):
			skipped = append(skipped, fmt.Sprintf("setting %q: reserved on the host", printable(name)))
		default:
			// BASEPATH stands for the container's root, so without it the
			// value is the path inside the container, which its commands see.
			settings = append(settings, name+"="+strings.ReplaceAll(value, "BASEPATH", ""))
		}
	}
	return settings, skipped
}

// reservedEnvName reports whether name, in any case, is a host variable
// that a container's settings must not change when its module is loaded:
// one that decides which programs or libraries run, how shells and tools
// start, or the user's identity, terminal, display, network or files.
func reservedEnvName(name string) bool {
	// Any case, since zsh ties lowercase path to PATH.
	name = strings.ToUpper(name)
	return slices.Contains(reservedEnvNames, name) ||
		slices.ContainsFunc(reservedEnvPrefixes, func(p string) bool { return strings.HasPrefix(name, p) }) ||
		slices.ContainsFunc(reservedEnvSuffixes, func(s string) bool { return strings.HasSuffix(name, s) })
}

// reservedEnvNames, reservedEnvPrefixes and reservedEnvSuffixes are the
// names reservedEnvName refuses, in capitals. Every name ending in PATH is
// a search path, so the suffix covers PATH, MANPATH, MODULEPATH and the like.
// Shells evaluate some special variables' values as code (RANDOM, SECONDS)
// and run zsh's *_functions hook arrays.
var (
	reservedEnvNames = []string{
		"ENV", "HOME", "SHELL", "USER", "LOGNAME", "TERM", "IFS", "PWD", "OLDPWD", "SHLVL",
		"PS0", "PS1", "PS2", "PS3", "PS4", "PSVAR", "WATCH", "PROMPT", "PROMPT2", "PROMPT3", "PROMPT4",
		"RPS1", "RPS2", "RPROMPT", "RPROMPT2", "SPROMPT", "PROMPT_COMMAND",
		"INPUTRC", "HISTFILE", "HISTCONTROL", "HISTIGNORE", "FCEDIT", "TMOUT",
		"PAGER", "MANPAGER", "EDITOR", "VISUAL", "MAIL", "GLOBIGNORE", "EXECIGNORE", "FIGNORE",
		"HOSTALIASES", "SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "AWS_CA_BUNDLE",
		"GLIBC_TUNABLES", "GNUPGHOME", "MAKEFLAGS",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"TMPDIR", "TMP", "TEMP", "TEMPDIR", "DISPLAY", "XAUTHORITY",
		"RANDOM", "SRANDOM", "SECONDS", "LINENO", "OPTIND", "OPTARG", "HISTCMD", "COLUMNS", "LINES",
		"MAILCHECK", "PPID", "UID", "EUID", "SHELLOPTS", "POSIXLY_CORRECT",
	}
	reservedEnvPrefixes = []string{
		"LD_", "DYLD_", "LMOD_", "SCIGET_", "__SCIGET_", "_SCIGET", "APPTAINER", "SINGULARITY",
		"BASH", "ZSH_", "ZDOT", "GIT_", "SSH_", "LESS", "PYTHON", "PERL", "RUBY", "NODE_", "JAVA_", "_JAVA_",
		"XDG_", "PIP_", "NPM_CONFIG_",
	}
	reservedEnvSuffixes = []string{"PATH", "_OPTIONS", "_PRELOAD", "_ASKPASS", "_EDITOR", "_PAGER", "_FUNCTIONS"}
)

// modulePaths returns c's modulefile and its build's wrapper folder in
// moduleDir. c's values must be safe path elements.
func modulePaths(moduleDir string, c container) (file, wrappers string) {
	return filepath.Join(moduleDir, c.catalog, c.tool, c.version+".lua"),
		filepath.Join(moduleDir, ".wrappers", c.catalog, c.tool, c.version, c.buildDate)
}

// outdatedModules returns the containers, shadowed or not, whose module
// sciget wrote from another build than the catalog's.
func outdatedModules(cfg config) ([]container, error) {
	moduleDir, _, err := cfg.get("module_dir")
	if err != nil {
		return nil, err
	}
	containers, err := readContainers("")
	if err != nil {
		return nil, err
	}
	var outdated []container
	for _, c := range containers {
		if slices.ContainsFunc([]string{c.catalog, c.tool, c.version, c.buildDate}, unsafeLayoutValue) {
			continue
		}
		file, wrappers := modulePaths(moduleDir, c)
		if _, err := os.Stat(file); err != nil {
			continue
		}
		if _, err := os.Stat(wrappers); err != nil {
			outdated = append(outdated, c)
		}
	}
	return outdated, nil
}

// writeFileAtomic writes content to a temporary file beside path and renames
// it into place, so a reader sees the old file or the new, never part of one.
func writeFileAtomic(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(f.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// luaString returns s as a double-quoted Lua string literal. Backslash and
// quote are escaped, and every control byte is written as a decimal escape,
// so no value can end the string or the line.
func luaString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' || c == '"':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, "\\%03d", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}
