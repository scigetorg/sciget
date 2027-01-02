package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode"
)

// container is one row of the catalog: a single container file, which may
// back several catalog entries (a command-line entry and its graphical
// ones).
type container struct {
	tool          string // "fsl"
	version       string // "6.0.3", the software's own version
	image         string // "fsl_6.0.3"
	buildDate     string // "20200905"
	licences      []string
	dois          []string
	apptainerArgs []string // as the catalog lists them, see splitCatalogArgs; all entries agree
	passEnv       []string // host variables requested by the catalog and container; all entries agree
	categories    []string
	graphical     bool     // some entry has a graphical command
	hidden        bool     // every entry is hidden, for another machine or by the catalog
	otherMachine  bool     // no entry runs on this machine
	catalog       string   // the name of the catalog it comes from
	mirrors       []string // the catalog's download URLs, with {file}
	shadowed      bool     // another catalog in use provides the same name
	entries       []entry  // graphical entries: a container's visible ones in key order, a module entry's launchers in catalog order
	published     download // the image's size and SHA-256, if the catalog gives them
	description   string   // one line, whitespace collapsed

	// A module catalog's entries have no image: they are host modules.
	modules []string // the modules to load, the stack's first; none for a container
	gpu     string   // "cuda" for a module entry that needs an NVIDIA GPU
	init    string   // the catalog's script that sets up the module command
}

// entry is a graphical program of a catalog entry: a visible container
// entry with a command, or a module entry's launcher.
type entry struct {
	key   string // "fsleyesGUI-fsl 6.0.3"; empty for a module entry's launcher
	label string // "fsleyes", the key before "-<tool> " (else "-") without "GUI" or spaces around it; or a launcher's label
	exec  string // "fsleyes"
}

// name returns the name users type: "fsl/6.0.3".
func (c container) name() string { return c.tool + "/" + c.version }

// fileName returns the container's file name without extension:
// "fsl_6.0.3_20200905".
func (c container) fileName() string { return c.image + "_" + c.buildDate }

// catalogTool is one tool in apps.json, holding its entries by key.
type catalogTool struct {
	Categories  []string              `json:"categories"`
	Description string                `json:"description"`
	Apps        map[string]catalogApp `json:"apps"`
}

// catalogApp is one entry of apps.json. Its "version" field holds the
// container's build date, not the software version.
type catalogApp struct {
	ApptainerArgs []string `json:"apptainer_args"`
	PassEnv       []string `json:"pass_env"`
	Architecture  string   `json:"architecture"`
	Licences      []string `json:"license"`
	DOI           string   `json:"doi"`
	BuildDate     string   `json:"version"`
	Exec          string   `json:"exec"`
	Image         string   `json:"image"`
	ShowInApplist *bool    `json:"show_in_applist"`
	SHA256        string   `json:"sha256"`
	Size          int64    `json:"size"`
}

