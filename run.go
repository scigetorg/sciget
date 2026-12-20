package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
)

// runApptainer hands over to Apptainer, or to bash for a module catalog,
// and can be replaced by tests.
var runApptainer = execApptainer

// location is where a container was found: its path, the catalog whose
// share holds it ("" when it is in the store), and whether it is another
// build than the catalog's, usually an older one, with that build's date.
type location struct {
	path      string
	share     string
	older     bool
	buildDate string // set only when older
}

// notOnMachineError identifies a known container missing from local storage.
// catalog, when set, is the --catalog given, which the suggested pull repeats.
type notOnMachineError struct{ name, catalog string }

func (e notOnMachineError) Error() string {
	pull := []string{"sciget", "pull", e.name}
	if e.catalog != "" {
		pull = []string{"sciget", "pull", "--catalog", e.catalog, e.name}
	}
	// Quoted, because the name comes from a catalog and the line is
	// meant to be pasted into a shell.
	return e.name + " is not on this machine; to download it, run: " + shellJoin(pull) +
		", or let sciget download when needed: sciget config set auto_pull true"
}

// unsafeLayoutValue reports whether v cannot fill a layout: it is empty,
// could name another directory or vanish from a path ("."), or would split
// a PATH entry (":").
func unsafeLayoutValue(v string) bool {
	return v == "" || v == "." || strings.Contains(v, "..") || strings.ContainsAny(v, "/:\x00"+string(filepath.Separator))
}

// layoutPath fills a validated layout with safe container values.
func layoutPath(layout string, c container) (string, error) {
	if err := checkLayout(layout); err != nil {
		return "", fmt.Errorf("container %q has an invalid layout: %w", c.name(), err)
	}
	for _, value := range []string{c.tool, c.version, c.buildDate} {
		if unsafeLayoutValue(value) {
			return "", fmt.Errorf("catalog entry %q has an unsafe layout value %q", c.name(), value)
		}
	}
	path := strings.NewReplacer("{tool}", c.tool, "{version}", c.version, "{date}", c.buildDate).Replace(layout)
	if !filepath.IsLocal(path) {
		return "", fmt.Errorf("catalog entry %q has an unsafe container path", c.name())
	}
	return filepath.FromSlash(path), nil
}

// locate searches the winner's catalog share, then the store cfg names,
// for c's build. Failing that, it searches both for another build of c's
// tool and version, so a catalog refresh never stops a container on the
// machine from running.
func locate(cfg config, c container) (location, error) {
	_, catalogs, err := readCatalogs()
	if err != nil {
		return location{}, err
	}
	var share catalog
	var shareLayout string
	if i := findCatalog(catalogs, c.catalog); i >= 0 && catalogs[i].Dir != "" {
		share = catalogs[i]
		shareLayout = share.Layout
		if shareLayout == "" {
			// A share is laid out by its publisher, so the user's
			// container_layout does not apply.
			if shareLayout, err = defaultValue("container_layout"); err != nil {
				return location{}, err
			}
		}
		path, err := findContainer(share.Dir, shareLayout, c)
		if err != nil {
			return location{}, err
		}
		if path != "" {
			return location{path: path, share: share.Name}, nil
		}
	}
	// The store is resolved only after the share misses, so a share hit
	// works even when the store's default cannot be expanded.
	dir, _, err := cfg.get("container_dir")
	if err != nil {
		return location{}, err
	}
	layout, _, err := cfg.get("container_layout")
	if err != nil {
		return location{}, err
	}
	path, err := findContainer(dir, layout, c)
	if err != nil {
		return location{}, err
	}
	if path != "" {
		return location{path: path}, nil
	}
	if share.Dir != "" {
		path, date, err := otherBuild(share.Dir, shareLayout, c)
		if err != nil {
			return location{}, err
		}
		if path != "" {
			return location{path: path, share: share.Name, older: true, buildDate: date}, nil
		}
	}
	path, date, err := otherBuild(dir, layout, c)
	if err != nil {
		return location{}, err
	}
	if path != "" {
		return location{path: path, older: true, buildDate: date}, nil
	}
	return location{}, notOnMachineError{name: c.name()}
}

