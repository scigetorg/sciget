package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// moduleEntry is one entry of a module catalog's apps list.
type moduleEntry struct {
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Description string          `json:"description"`
	Categories  []string        `json:"categories"`
	Modules     []string        `json:"modules"`
	GPU         json.RawMessage `json:"gpu"`       // raw, so null and "" are told from absent
	Launchers   json.RawMessage `json:"launchers"` // raw, so null is told from absent
}

// moduleLauncher is a graphical program of a module entry: "exec" is its
// command, split on spaces with no quoting.
type moduleLauncher struct {
	Label string `json:"label"`
	Exec  string `json:"exec"`
}

// execFirst and execArg match the words of a launcher's command: the first
// is a program name (no path, not an option), the rest plain arguments.
var (
	execFirst = regexp.MustCompile(`^[A-Za-z0-9._@:+=][A-Za-z0-9._@:+=-]{0,127}$`)
	execArg   = regexp.MustCompile(`^[A-Za-z0-9._/@:+=-]{1,128}$`)
)

// moduleName matches a module a catalog may ask to load: "/"-separated
// parts of letters, digits and "._+-", each starting with a letter or digit,
// so it can be neither an option nor a modulefile path.
var moduleName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*(/[A-Za-z0-9][A-Za-z0-9._+-]*)*$`)

// parseModuleCatalog returns the entries in data, a module catalog's apps
// list (a JSON array), sorted by name and then by version.
func parseModuleCatalog(data []byte) ([]container, error) {
	var entries []moduleEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, errors.New("the apps list of a module catalog must be a JSON array of entries")
	}
	var cs []container
	seen := map[string]bool{}
	for _, e := range entries {
		// Descriptions are often several lines; find and info show one.
		description := strings.Join(strings.Fields(e.Description), " ")
		c := container{tool: e.Name, version: e.Version, description: description,
			categories: e.Categories, modules: e.Modules}
		// Every string kept is checked here, once, as parseCatalog does.
		texts := slices.Concat([]string{e.Name, e.Version, description}, e.Categories, e.Modules)
		if slices.ContainsFunc(texts, func(s string) bool { return printable(s) != s }) {
			return nil, fmt.Errorf("module entry %q has a control character", printable(c.name()))
		}
		switch {
		case unsafeLayoutValue(e.Name) || unsafeLayoutValue(e.Version):
			return nil, fmt.Errorf("module entry %q needs a name and a version without \"/\", \":\" or \"..\"", c.name())
		case seen[c.name()]:
			return nil, fmt.Errorf("catalog lists %s twice", c.name())
		case len(e.Modules) == 0:
			return nil, fmt.Errorf("module entry %q lists no modules", c.name())
		case e.GPU != nil && (json.Unmarshal(e.GPU, &c.gpu) != nil || c.gpu != "cuda"):
			return nil, fmt.Errorf("module entry %q has a gpu other than \"cuda\"", c.name())
		}
		for _, m := range e.Modules {
			if !moduleName.MatchString(m) {
				return nil, fmt.Errorf("module entry %q has an invalid module name %q", c.name(), m)
			}
		}
		if e.Launchers != nil {
			if err := parseLaunchers(&c, e.Launchers); err != nil {
				return nil, fmt.Errorf("module entry %q: %w", c.name(), err)
			}
		}
		seen[c.name()] = true
		cs = append(cs, c)
	}
	slices.SortFunc(cs, compareContainers)
	return cs, nil
}

// parseLaunchers adds the launchers in raw, a module entry's "launchers"
// value, to c as entries, in catalog order.
func parseLaunchers(c *container, raw json.RawMessage) error {
	var launchers []moduleLauncher
	if json.Unmarshal(raw, &launchers) != nil || len(launchers) == 0 {
		return errors.New("launchers must be a non-empty array of launchers")
	}
	for _, l := range launchers {
		words := strings.Fields(l.Exec)
		switch {
		case l.Label == "" || l.Label != strings.TrimSpace(l.Label) || printable(l.Label) != l.Label:
			return fmt.Errorf("launcher label %q is empty, has spaces at an end or has a control character", printable(l.Label))
		case slices.ContainsFunc(c.entries, func(e entry) bool { return e.label == l.Label }):
			return fmt.Errorf("launcher %q is listed twice", l.Label)
		case printable(l.Exec) != l.Exec:
			return fmt.Errorf("launcher %q has a control character in its exec", l.Label)
		case len(words) == 0 || !execFirst.MatchString(words[0]) || words[0] == "." || words[0] == "..":
			return fmt.Errorf("launcher %q needs an exec that starts with a program name, not a path or an option", l.Label)
		case slices.ContainsFunc(words[1:], func(w string) bool { return !execArg.MatchString(w) }):
			return fmt.Errorf("launcher %q has an exec argument longer than 128 characters or with a character outside letters, digits and \"._/@:+=-\"", l.Label)
		}
		c.entries = append(c.entries, entry{label: l.Label, exec: strings.Join(words, " ")})
	}
	c.graphical = true
	return nil
}

// moduleScript is the bash script runModule runs, with its values as
// arguments, never in the text: $1 the init script, $2 the entry's name,
// $3 the number of modules, then the modules, "--" and the command (none
// for a shell). sciget is $0.
const moduleScript = `_sciget_init=$1 _sciget_label=$2 _sciget_n=$3
shift 3
_sciget_modules=("${@:1:_sciget_n}")
shift "$_sciget_n"
shift
_sciget_cmd=("$@")
# The init script must not see sciget's arguments.
set --
source "$_sciget_init" >&2 || :
if [ "$(type -t module)" != function ]; then
	echo "sciget: $_sciget_init did not set up the module command" >&2
	exit 1