// readContainers returns the containers of every catalog in use, sorted by
// tool, then version, then catalog order. Of the copies of a name, the
// first that runs on this machine wins, or the first when none does; the
// others are marked shadowed. A GPU entry on a machine without that GPU is
// hidden and counts as another machine's. A catalog name other than ""
// reads that catalog in use alone, as if it were the only one.
func readContainers(catalogName string) ([]container, error) {
	cfg, err := readConfig()
	if err != nil {
		return nil, err
	}
	cacheDir, _, err := cfg.get("cache_dir")
	if err != nil {
		return nil, err
	}
	// Held until the catalogs are read, so no refresh or removal is seen
	// half done.
	unlock := lockCacheShared(filepath.Join(cacheDir, "catalogs.lock"))
	defer unlock()
	var used []catalog
	// The cache_dir locked, should the config change meanwhile.
	if catalogName == "" {
		_, used, err = usedCatalogs()
	} else {
		_, used, err = namedCatalog(catalogName)
	}
	if err != nil {
		return nil, err
	}
	rule, err := readArchRule(cfg)
	if err != nil {
		return nil, err
	}
	cuda, err := hasCUDA(cfg)
	if err != nil {
		return nil, err
	}
	var all []container
	for _, cat := range used {
		if _, err := os.Stat(filepath.Join(cat.dir(cacheDir), "incomplete")); err == nil {
			return nil, fmt.Errorf("catalog %q was not fully refreshed; run: sciget refresh", cat.Name)
		}
		// The catalog JSON first, since it says how to read the apps list.
		cj, err := loadCatalogJSON(filepath.Join(cat.dir(cacheDir), "catalog.json"))
		if err != nil {
			return nil, &catalogError{name: cat.Name, err: err}
		}
		containers, err := loadCatalog(filepath.Join(cat.dir(cacheDir), "apps.json"), cj.Init != "", rule)
		if err != nil {
			return nil, &catalogError{name: cat.Name, err: err}
		}
		for _, c := range containers {
			c.catalog = cat.Name
			c.mirrors = cj.DownloadURLs
			c.passEnv = mergeUnique(cj.PassEnv, c.passEnv)
			c.init = cj.Init
			if c.gpu != "" && !cuda {
				c.hidden, c.otherMachine = true, true
			}
			all = append(all, c)
		}
	}
	// The first copy of a name that runs here wins; when none does, the
	// first copy. all is still in catalog order here.
	winner := map[string]int{}
	for i, c := range all {
		if j, ok := winner[c.name()]; !ok || all[j].otherMachine && !c.otherMachine {
			winner[c.name()] = i
		}
	}
	for i := range all {
		all[i].shadowed = winner[all[i].name()] != i
	}
	// A stable sort keeps copies of a name in catalog order.
	slices.SortStableFunc(all, compareContainers)
	return all, nil
}

// namedCatalog returns the catalog in use called name, as the only one in a
// list, and the cache folder.
func namedCatalog(name string) (cacheDir string, used []catalog, err error) {
	cacheDir, catalogs, err := readCatalogs()
	if err != nil {
		return "", nil, err
	}
	i := findCatalog(catalogs, name)
	if i < 0 {
		return "", nil, fmt.Errorf("no catalog named %q; run 'sciget catalog list'", name)
	}
	if !catalogs[i].Use {
		return "", nil, fmt.Errorf("catalog %q is not in use; run: %s", name, shellJoin([]string{"sciget", "catalog", "use", name}))
	}
	return cacheDir, catalogs[i : i+1], nil
}

// loadCatalogJSON returns the catalog JSON at path, or an empty one when
// there is no such file, so a catalog last refreshed by an older sciget
// still lists its containers.
func loadCatalogJSON(path string) (catalogJSON, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return catalogJSON{}, nil
	}
	if err != nil {
		return catalogJSON{}, fmt.Errorf("reading catalog: %w", err)
	}
	c, err := parseCatalogJSON(data)
	if err != nil {
		return catalogJSON{}, fmt.Errorf("reading catalog %s: %w", path, err)
	}
	return c, nil
}

// catalogError is why the catalog in use called name could not be read.
// Its text names the catalog and how to stop using it, except for a
// catalog not downloaded yet, whose own text says to refresh.
type catalogError struct {
	name string
	err  error
}

func (e *catalogError) Error() string {
	var missing *notDownloadedError
	if errors.As(e.err, &missing) {
		return e.err.Error()
	}
	return fmt.Sprintf("catalog %q could not be read: %v; %s", e.name, e.err, e.hint())
}

// hint says how to stop using the catalog, for the CLI and the TUI.
func (e *catalogError) hint() string {
	return "to stop using it, run: " + shellJoin([]string{"sciget", "catalog", "unuse", e.name})
}
func (e *catalogError) Unwrap() error { return e.err }

// notDownloadedError is a catalog in use whose apps.json, at path, does
// not exist yet.
type notDownloadedError struct{ path string }