// otherBuild returns the path and build date of the newest build of c's
// tool and version in dir other than c's own, or "" if there is none. A
// build date is eight digits.
func otherBuild(dir, layout string, c container) (path, date string, err error) {
	if _, err := layoutPath(layout, c); err != nil {
		return "", "", err
	}
	// The layout is escaped first: its own characters are literal too.
	pattern := strings.NewReplacer("{tool}", globEscape(c.tool), "{version}", globEscape(c.version),
		"{date}", strings.Repeat("[0-9]", 8)).Replace(globEscape(layout))
	matches, err := filepath.Glob(filepath.Join(globEscape(dir), filepath.FromSlash(pattern)))
	if err != nil {
		return "", "", fmt.Errorf("locating %s: %w", c.name(), err)
	}
	best, bestDate := "", ""
	for _, match := range matches {
		// Each eight characters of the match is tried as the date, and kept
		// only if the layout gives back the match, so a layout that names
		// the date twice must have the same date in both places.
		for i := 0; i+8 <= len(match); i++ {
			other := c
			other.buildDate = match[i : i+8]
			relative, err := layoutPath(layout, other)
			if err != nil || filepath.Join(dir, relative) != match || other.buildDate <= bestDate {
				continue
			}
			path, err := findContainer(dir, layout, other)
			if err != nil {
				return "", "", err
			}
			if path != "" {
				best, bestDate = path, other.buildDate
			}
		}
	}
	return best, bestDate, nil
}

// globEscape escapes the characters filepath.Glob treats as special.
func globEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(s)
}

// findContainer returns c's path in dir, or "" if no regular file or
// directory is there.
func findContainer(dir, layout string, c container) (string, error) {
	relative, err := layoutPath(layout, c)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, relative)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("locating %s: %w", c.name(), err)
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return "", nil
	}
	return path, nil
}

// execApptainer replaces sciget with the program at path: Apptainer, or
// bash for a module catalog. It returns only on failure.
func execApptainer(path string, args, env []string) error {
	if err := syscall.Exec(path, args, env); err != nil {
		return fmt.Errorf("running %s: %w", filepath.Base(path), err)
	}
	return nil
}

// launchSettings holds the config values that shape an Apptainer command
// line.
type launchSettings struct {
	apptainer     string   // apptainer_path, as configured
	global        []string // apptainer_global_args
	verbArgs      []string // apptainer_exec_args or apptainer_shell_args
	extra         []string // apptainer_extra_args
	catalog       []string // the container's apptainer_args, if use_catalog_args
	passEnv       []string // apptainer_pass_env
	xauthorityVar string
	tmpVars       []string
	tmpTarget     string
}

// readLaunchSettings reads the settings for running c with verb.
func readLaunchSettings(cfg config, verb string, c container) (launchSettings, error) {
	var s launchSettings
	var err error
	if s.apptainer, _, err = cfg.get("apptainer_path"); err != nil {
		return s, err
	}
	for name, list := range map[string]*[]string{
		"apptainer_global_args":       &s.global,
		"apptainer_" + verb + "_args": &s.verbArgs,
		"apptainer_extra_args":        &s.extra,
		"apptainer_pass_env":          &s.passEnv,
		"tmp_vars":                    &s.tmpVars,
	} {
		if *list, err = cfg.getList(name); err != nil {
			return s, err
		}
	}
	if s.xauthorityVar, _, err = cfg.get("xauthority_var"); err != nil {
		return s, err
	}
	if s.tmpTarget, _, err = cfg.get("tmp_target"); err != nil {
		return s, err
	}
	useCatalog, err := cfg.getBool("use_catalog_args")
	if err != nil {
		return s, err
	}
	if useCatalog {
		s.catalog = c.apptainerArgs
		s.passEnv = mergeUnique(s.passEnv, allowedCatalogPassEnv(c.passEnv))
	} else {
		s.passEnv = mergeUnique(s.passEnv)
	}
	return s, nil
}