fi
module --force purge >&2 || { echo "sciget: module purge failed" >&2; exit 1; }
# One load per module: Lmod checks every name of a load before any runs,
# and after the purge only the stack module's load makes the rest visible.
# Exact names for these loads only, so the user's own loads are as usual.
for _sciget_m in "${_sciget_modules[@]}"; do
	LMOD_EXACT_MATCH=yes module load "$_sciget_m" >&2 ||
		{ echo "sciget: module load $_sciget_m failed" >&2; exit 1; }
done
for _sciget_m in "${_sciget_modules[@]}"; do
	module is-loaded "$_sciget_m" >&2 || { echo "sciget: module $_sciget_m did not load" >&2; exit 1; }
done
if [ ${#_sciget_cmd[@]} -gt 0 ]; then
	exec -- "${_sciget_cmd[@]}" || exit "$?"
fi
# The shell needs module and the functions it calls.
while IFS=' ' read -r _ _ _sciget_f; do export -f -- "$_sciget_f"; done < <(declare -F)
unset PROMPT_COMMAND
export SCIGET_ENTRY="$_sciget_label"
export PS1='[$SCIGET_ENTRY] \w\$ '
exec "$BASH" --noprofile --norc -i
`

// runModule hands over to bash, which loads c's modules (c is a module
// catalog's entry) and runs command, or opens a shell when there is none.
// With dryRun it prints the command line to w instead.
func runModule(cfg config, w io.Writer, c container, command []string, dryRun bool) error {
	if c.gpu != "" && c.otherMachine {
		return fmt.Errorf("%s needs an NVIDIA GPU (cuda), and none was found on this machine", c.name())
	}
	switch problem := initProblem(cfg, c.init); problem {
	case "":
	case "not found":
		return fmt.Errorf("init script not found: %s; nothing to run until it is mounted", c.init)
	case "not under lmod_init_roots":
		return fmt.Errorf("init %s of catalog %s is not under lmod_init_roots; to trust it, add its folder to that setting",
			c.init, c.catalog)
	case "not a file":
		return fmt.Errorf("init %s of catalog %s is not a file", c.init, c.catalog)
	default:
		return fmt.Errorf("init %s of catalog %s: %s", c.init, c.catalog, problem)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		return errors.New("bash not found; module catalogs need bash")
	}
	argv := []string{bash, "--noprofile", "--norc", "-c", moduleScript, "sciget", c.init, c.name(), strconv.Itoa(len(c.modules))}
	argv = append(append(append(argv, c.modules...), "--"), command...)
	if dryRun {
		_, err := fmt.Fprintln(w, shellJoin(argv))
		return err
	}
	return runApptainer(bash, argv, moduleEnv(os.Environ()))
}

// initProblem says briefly why the init script at path cannot be run, or
// "" when it can: runModule, info and the TUI all use it.
func initProblem(cfg config, path string) string {
	roots, err := cfg.getList("lmod_init_roots")
	if err != nil {
		return err.Error()
	}
	if !slices.ContainsFunc(roots, func(root string) bool { return underRoot(path, root) }) {
		return "not under lmod_init_roots"
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "not found"
	case err != nil:
		return err.Error()
	case !info.Mode().IsRegular():
		return "not a file"
	}
	return ""
}

// loadLine returns the shell line that loads c's modules, as a user would
// type it: one load per module, as the run does.
func loadLine(c container) string {
	line := shellJoin([]string{"source", c.init})
	for _, m := range c.modules {
		line += " && " + shellJoin([]string{"module", "load", m})
	}
	return line
}

// underRoot reports whether p is root or inside it, comparing whole path
// elements as text; symlinks are not resolved.
func underRoot(p, root string) bool {
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/")
}

// moduleEnv returns env without the variables that would run code as bash
// starts, before the script, or change how it parses: BASH_ENV, ENV,
// exported functions, shell options, CDPATH and POSIXLY_CORRECT.
func moduleEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains([]string{"BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS", "CDPATH", "POSIXLY_CORRECT"}, name) ||
			strings.HasPrefix(name, "BASH_FUNC_")
	})
}