func (e *notDownloadedError) Error() string {
	return fmt.Sprintf("no catalog at %s; run 'sciget refresh'", e.path)
}

// loadCatalog reads apps.json at path, a module catalog's when modules is
// set, and returns its containers, sorted by tool and then by version.
// rule is parseCatalog's.
func loadCatalog(path string, modules bool, rule archRule) ([]container, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &notDownloadedError{path: path}
	}
	if err != nil {
		return nil, fmt.Errorf("reading catalog: %w", err)
	}
	var containers []container
	if modules {
		containers, err = parseModuleCatalog(data)
	} else {
		containers, err = parseCatalog(data, rule)
	}
	if err != nil {
		return nil, fmt.Errorf("reading catalog %s: %w", path, err)
	}
	return containers, nil
}

// hostArch is this machine's CPU architecture as Go names it. Tests
// replace it.
var hostArch = runtime.GOARCH

// archRule says which catalog entries run on this machine, from the
// arch_* settings.
type archRule struct {
	here      []string // architecture names for this machine
	other     []string // architecture names for other machines
	anywhere  []string // names meaning any machine
	fromNames bool     // read arch words in names when an entry has no architecture
}

// archLists are the machines with an arch_<name> setting, as Go names them.
var archLists = []string{"amd64", "arm64"}

// readArchRule returns the archRule cfg sets for this machine.
func readArchRule(cfg config) (archRule, error) {
	var r archRule
	var err error
	if r.fromNames, err = cfg.getBool("arch_from_names"); err != nil {
		return archRule{}, err
	}
	if r.anywhere, err = cfg.getList("arch_any"); err != nil {
		return archRule{}, err
	}
	for _, arch := range archLists {
		names, err := cfg.getList("arch_" + arch)
		if err != nil {
			return archRule{}, err
		}
		if arch == hostArch {
			r.here = names
		} else {
			r.other = append(r.other, names...)
		}
	}
	return r, nil
}

// runsHere reports whether an entry runs on this machine. Its architecture,
// when set, must name this machine or any machine. Without one, and with
// fromNames, the arch words in names (its tool, key and image, each on its
// own) must include one for this machine, or there must be none: an entry
// named for several machines runs on each.
func (r archRule) runsHere(arch string, names ...string) bool {
	if arch != "" {
		is := func(n string) bool { return strings.EqualFold(n, arch) }
		return slices.ContainsFunc(r.here, is) || slices.ContainsFunc(r.anywhere, is)
	}
	inNames := func(word string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return hasWord(name, word) })
	}
	return !r.fromNames || slices.ContainsFunc(r.here, inNames) || !slices.ContainsFunc(r.other, inNames)
}

// hasWord reports whether s holds word, ignoring case, set off by the start
// or end or by anything but a letter or digit, so "ants_arm64" holds
// "arm64" and "swarm64" does not.
func hasWord(s, word string) bool {
	s, word = strings.ToLower(s), strings.ToLower(word)
	alphanumeric := func(b byte) bool { return 'a' <= b && b <= 'z' || '0' <= b && b <= '9' }
	for i := 0; word != ""; {
		j := strings.Index(s[i:], word)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(word)
		if (start == 0 || !alphanumeric(s[start-1])) && (end == len(s) || !alphanumeric(s[end])) {
			return true
		}
		i = start + 1
	}
	return false
}

// catalogFlags are the Apptainer options without a value that a catalog's
// apptainer_args may set. Add one when a catalog needs it.
var catalogFlags = []string{
	"--nv", "--rocm",
	"--contain", "-c", "--containall", "-C", "--compat", "--cleanenv", "-e",
	"--ipc", "-i", "--pid", "-p", "--uts", "--net", "-n", "--userns", "-u",
	"--no-home", "--no-init", "--no-umask", "--no-eval", "--no-privs",
	"--writable-tmpfs",
}