// mergeUnique returns a new slice with the elements of lists in first-seen
// order, with duplicates removed. It returns nil when lists hold no elements
// and never mutates its inputs.
func mergeUnique(lists ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, list := range lists {
		for _, item := range list {
			if !seen[item] {
				seen[item] = true
				out = append(out, item)
			}
		}
	}
	return out
}

// allowedCatalogPassEnv splits names from a catalog's passEnv or pass_env into
// those sciget will forward through --cleanenv and those it skips, each
// deduplicated in first-seen order. Reserved host/runtime variables and
// credential-like names are skipped so a catalog cannot inject runtime hooks
// or accidentally leak secrets into --env.
func splitCatalogPassEnv(names []string) (allowed, skipped []string) {
	for _, name := range mergeUnique(names) {
		if catalogPassEnvAllowed(name) {
			allowed = append(allowed, name)
		} else {
			skipped = append(skipped, name)
		}
	}
	return allowed, skipped
}

// allowedCatalogPassEnv returns the names from a catalog's passEnv or
// pass_env that sciget will forward through --cleanenv, deduplicated in order.
func allowedCatalogPassEnv(names []string) []string {
	allowed, _ := splitCatalogPassEnv(names)
	return allowed
}

// catalogPassEnvAllowed reports whether name may be forwarded from catalog
// metadata (catalog.json passEnv or apps.json pass_env). checkEnvName is
// re-checked here as defense in depth for cached or synthetic containers.
func catalogPassEnvAllowed(name string) bool {
	return checkEnvName(name) == nil && !reservedCatalogEnvName(name) && !secretEnvName(name)
}

// reservedCatalogEnvName reports whether name is a host or language-runtime
// variable that catalog metadata must not forward into containers.
func reservedCatalogEnvName(name string) bool {
	upper := strings.ToUpper(name)
	return reservedEnvName(name) ||
		slices.Contains(reservedCatalogEnvNames, upper) ||
		slices.ContainsFunc(reservedCatalogEnvPrefixes, func(p string) bool { return strings.HasPrefix(upper, p) })
}

var (
	reservedCatalogEnvNames    = []string{"R_HOME", "R_DEFAULT_PACKAGES"}
	reservedCatalogEnvPrefixes = []string{"R_LIBS", "R_PROFILE", "R_ENVIRON"}
)

// secretEnvName reports whether name looks like a credential or secret
// variable that catalog metadata should not forward via --env. File-path
// selectors such as PGPASSFILE are intentionally not matched.
func secretEnvName(name string) bool {
	upper := strings.ToUpper(name)
	if slices.Contains(secretEnvExact, upper) {
		return true
	}
	if slices.ContainsFunc(secretEnvSuffixes, func(s string) bool { return strings.HasSuffix(upper, s) }) {
		return true
	}
	if slices.ContainsFunc(secretEnvAnchoredSuffixes, func(s string) bool {
		return upper == s || strings.HasSuffix(upper, "_"+s)
	}) {
		return true
	}
	for _, word := range strings.Split(upper, "_") {
		if slices.Contains(secretEnvWords, word) {
			return true
		}
	}
	return false
}