// catalogOptions are the options with a value that apptainer_args may set,
// each with the values it may have.
var catalogOptions = map[string]func(value string) bool{
	"--bind":    isFuseDevice,
	"-B":        isFuseDevice,
	"--pwd":     func(value string) bool { return checkHostPath(value) == nil },
	"--cwd":     func(value string) bool { return checkHostPath(value) == nil },
	"--network": networkNames.MatchString,
}

func isFuseDevice(value string) bool { return value == "/dev/fuse" }

// networkNames matches a comma-separated list of Apptainer network names.
var networkNames = regexp.MustCompile(`^[A-Za-z0-9_-]+(,[A-Za-z0-9_-]+)*$`)

// splitCatalogArgs splits a catalog entry's apptainer_args into those
// sciget passes to Apptainer, in catalogFlags or catalogOptions, and those
// it ignores. The arguments go before the image, so a stray word would be
// read as the image: each must be an option or the value of the one before
// it, or it is an error. A word after an option in neither list is taken as
// that option's value and ignored with it.
func splitCatalogArgs(args []string) (allowed, ignored []string, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if len(arg) < 2 || arg[0] != '-' || arg == "--" {
			return nil, nil, fmt.Errorf("apptainer_args element %q, which is not an option or its value", arg)
		}
		name, value, joined := arg, "", false
		if strings.HasPrefix(arg, "--") {
			name, value, joined = strings.Cut(arg, "=")
		}
		words := args[i : i+1]
		ok := slices.Contains(catalogFlags, arg)
		if valid, takesValue := catalogOptions[name]; takesValue {
			if !joined {
				if i+1 == len(args) || args[i+1] == "" || args[i+1][0] == '-' {
					return nil, nil, fmt.Errorf("apptainer_args option %q without a value", arg)
				}
				value, words = args[i+1], args[i:i+2]
			}
			ok = valid(value)
		} else if !ok && !joined && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			words = args[i : i+2]
		}
		i += len(words) - 1
		if ok {
			allowed = append(allowed, words...)
		} else {
			ignored = append(ignored, words...)
		}
	}
	return allowed, ignored, nil
}