var (
	secretEnvExact = []string{
		"PGPASSWORD", "MYSQL_PWD", "KUBECONFIG", "NETRC",
		"KRB5CCNAME", "GOOGLE_APPLICATION_CREDENTIALS",
	}
	secretEnvSuffixes = []string{
		"PASSWORD", "PASSWD", "PASSPHRASE", "SECRET", "SECRETS",
		"TOKEN", "TOKENS", "APIKEY", "CREDENTIAL", "CREDENTIALS",
	}
	secretEnvAnchoredSuffixes = []string{
		"PASS", "PWD", "DATABASE_URL", "DATABASE_URI",
		"CONNECTION_STRING", "CONN_STRING", "DSN",
		"API_KEY", "ACCESS_KEY", "ACCESS_KEY_ID", "SECRET_KEY", "PRIVATE_KEY",
		"SIGNING_KEY", "ENCRYPTION_KEY", "AUTH_KEY", "SESSION_KEY",
		"COOKIE", "BEARER", "PAT",
	}
	secretEnvWords = []string{
		"PASSWORD", "PASSWD", "PASSPHRASE", "SECRET", "SECRETS",
		"TOKEN", "TOKENS", "APIKEY", "CREDENTIAL", "CREDENTIALS",
		"COOKIE", "BEARER", "AUTHORIZATION", "PAT",
	}
)

// apptainerArgs builds argv for running image with verb: the binary as
// configured, global arguments, the verb, its arguments with placeholders
// expanded, extra and catalog arguments, the image and, for exec, the
// command.
func apptainerArgs(s launchSettings, verb, image string, command []string) ([]string, error) {
	args := append([]string{s.apptainer}, s.global...)
	args = append(args, verb)
	for _, arg := range s.verbArgs {
		if expand, ok := placeholderArgs[arg]; ok {
			expanded, err := expand(s)
			if err != nil {
				return nil, err
			}
			args = append(args, expanded...)
			continue
		}
		args = append(args, arg)
	}
	args = append(args, s.extra...)
	args = append(args, s.catalog...)
	args = append(args, image)
	if verb == "exec" {
		args = append(args, command...)
	}
	return args, nil
}

// placeholderArgs maps each placeholder a verb argument may be to the
// arguments it expands to at run time.
var placeholderArgs = map[string]func(launchSettings) ([]string, error){
	"{env}":        envArgs,
	"{xauthority}": xauthorityArgs,
	"{tmp}":        tmpArgs,
	"{pwd}":        pwdArgs,
}

// envArgs passes each non-empty variable in passEnv through --cleanenv.
func envArgs(s launchSettings) ([]string, error) {
	var args []string
	seen := map[string]bool{}
	for _, name := range s.passEnv {
		if seen[name] {
			continue
		}
		seen[name] = true
		value := os.Getenv(name)
		if value == "" {
			continue
		}
		if err := checkEnvValue(name, value); err != nil {
			return nil, err
		}
		args = append(args, "--env", name+"="+value)
	}
	return args, nil
}

// xauthorityArgs binds the X authority file read-only and passes its path,
// if the variable names a regular file.
func xauthorityArgs(s launchSettings) ([]string, error) {
	path := os.Getenv(s.xauthorityVar)
	if path == "" {
		return nil, nil
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	if err := checkEnvValue(s.xauthorityVar, path); err != nil {
		return nil, err
	}
	if err := checkBindPath(s.xauthorityVar, path); err != nil {
		return nil, err
	}
	return []string{"--bind", path + ":" + path + ":ro", "--env", s.xauthorityVar + "=" + path}, nil
}

// tmpArgs binds the directory named by the last non-empty variable in
// tmpVars to tmpTarget.
func tmpArgs(s launchSettings) ([]string, error) {
	var name, dir string
	for _, v := range s.tmpVars {
		if value := os.Getenv(v); value != "" {
			name, dir = v, value
		}
	}
	if dir == "" {
		return nil, nil
	}
	if err := checkBindPath(name, dir); err != nil {
		return nil, err
	}
	return []string{"--bind", dir + ":" + s.tmpTarget}, nil
}

// pwdArgs starts the container in the physical working directory.
func pwdArgs(launchSettings) ([]string, error) {
	dir, err := os.Getwd()
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return nil, fmt.Errorf("finding the current directory: %w", err)
	}
	return []string{"--pwd", dir}, nil
}

// checkEnvValue rejects a value Apptainer would misread in --env (it splits
// on commas and evaluates the value in the container) or that contains line
// breaks or control characters.
func checkEnvValue(name, value string) error {
	if i := strings.IndexAny(value, ",$`\\\""); i >= 0 {
		return fmt.Errorf("cannot pass %s to the container: its value contains %q", name, value[i:i+1])
	}
	if printable(value) != value {
		return fmt.Errorf("cannot pass %s to the container: its value has a control character", name)
	}
	return nil
}

// checkBindPath rejects a path Apptainer would misread in --bind.
func checkBindPath(name, path string) error {
	if i := strings.IndexAny(path, bindSeparators); i >= 0 {
		return fmt.Errorf("cannot bind %s into the container: its value contains %q", name, path[i:i+1])
	}
	return nil
}

// shellJoin quotes args for a POSIX shell and joins them, so the line can
// be pasted and run.
func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = arg
		if arg == "" || strings.ContainsFunc(arg, needsQuoting) {
			quoted[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
		}
	}
	return strings.Join(quoted, " ")
}

// needsQuoting reports whether r is outside the characters a shell word
// may hold bare.
func needsQuoting(r rune) bool {
	return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' ||
		strings.ContainsRune("_@%+=:,./-", r))
}

func newApptainerCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "apptainer",
		Short:  "Run containers with Apptainer",
		Hidden: true,
		Args:   noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(newApptainerVerbCommand("exec"), newApptainerVerbCommand("shell"))
	return cmd
}

// newApptainerVerbCommand builds an exec or shell command with shared launch
// checks: the public "sciget exec" and the hidden "sciget apptainer
// exec|shell" that scicontainers' launchers call.
func newApptainerVerbCommand(verb string) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:               verb + " <tool/version>",
		Short:             "Open a shell in a container, or with modules loaded",
		Args:              exactArgs(1),
		ValidArgsFunction: completeContainerNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runContainerVerb(cmd, verb, args, dryRun, false)
		},
	}
	if verb == "exec" {
		cmd.Use += " <command> [args...]"
		cmd.Short = "Run a command in a container, or with modules loaded"
		cmd.Args = func(cmd *cobra.Command, args []string) error {
			if err := cobra.MinimumNArgs(2)(cmd, args); err != nil {
				return usageError{err.Error()}
			}
			return nil
		}
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the command sciget would run instead of running it")
	addCatalogFlag(cmd)
	cmd.Flags().SetInterspersed(false)
	return cmd
}

// runContainerVerb runs verb (exec or shell) for args[0], a container or,
// unless containerOnly, a module entry, with the rest of args as the
// command; with dryRun it prints the command line instead. cmd's --catalog
// picks the catalog.
func runContainerVerb(cmd *cobra.Command, verb string, args []string, dryRun, containerOnly bool) error {
	catalogName, err := catalogFlag(cmd)
	if err != nil {
		return err
	}
	containers, err := readContainers(catalogName)
	if err != nil {
		return err
	}
	c, err := lookupContainer(containers, args[0], catalogName)
	if err != nil {
		return err
	}
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	if len(c.modules) > 0 && containerOnly {
		return fmt.Errorf("%s in catalog %s is a module, not a container; open it with: %s",
			c.name(), c.catalog, shellJoin([]string{"sciget", "shell", "--catalog", c.catalog, c.name()}))
	}
	if len(c.modules) > 0 {
		return runModule(cfg, cmd.OutOrStdout(), c, args[1:], dryRun)
	}
	loc, err := locate(cfg, c)
	var missing notOnMachineError
	// With no mirrors, pullOnRun only explains, so a dry run shows it too.
	if errors.As(err, &missing) && (!dryRun || len(c.mirrors) == 0) {
		stderr := cmd.ErrOrStderr()
		loc, err = pullOnRun(cfg, c, os.Stdin, stderr, isTerminal(os.Stdin) && isTerminal(stderr))
	}
	if errors.As(err, &missing) {
		missing.catalog = catalogName
		return missing
	}
	if err != nil {
		return err
	}
	settings, err := readLaunchSettings(cfg, verb, c)
	if err != nil {
		return err
	}
	path, err := exec.LookPath(settings.apptainer)
	if err != nil {
		return fmt.Errorf("apptainer not found: %q; install Apptainer or set apptainer_path", settings.apptainer)
	}
	argv, err := apptainerArgs(settings, verb, loc.path, args[1:])
	if err != nil {
		return err
	}
	if verb == "shell" && !setsPrompt(argv) {
		// Before the image, which is a shell's last argument.
		argv = slices.Insert(argv, len(argv)-1, "--env", "PS1="+containerPrompt(c))
	}
	if dryRun {
		// The resolved path, so the printed line runs the same binary.
		line := shellJoin(append([]string{path}, argv[1:]...))
		_, err := fmt.Fprintln(cmd.OutOrStdout(), line)
		return err
	}
	if stderr := cmd.ErrOrStderr(); verb == "shell" && isTerminal(stderr) {
		fmt.Fprintln(stderr, shellBanner(c, loc))
	}
	return runApptainer(path, argv, os.Environ())
}