// parseCatalog returns the containers in data, the JSON of apps.json,
// sorted by tool and then by version. rule says which entries run on this
// machine; the others are hidden.
func parseCatalog(data []byte, rule archRule) ([]container, error) {
	var tools map[string]catalogTool
	if err := json.Unmarshal(data, &tools); err != nil {
		return nil, err
	}

	byName := map[string]*container{}
	for tool, t := range tools {
		// The description is display text from tool READMEs, so it is
		// cleaned rather than refused: collapsed, so a newline cannot join
		// words, then cleaned whole, so no escape sequence is split.
		description := strings.Join(strings.Fields(printable(strings.Join(strings.Fields(t.Description), " "))), " ")
		for key, app := range t.Apps {
			// Every string kept is checked here, once, so no output path
			// can print a terminal escape from a catalog.
			texts := slices.Concat([]string{tool, key, app.Image, app.BuildDate, app.DOI, app.Exec},
				t.Categories, app.Licences, app.ApptainerArgs, app.PassEnv)
			if slices.ContainsFunc(texts, func(s string) bool { return printable(s) != s }) {
				return nil, fmt.Errorf("catalog entry %q of %q has a control character", key, tool)
			}
			if strings.TrimSpace(app.Exec) == "" {
				app.Exec = ""
			}
			// Keys are "<label> <version>", except that entries with an
			// image may end in another word ("amico 2.1.0 arm64").
			image := app.Image
			if image == "" {
				i := strings.LastIndex(key, " ")
				if i < 0 {
					return nil, fmt.Errorf("catalog entry %q has no version", key)
				}
				image = tool + "_" + key[i+1:]
			}
			toolVersion, ok := strings.CutPrefix(image, tool+"_")
			switch {
			case !ok:
				return nil, fmt.Errorf("catalog entry %q has image %q, which does not start with %q",
					key, image, tool+"_")
			case toolVersion == "":
				return nil, fmt.Errorf("catalog entry %q has no version", key)
			case app.BuildDate == "":
				return nil, fmt.Errorf("catalog entry %q has no build date", key)
			case unsafeLayoutValue(tool) || unsafeLayoutValue(toolVersion) || unsafeLayoutValue(app.BuildDate):
				return nil, fmt.Errorf("catalog entry %q has a tool, version or build date with \"/\", \":\" or \"..\", or that is \".\"", key)
			case app.SHA256 != "" && !sha256Hex.MatchString(app.SHA256):
				return nil, fmt.Errorf("catalog entry %q has a sha256 that is not 64 lowercase hex digits", key)
			case app.Size < 0:
				return nil, fmt.Errorf("catalog entry %q has a negative size", key)
			}
			published := download{size: app.Size, sha256: app.SHA256}

			// Options sciget ignores are reported when the container runs.
			if _, _, err := splitCatalogArgs(app.ApptainerArgs); err != nil {
				return nil, fmt.Errorf("catalog entry %q has %w", key, err)
			}

			for _, name := range app.PassEnv {
				if err := checkEnvName(name); err != nil {
					return nil, fmt.Errorf("catalog entry %q has invalid pass_env %q: %w", key, name, err)
				}
			}
			passEnv := normalizeEnvNames(app.PassEnv)

			c := byName[tool+"/"+toolVersion]
			if c == nil {
				c = &container{tool: tool, version: toolVersion, image: image,
					buildDate: app.BuildDate, categories: t.Categories, hidden: true, otherMachine: true,
					apptainerArgs: app.ApptainerArgs, passEnv: passEnv, published: published, description: description}
				byName[c.name()] = c
			}
			if app.BuildDate != c.buildDate {
				return nil, fmt.Errorf("catalog lists %s with build dates %s and %s",
					c.name(), c.buildDate, app.BuildDate)
			}
			if !slices.Equal(app.ApptainerArgs, c.apptainerArgs) {
				return nil, fmt.Errorf("catalog lists %s with apptainer_args %q and %q",
					c.name(), c.apptainerArgs, app.ApptainerArgs)
			}
			if !slices.Equal(passEnv, c.passEnv) {
				return nil, fmt.Errorf("catalog lists %s with pass_env %q and %q",
					c.name(), c.passEnv, passEnv)
			}
			if published != c.published {
				return nil, fmt.Errorf("catalog lists %s with different sizes or SHA-256s", c.name())
			}
			c.licences = append(c.licences, app.Licences...)
			if app.DOI != "" {
				c.dois = append(c.dois, app.DOI)
			}
			if app.Exec != "" {
				c.graphical = true
			}
			if !rule.runsHere(app.Architecture, tool, key, image) {
				continue
			}
			c.otherMachine = false
			if app.ShowInApplist == nil || *app.ShowInApplist {
				c.hidden = false
				if app.Exec != "" {
					c.entries = append(c.entries, entry{key: key, label: entryLabel(key, tool), exec: app.Exec})
				}
			}
		}
	}
	containers := make([]container, 0, len(byName))
	for _, c := range byName {
		c.licences = slices.Compact(slices.Sorted(slices.Values(c.licences)))
		c.dois = slices.Compact(slices.Sorted(slices.Values(c.dois)))
		slices.SortFunc(c.entries, func(a, b entry) int { return strings.Compare(a.key, b.key) })
		containers = append(containers, *c)
	}
	slices.SortFunc(containers, compareContainers)
	return containers, nil
}

// entryLabel extracts the display label from a catalog entry key such as
// "fsleyesGUI-fsl 6.0.3" or "Rabbit-in-a-HatGUI-whiterabbit 1.0.0": the part
// before "-<tool> " (falling back to the first "-"), trimmed of surrounding
// spaces and a trailing "GUI".
func entryLabel(key, tool string) string {
	label := key
	if i := strings.LastIndex(key, "-"+tool+" "); i >= 0 {
		label = key[:i]
	} else {
		label, _, _ = strings.Cut(key, "-")
	}
	label = strings.TrimSpace(label)
	return strings.TrimSpace(strings.TrimSuffix(label, "GUI"))
}

// normalizeEnvNames returns a sorted, deduplicated copy of names, or nil when
// names is empty. It never mutates its input.
func normalizeEnvNames(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	out := slices.Clone(names)
	slices.Sort(out)
	return slices.Compact(out)
}

// sha256Hex matches a SHA-256 written as lowercase hex.
var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// compareContainers orders containers by tool, then by version.
func compareContainers(a, b container) int {
	if n := strings.Compare(a.tool, b.tool); n != 0 {
		return n
	}
	return compareVersions(a.version, b.version)
}

// compareVersions compares two versions, treating runs of digits as numbers so
// that "6.0.9" sorts before "6.0.10". It returns -1, 0 or +1.
func compareVersions(a, b string) int {
	for a != "" && b != "" {
		var x, y string
		x, a = versionChunk(a)
		y, b = versionChunk(b)
		if n := compareChunks(x, y); n != 0 {
			return n
		}
	}
	switch {
	case a == b:
		return 0
	case a == "":
		return -1
	default:
		return 1
	}
}

// versionChunk splits s after its leading run of digits or of non-digits.
func versionChunk(s string) (chunk, rest string) {
	digit := isDigit(s[0])
	i := 1
	for i < len(s) && isDigit(s[i]) == digit {
		i++
	}
	return s[:i], s[i:]
}

// compareChunks compares two chunks, as numbers if both are digits.
func compareChunks(x, y string) int {
	if isDigit(x[0]) && isDigit(y[0]) {
		x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
		if len(x) != len(y) {
			if len(x) < len(y) {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(x, y)
}

func isDigit(b byte) bool { return '0' <= b && b <= '9' }

// lookupContainer returns the winning container with this exact name. Its
// error names catalogName, the --catalog given, in the find it suggests.
func lookupContainer(containers []container, name, catalogName string) (container, error) {
	for _, c := range containers {
		if c.name() == name && !c.shadowed {
			return c, nil
		}
	}
	tool, _, _ := strings.Cut(name, "/")
	find := []string{"sciget", "find", tool}
	if catalogName != "" {
		find = []string{"sciget", "find", "--catalog", catalogName, tool}
	}
	return container{}, fmt.Errorf("no container named %q; to list versions, run: %s; to update the catalogs, run: sciget refresh", name, shellJoin(find))
}

// printable returns s fit to draw: whole terminal escape sequences, control
// characters (C0, DEL, C1) and Unicode format characters (such as
// bidirectional overrides and zero-width characters) are removed, so text
// from outside sciget can neither inject codes nor reorder or hide text.
// Use it only for display; launching and lookups use the raw value.
func printable(s string) string {
	s = escapeSequence.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// escapeSequence matches ANSI escape sequences: CSI ("ESC [ ... final"),
// OSC ("ESC ] ... BEL or ESC \\") and two-character escapes.
var escapeSequence = regexp.MustCompile(`\x1b(\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)

// hasCUDA reports whether this machine has an NVIDIA GPU: every pattern in
// gpu_cuda_check matches at least one path.
func hasCUDA(cfg config) (bool, error) {
	patterns, err := cfg.getList("gpu_cuda_check")
	if err != nil {
		return false, err
	}
	for _, p := range patterns {
		matches, err := filepath.Glob(p)
		if err != nil {
			return false, fmt.Errorf("gpu_cuda_check: %w", err)
		}
		if len(matches) == 0 {
			return false, nil
		}
	}
	return true, nil
}