// containerPrompt returns the prompt of a shell in c: "[tool/version]
// Apptainer> ", with tool and version reduced to characters no shell
// expands.
func containerPrompt(c container) string {
	return "[" + promptToken(c.tool) + "/" + promptToken(c.version) + "] Apptainer> "
}

// promptToken returns s with each character outside [A-Za-z0-9._+-]
// replaced by "_", cut to 32 bytes.
func promptToken(s string) string {
	s = strings.Map(func(r rune) rune {
		if 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("._+-", r) {
			return r
		}
		return '_'
	}, s)
	return s[:min(len(s), 32)]
}

// setsPrompt reports whether the caller's environment or argv, an
// Apptainer command line, already sets the container's PS1: through
// APPTAINERENV_PS1 or SINGULARITYENV_PS1, an --env value, or an env file.
func setsPrompt(argv []string) bool {
	for _, name := range []string{"APPTAINERENV_PS1", "SINGULARITYENV_PS1"} {
		if _, ok := os.LookupEnv(name); ok {
			return true
		}
	}
	for i, arg := range argv {
		value, isFile := "", false
		switch {
		case (arg == "--env" || arg == "-e") && i+1 < len(argv):
			value = argv[i+1]
		case strings.HasPrefix(arg, "--env="):
			value = strings.TrimPrefix(arg, "--env=")
		case arg == "--env-file" || strings.HasPrefix(arg, "--env-file="):
			isFile = true
		}
		// An env file can set anything; leave the prompt to it.
		if isFile || strings.HasPrefix(value, "PS1=") || strings.Contains(value, ",PS1=") {
			return true
		}
	}
	return false
}

// shellBanner is the line a container shell prints first: the container,
// the image file of the build that runs, and the share that holds it.
func shellBanner(c container, loc location) string {
	where := c.fileName()
	if loc.older {
		where = c.image + "_" + loc.buildDate
	}
	if loc.share != "" {
		where += ", " + loc.share + " share"
	}
	return fmt.Sprintf("sciget: container shell in %s (%s). Type exit to return.", printable(c.name()), printable(where))
}

// completeContainerNames suggests names only for the first argument.
func completeContainerNames(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeUsedNames(cmd, toComplete, false)
}

// completeUsedNames suggests names from the catalogs cmd uses; with
// imagesOnly, only containers, for pull and install, which refuse module
// entries.
func completeUsedNames(cmd *cobra.Command, toComplete string, imagesOnly bool) ([]string, cobra.ShellCompDirective) {
	catalogName, err := catalogFlag(cmd)
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	containers, err := readContainers(catalogName)
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	if imagesOnly {
		containers = slices.DeleteFunc(containers, func(c container) bool { return len(c.modules) > 0 })
	}
	return completeNames(containers, toComplete, false)
}
