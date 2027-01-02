package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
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
	apptainer      string          // apptainer_path, as configured
	global         []string        // apptainer_global_args
	verbArgs       []string        // apptainer_exec_args or apptainer_shell_args
	extra          []string        // apptainer_extra_args
	catalog        []string        // the container's allowed apptainer_args, if use_catalog_args
	ignored        []string        // its apptainer_args left out of catalog, if use_catalog_args
	passEnv        []string        // apptainer_pass_env plus allowed catalog passEnv/pass_env
	catalogPassEnv map[string]bool // names in passEnv that came only from catalog metadata
	xauthorityVar  string
	tmpVars        []string
	tmpTarget      string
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
	configPassEnv := mergeUnique(s.passEnv)
	if useCatalog {
		if s.catalog, s.ignored, err = splitCatalogArgs(c.apptainerArgs); err != nil {
			return s, fmt.Errorf("catalog entry for %s has %w", c.name(), err)
		}
		allowed := allowedCatalogPassEnv(c.passEnv)
		s.passEnv = mergeUnique(configPassEnv, allowed)
		for _, name := range allowed {
			if !slices.Contains(configPassEnv, name) {
				if s.catalogPassEnv == nil {
					s.catalogPassEnv = map[string]bool{}
				}
				s.catalogPassEnv[name] = true
			}
		}
	} else {
		s.passEnv = configPassEnv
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

// splitCatalogPassEnv splits names from a catalog's passEnv or pass_env into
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
	reservedCatalogEnvNames    = []string{"R_HOME", "R_DEFAULT_PACKAGES", "R_CHECK_ENVIRON"}
	reservedCatalogEnvPrefixes = []string{"R_LIBS", "R_PROFILE", "R_ENVIRON", "R_MAKEVARS"}
)

// secretEnvName reports whether name looks like a credential or secret
// variable that catalog metadata should not forward. Credential-file
// selectors such as KUBECONFIG, NETRC, KRB5CCNAME,
// GOOGLE_APPLICATION_CREDENTIALS, and PGSSLKEY are blocked; non-secret
// certificate or config file pointers such as PGSSLCERT, PGSSLROOTCERT,
// PGSERVICEFILE, and PGPASSFILE are kept allowed.
func secretEnvName(name string) bool {
	upper := strings.ToUpper(name)
	rawWords := strings.FieldsFunc(upper, func(r rune) bool { return r == '_' })
	words := make([]string, len(rawWords))
	lastWord := ""
	for i, raw := range rawWords {
		w := strings.TrimRight(raw, "0123456789")
		words[i] = w
		if w != "" {
			lastWord = w
		}
	}
	if lastWord == "PASS" {
		return true
	}
	for i, word := range words {
		if word == "" {
			continue
		}
		if slices.Contains(secretEnvWords, word) {
			return true
		}
		if slices.ContainsFunc(secretEnvWordSuffixes, func(s string) bool { return strings.HasSuffix(word, s) }) {
			return true
		}
		if i+1 < len(words) && words[i+1] != "" && isSecretEnvPair(word, words[i+1]) {
			return true
		}
	}
	return false
}

// isSecretEnvPair reports whether adjacent "_" tokens (a, b) name a
// credential, secret key, or credential-bearing connection URL, regardless
// of trailing suffixes such as _PROD, _1, or _RO.
func isSecretEnvPair(a, b string) bool {
	switch b {
	case "KEY", "KEYS":
		return slices.Contains(secretKeyPrefixes, a)
	case "URL", "URI":
		return slices.Contains(secretURLPrefixes, a)
	case "PASS":
		return slices.Contains(secretPassPrefixes, a)
	}
	return slices.Contains(secretEnvPairs, [2]string{a, b})
}

var (
	secretEnvWords = []string{
		"AUTHORIZATION", "BEARER", "COOKIE", "COOKIES",
		"CRED", "CREDS", "DSN", "JWT",
		"KRB5CCNAME", "KUBECONFIG", "NETRC", "PAT", "PWD",
	}
	secretEnvWordSuffixes = []string{
		"PASSWORD", "PASSWORDS", "PASSWD", "PASSPHRASE",
		"SECRET", "SECRETS", "TOKEN", "TOKENS",
		"CREDENTIAL", "CREDENTIALS",
		"APIKEY", "SECRETKEY", "PRIVATEKEY", "PRIVKEY", "ACCESSKEY",
		"PASSKEY", "SIGNINGKEY", "AUTHKEY", "SESSIONKEY",
		"ENCRYPTIONKEY", "MASTERKEY", "HMACKEY", "TLSKEY", "SSLKEY",
		"CERTKEY", "STORAGEKEY", "ACCOUNTKEY", "DEPLOYKEY", "LICENSEKEY",
		"PGPASS", "PGSSLKEYPASS", "DBPASS", "PGSSLKEY",
		"CONNECTIONSTRING", "CONNSTRING", "DATABASEURL", "DATABASEURI",
		"DBURL", "DBURI", "PGURL", "PGURI",
	}
	secretKeyPrefixes = []string{
		"API", "ACCESS", "SECRET", "PRIVATE", "SIGNING", "ENCRYPTION",
		"DECRYPTION", "AUTH", "SESSION", "MASTER", "HMAC",
		"TLS", "SSL", "CERT", "SSH", "GPG", "PGP",
		"STORAGE", "ACCOUNT", "DEPLOY", "LICENSE", "LICENCE",
		"CLIENT", "WEBHOOK", "CONSUMER",
	}
	secretURLPrefixes = []string{
		"DATABASE", "DATASOURCE", "DB", "SQLALCHEMY", "JDBC", "ODBC",
		"REDIS", "REDISS", "VALKEY",
		"POSTGRES", "POSTGRESQL", "PG",
		"MYSQL", "MARIADB", "MSSQL", "SQLSERVER", "ORACLE",
		"MONGO", "MONGODB",
		"AMQP", "AMQPS", "RABBITMQ", "BROKER",
		"CLICKHOUSE", "ELASTICSEARCH",
	}
	secretPassPrefixes = []string{
		"DB", "PG", "POSTGRES", "POSTGRESQL", "MYSQL", "MARIADB",
		"MONGO", "MONGODB", "REDIS", "ORACLE", "MSSQL", "CLICKHOUSE",
		"ELASTIC", "ELASTICSEARCH", "SNOWFLAKE",
		"USER", "AUTH", "ROOT", "ADMIN", "MASTER", "SUPERUSER",
		"SSL", "TLS", "KEY", "CERT", "KEYSTORE", "TRUSTSTORE", "STORE",
		"SMTP", "MAIL", "PROXY", "LDAP", "SSH", "FTP", "SFTP",
		"BASIC", "LOGIN", "ACCOUNT", "API", "APP", "CLIENT", "SERVICE",
		"SUDO", "VAULT", "BROKER", "AMQP", "RABBITMQ",
	}
	secretEnvPairs = [][2]string{
		{"CONNECTION", "STRING"},
		{"CONN", "STRING"},
		{"CONN", "STR"},
		{"BASIC", "AUTH"},
		{"AUTH", "HEADER"},
		{"AUTH", "CONFIG"},
		{"DOCKER", "CONFIG"},
	}
)

// envVar is a variable name and value forwarded to the container via the
// runtime's APPTAINERENV_ or SINGULARITYENV_ child-process environment
// rather than --env (used when value contains a comma).
type envVar struct {
	name  string
	value string
}

// apptainerArgs builds argv and any child-process env overrides for running
// image with verb: the binary as configured, global arguments, the verb, its
// arguments with placeholders expanded, extra and catalog arguments, the
// image and, for exec, the command.
func apptainerArgs(s launchSettings, verb, image string, command []string) ([]string, []envVar, error) {
	args := append([]string{s.apptainer}, s.global...)
	args = append(args, verb)
	var extraEnv []envVar
	seenEnv := map[string]bool{}
	for _, arg := range s.verbArgs {
		if expand, ok := placeholderArgs[arg]; ok {
			expanded, expandedEnv, err := expand(s)
			if err != nil {
				return nil, nil, err
			}
			args = append(args, expanded...)
			for _, ev := range expandedEnv {
				if !seenEnv[ev.name] {
					seenEnv[ev.name] = true
					extraEnv = append(extraEnv, ev)
				}
			}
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
	return args, extraEnv, nil
}

// placeholderArgs maps each placeholder a verb argument may be to the
// arguments (and any child-process env overrides) it expands to at run time.
var placeholderArgs = map[string]func(launchSettings) ([]string, []envVar, error){
	"{env}": envArgs,
	"{xauthority}": func(s launchSettings) ([]string, []envVar, error) {
		args, err := xauthorityArgs(s)
		return args, nil, err
	},
	"{tmp}": func(s launchSettings) ([]string, []envVar, error) {
		args, err := tmpArgs(s)
		return args, nil, err
	},
	"{pwd}": func(s launchSettings) ([]string, []envVar, error) {
		args, err := pwdArgs(s)
		return args, nil, err
	},
}

// envArgs passes each non-empty variable in passEnv through --cleanenv.
// Values without commas are passed via --env; values with commas are returned
// as child-process APPTAINERENV_/SINGULARITYENV_ overrides so Apptainer and
// Singularity do not split them on commas. Catalog-sourced variables whose
// value contains embedded URI credentials are silently skipped.
func envArgs(s launchSettings) ([]string, []envVar, error) {
	var args []string
	var env []envVar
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
		if s.catalogPassEnv[name] && hasURICredentials(value) {
			continue
		}
		if err := checkEnvValue(name, value); err != nil {
			return nil, nil, err
		}
		if strings.ContainsRune(value, ',') {
			env = append(env, envVar{name: name, value: value})
		} else {
			args = append(args, "--env", name+"="+value)
		}
	}
	return args, env, nil
}

// hasURICredentials reports whether value contains a URI with an embedded
// credential in its authority (including omitted-host URIs such as
// postgresql://user:pass@/db), a URI query password parameter (including
// percent-encoded parameter names and passwords containing ';'), a JDBC
// connection password parameter (or Oracle inline user/pass@ credential), or
// a libpq key=value conninfo password.
func hasURICredentials(value string) bool {
	for offset := 0; ; {
		i := strings.Index(value[offset:], "://")
		if i < 0 {
			break
		}
		sep := offset + i
		offset = sep + 3
		scheme, schemeStart, ok := uriSchemeBefore(value, sep)
		if !ok {
			continue
		}
		isJDBC := isJDBCSubprotocol(value, schemeStart)
		noFragment := isJDBC || uriSchemeIgnoresFragment(scheme)
		rest := value[offset:]
		// Authority stops at path/query delimiters, whitespace, '#' (for
		// RFC 3986 schemes with fragments), ';' (for jdbc:sqlserver://), or
		// the start of another URI.
		authDelims := "/?# \t\r\n"
		if noFragment {
			authDelims = "/? \t\r\n"
			if isJDBC && asciiEqualFold(scheme, "sqlserver") {
				authDelims = ";/? \t\r\n"
			}
		}
		auth := rest
		if end := strings.IndexAny(auth, authDelims); end >= 0 {
			auth = auth[:end]
		}
		if next := strings.Index(auth, "://"); next >= 0 {
			auth = auth[:next]
		}
		if at := strings.LastIndexByte(auth, '@'); at > 0 {
			userinfo := auth[:at]
			if len(userinfo) > 1 && strings.ContainsRune(userinfo, ':') {
				return true
			}
		}
		// JDBC query strings and semicolon properties are handled by
		// hasJDBCPasswordParam so brace-escaped values are respected.
		if isJDBC {
			continue
		}
		// For RFC 3986 schemes, URI query string runs from '?' to '#' or
		// whitespace. For libpq (postgres:// / postgresql://) and other
		// schemes without URI fragments, '#' is literal and query parameters
		// may contain spaces (e.g. options=-c search_path=cdm,public).
		uriEnd := len(rest)
		if noFragment {
			if end := strings.IndexAny(rest, "\r\n"); end >= 0 {
				uriEnd = end
			}
		} else {
			if end := strings.IndexAny(rest, "# \t\r\n"); end >= 0 {
				uriEnd = end
			}
		}
		if q := strings.IndexByte(rest[:uriEnd], '?'); q >= 0 {
			if hasURIQueryPasswordParam(rest[q+1 : uriEnd]) {
				return true
			}
		}
	}
	return hasJDBCPasswordParam(value) || hasConninfoPasswordParam(value)
}

// hasURIQueryPasswordParam reports whether a URI query string (split on '&'
// per RFC 3986 and libpq URI syntax, so ';' is preserved inside password
// values) contains a non-empty password parameter. Parameter names and values
// are percent-decoded per RFC 3986; malformed percent-encoding in a parameter
// name with a non-empty value is flagged conservatively.
func hasURIQueryPasswordParam(query string) bool {
	return hasURIQueryPasswordParamWithOpts(query, false)
}

// hasJDBCSubQueryPasswordParam checks a '?' query segment in a JDBC URL that
// also contains semicolon-delimited segments (such as a matrix-parameter URL
// like jdbc:foo://h/db;opt=1?user=u&password=demo, or an H2 URL like
// jdbc:h2:mem:test?100%;USER=sa). Unlike top-level hasURIQueryPasswordParam,
// a malformed percent-escape in a key containing ';' is ignored so a literal
// '?' followed by '%' before ';' (e.g. applicationName=foo?100%;user=sa or
// jdbc:h2:mem:test?100%;USER=sa) does not false-positive.
func hasJDBCSubQueryPasswordParam(query string) bool {
	return hasURIQueryPasswordParamWithOpts(query, true)
}

func hasURIQueryPasswordParamWithOpts(query string, ignoreSemicolonKeyErr bool) bool {
	for _, part := range strings.Split(query, "&") {
		rawKey, rawVal, hasEq := strings.Cut(part, "=")
		if !hasEq || rawVal == "" {
			continue
		}
		key, err := url.PathUnescape(rawKey)
		if err != nil {
			if ignoreSemicolonKeyErr && strings.ContainsRune(rawKey, ';') {
				continue
			}
			// Conservatively treat a malformed percent-escape in a parameter
			// name with a non-empty value as potentially hiding a password.
			return true
		}
		if !isPasswordParamName(key) {
			continue
		}
		// Any non-empty raw value (including malformed percent-escapes such
		// as "100%secret") is treated as a non-empty password.
		if decodedVal, err := url.PathUnescape(rawVal); err != nil || decodedVal != "" {
			return true
		}
	}
	return false
}

// hasJDBCPasswordParam reports whether a jdbc: connection string contains a
// non-empty password parameter in either semicolon-delimited properties (e.g.
// jdbc:sqlserver://h:1433;user=sa;password=p or jdbc:h2:mem:test;pwd=secret),
// a '?' query string (e.g. jdbc:postgresql://h/db?user=u&password=p or
// jdbc:postgresql://h/omop;archive?user=alice&password=p), or Oracle inline
// user/password@ credentials. Strictly '?'/'&' query-string drivers
// (postgresql:, mysql:, mariadb:) only scan '?' query parameters and never
// treat ';' as a property delimiter. Microsoft SQL Server {…} brace escaping
// (where "}}" escapes '}') is applied only to jdbc:sqlserver: URLs.
func hasJDBCPasswordParam(value string) bool {
	for offset := 0; ; {
		i := indexASCIIFold(value[offset:], "jdbc:")
		if i < 0 {
			return false
		}
		start := offset + i + len("jdbc:")
		offset = start
		rest := value[start:]
		if end := strings.IndexAny(rest, "\r\n"); end >= 0 {
			rest = rest[:end]
		}
		if hasOracleJDBCCredentials(rest) {
			return true
		}
		q := strings.IndexByte(rest, '?')
		if isJDBCQueryOnlyDriver(rest) {
			if q >= 0 && hasURIQueryPasswordParam(rest[q+1:]) {
				return true
			}
			continue
		}
		isSQLServer := asciiHasPrefixFold(rest, "sqlserver:")
		semi := strings.IndexByte(rest, ';')
		// For SQL Server, a '?' after ';' is scanned inside
		// hasJDBCSemicolonPasswordParam only when it falls outside {…}
		// brace-escaped values. For other JDBC drivers (and for any '?'
		// before ';'), scan the '?' query directly.
		if q >= 0 && (!isSQLServer || semi < 0 || q < semi) {
			if semi >= 0 {
				if hasJDBCSubQueryPasswordParam(rest[q+1:]) {
					return true
				}
			} else if hasURIQueryPasswordParam(rest[q+1:]) {
				return true
			}
		}
		if semi >= 0 {
			if hasJDBCSemicolonPasswordParam(rest[semi+1:], isSQLServer) {
				return true
			}
		}
	}
}

// isJDBCQueryOnlyDriver reports whether rest (the portion of a JDBC URL after
// "jdbc:") names a driver that parses connection properties strictly from '?'
// query parameters separated by '&' and never treats ';' as a property
// delimiter.
func isJDBCQueryOnlyDriver(rest string) bool {
	return asciiHasPrefixFold(rest, "postgresql:") ||
		asciiHasPrefixFold(rest, "mysql:") ||
		asciiHasPrefixFold(rest, "mariadb:")
}

// hasJDBCSemicolonPasswordParam scans semicolon-delimited JDBC properties.
// When braceEscape is true (for jdbc:sqlserver:), it respects Microsoft SQL
// Server {…} brace escaping (where "}}" inside a braced value represents a
// literal '}'); unclosed or malformed braces fail closed by falling back to
// unbraced ';' scanning. For all other JDBC drivers, '{' and '}' are treated
// as literal characters.
func hasJDBCSemicolonPasswordParam(props string, braceEscape bool) bool {
	for pos := 0; pos < len(props); {
		if props[pos] == ';' {
			pos++
			continue
		}
		keyStart := pos
		for pos < len(props) && props[pos] != '=' && props[pos] != ';' {
			pos++
		}
		if q := strings.IndexByte(props[keyStart:pos], '?'); q >= 0 {
			if hasJDBCSubQueryPasswordParam(props[keyStart+q+1:]) {
				return true
			}
		}
		if pos >= len(props) || props[pos] == ';' {
			if pos < len(props) {
				pos++
			}
			continue
		}
		key := strings.TrimSpace(props[keyStart:pos])
		pos++ // consume '='
		valStart := pos

		if braceEscape && valStart < len(props) && props[valStart] == '{' {
			if unescaped, end, ok := scanJDBCBracedValue(props[valStart:]); ok {
				if isPasswordParamName(key) && unescaped != "" {
					return true
				}
				pos = valStart + end
				if pos < len(props) && props[pos] == ';' {
					pos++
				}
				continue
			}
		}

		valEnd := valStart
		for valEnd < len(props) && props[valEnd] != ';' {
			valEnd++
		}
		val := props[valStart:valEnd]
		if isPasswordParamName(key) && val != "" {
			return true
		}
		if q := strings.IndexByte(val, '?'); q >= 0 {
			if hasJDBCSubQueryPasswordParam(props[valStart+q+1:]) {
				return true
			}
		}
		pos = valEnd
		if pos < len(props) && props[pos] == ';' {
			pos++
		}
	}
	return false
}

// scanJDBCBracedValue scans a SQL Server JDBC {…} brace-escaped value
// starting at s[0] == '{', where "}}" represents a literal '}'.
// It returns the unescaped value, the index of the next ';' (or len(s)), and
// ok=true when a closing '}' is found followed only by optional ASCII
// whitespace before ';' or end-of-string.
func scanJDBCBracedValue(s string) (unescaped string, next int, ok bool) {
	if len(s) == 0 || s[0] != '{' {
		return "", 0, false
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if s[i] == '}' {
			if i+1 < len(s) && s[i+1] == '}' {
				b.WriteByte('}')
				i++
				continue
			}
			end := i + 1
			for end < len(s) && isASCIIWhitespace(s[end]) {
				end++
			}
			if end == len(s) || s[end] == ';' {
				return b.String(), end, true
			}
			return "", 0, false
		}
		b.WriteByte(s[i])
	}
	return "", 0, false
}

// hasOracleJDBCCredentials reports whether a JDBC string after "jdbc:" is an
// Oracle JDBC URL with inline user/password@ credentials (such as
// jdbc:oracle:thin:scott/tiger@//host:1521/service or
// jdbc:oracle:thin:scott/tiger@host:1521:orcl).
func hasOracleJDBCCredentials(rest string) bool {
	if !asciiHasPrefixFold(rest, "oracle:") {
		return false
	}
	afterOracle := rest[len("oracle:"):]
	colon := strings.IndexByte(afterOracle, ':')
	if colon <= 0 {
		return false
	}
	credsAndTarget := afterOracle[colon+1:]
	if credsAndTarget == "" || credsAndTarget[0] == '@' {
		return false
	}
	head := credsAndTarget
	if end := strings.IndexAny(head, "?( \t\r\n"); end >= 0 {
		head = head[:end]
	}
	at := strings.LastIndexByte(head, '@')
	if at <= 0 {
		return false
	}
	userPass := head[:at]
	if strings.Contains(userPass, "://") {
		return false
	}
	_, pass, hasSlash := strings.Cut(userPass, "/")
	return hasSlash && pass != ""
}

// hasConninfoPasswordParam reports whether value is a libpq-style
// whitespace-separated keyword=value connection string containing a non-empty
// password parameter (such as password=;demo or password=';demo').
func hasConninfoPasswordParam(value string) bool {
	i := 0
	for i < len(value) {
		for i < len(value) && isASCIIWhitespace(value[i]) {
			i++
		}
		if i >= len(value) {
			break
		}
		keyStart := i
		for i < len(value) && value[i] != '=' && !isASCIIWhitespace(value[i]) {
			i++
		}
		key := value[keyStart:i]
		if !isConninfoKeyword(key) {
			return false
		}
		for i < len(value) && isASCIIWhitespace(value[i]) {
			i++
		}
		if i >= len(value) || value[i] != '=' {
			return false
		}
		i++ // consume '='
		for i < len(value) && isASCIIWhitespace(value[i]) {
			i++
		}
		var val strings.Builder
		if i < len(value) && value[i] == '\'' {
			i++ // consume opening quote
			for i < len(value) && value[i] != '\'' {
				if value[i] == '\\' {
					i++
					if i < len(value) {
						val.WriteByte(value[i])
						i++
					}
				} else {
					val.WriteByte(value[i])
					i++
				}
			}
			if i < len(value) && value[i] == '\'' {
				i++ // consume closing quote
			}
		} else {
			for i < len(value) && !isASCIIWhitespace(value[i]) {
				if value[i] == '\\' {
					i++
					if i < len(value) {
						val.WriteByte(value[i])
						i++
					}
				} else {
					val.WriteByte(value[i])
					i++
				}
			}
		}
		if isPasswordParamName(key) && val.Len() > 0 {
			return true
		}
	}
	return false
}

func isPasswordParamName(name string) bool {
	return asciiEqualFold(name, "password") ||
		asciiEqualFold(name, "pwd") ||
		asciiEqualFold(name, "passwd") ||
		asciiEqualFold(name, "passphrase") ||
		asciiEqualFold(name, "authzpwd") ||
		asciiEqualFold(name, "sslpassword") ||
		asciiEqualFold(name, "sslkeypassword") ||
		asciiEqualFold(name, "keystorepassword") ||
		asciiEqualFold(name, "truststorepassword") ||
		asciiEqualFold(name, "clientcertificatekeypassword") ||
		asciiEqualFold(name, "trustcertificatekeypassword") ||
		asciiEqualFold(name, "clientcertificatekeystorepassword") ||
		asciiEqualFold(name, "trustcertificatekeystorepassword") ||
		asciiEqualFold(name, "proxypassword") ||
		asciiEqualFold(name, "proxy_password")
}

func isASCIIWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v' || c == '\f'
}

func isConninfoKeyword(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_'
		isDigit := '0' <= c && c <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isDigit {
			return false
		}
	}
	return true
}

// uriSchemeBefore returns the ASCII URI scheme token immediately before
// value[sep] and its start offset, or ("", 0, false) if value[:sep] does not
// end with a scheme containing at least one ASCII letter.
func uriSchemeBefore(value string, sep int) (scheme string, start int, ok bool) {
	start = sep
	hasLetter := false
	for start > 0 && isURISchemeChar(value[start-1]) {
		start--
		c := value[start]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' {
			hasLetter = true
		}
	}
	if start == sep || !hasLetter {
		return "", 0, false
	}
	return value[start:sep], start, true
}

// isJDBCSubprotocol reports whether the URI scheme starting at value[schemeStart]
// is preceded by a "jdbc:" prefix (including multi-segment prefixes such as
// "jdbc:jtds:").
func isJDBCSubprotocol(value string, schemeStart int) bool {
	pos := schemeStart
	for pos > 0 && value[pos-1] == ':' {
		end := pos - 1
		start := end
		for start > 0 && isURISchemeChar(value[start-1]) {
			start--
		}
		if asciiEqualFold(value[start:end], "jdbc") {
			return true
		}
		pos = start
	}
	return false
}

// uriSchemeIgnoresFragment reports whether scheme is a database or datastore
// URI scheme whose parser (such as PostgreSQL libpq) does not treat '#' as an
// RFC 3986 fragment delimiter.
func uriSchemeIgnoresFragment(scheme string) bool {
	return asciiEqualFold(scheme, "postgres") ||
		asciiEqualFold(scheme, "postgresql") ||
		asciiHasPrefixFold(scheme, "postgres+") ||
		asciiHasPrefixFold(scheme, "postgresql+") ||
		asciiEqualFold(scheme, "mysql") ||
		asciiEqualFold(scheme, "mariadb") ||
		asciiEqualFold(scheme, "mssql") ||
		asciiEqualFold(scheme, "sqlserver") ||
		asciiEqualFold(scheme, "redis") ||
		asciiEqualFold(scheme, "rediss") ||
		asciiEqualFold(scheme, "mongodb") ||
		asciiEqualFold(scheme, "mongodb+srv") ||
		asciiEqualFold(scheme, "amqp") ||
		asciiEqualFold(scheme, "amqps")
}

// indexASCIIFold returns the byte index of the first ASCII case-insensitive
// occurrence of asciiNeedle in s, or -1. Operating directly on UTF-8 bytes
// avoids byte-offset mismatches from Unicode case conversion (e.g. U+023A).
func indexASCIIFold(s, asciiNeedle string) int {
	n := len(asciiNeedle)
	if n == 0 {
		return 0
	}
	for i := 0; i+n <= len(s); i++ {
		if asciiEqualFold(s[i:i+n], asciiNeedle) {
			return i
		}
	}
	return -1
}

func asciiHasPrefixFold(s, asciiPrefix string) bool {
	return len(s) >= len(asciiPrefix) && asciiEqualFold(s[:len(asciiPrefix)], asciiPrefix)
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func isURISchemeChar(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
		c == '+' || c == '-' || c == '.'
}

// envForwardPrefix returns the container runtime's env-forwarding variable
// prefix: SINGULARITYENV_ when runtimePath names a Singularity binary,
// otherwise APPTAINERENV_.
func envForwardPrefix(runtimePath string) string {
	if strings.Contains(strings.ToLower(filepath.Base(runtimePath)), "singularity") {
		return "SINGULARITYENV_"
	}
	return "APPTAINERENV_"
}

// applyApptainerEnv returns baseEnv with vars injected under runtimePath's
// APPTAINERENV_ or SINGULARITYENV_ prefix. Any inherited APPTAINERENV_<name>
// or SINGULARITYENV_<name> for an injected variable is removed first so the
// forwarded value takes effect cleanly without conflicting or triggering
// Apptainer's deprecated-env warning.
func applyApptainerEnv(baseEnv []string, runtimePath string, vars []envVar) []string {
	if len(vars) == 0 {
		return baseEnv
	}
	strip := make(map[string]bool, len(vars)*2)
	for _, v := range vars {
		strip["APPTAINERENV_"+v.name] = true
		strip["SINGULARITYENV_"+v.name] = true
	}
	out := make([]string, 0, len(baseEnv)+len(vars))
	for _, kv := range baseEnv {
		name, _, _ := strings.Cut(kv, "=")
		if !strip[name] {
			out = append(out, kv)
		}
	}
	prefix := envForwardPrefix(runtimePath)
	for _, v := range vars {
		out = append(out, prefix+v.name+"="+v.value)
	}
	return out
}

// conflictingApptainerEnv returns the opposite-prefix inherited variable names
// in baseEnv that applyApptainerEnv strips when forwarding vars for
// runtimePath, in vars' order without duplicates.
func conflictingApptainerEnv(baseEnv []string, runtimePath string, vars []envVar) []string {
	if len(vars) == 0 {
		return nil
	}
	otherPrefix := "SINGULARITYENV_"
	if envForwardPrefix(runtimePath) == "SINGULARITYENV_" {
		otherPrefix = "APPTAINERENV_"
	}
	present := make(map[string]bool, len(baseEnv))
	for _, kv := range baseEnv {
		if name, _, ok := strings.Cut(kv, "="); ok {
			present[name] = true
		}
	}
	var conflicts []string
	seen := make(map[string]bool, len(vars))
	for _, v := range vars {
		name := otherPrefix + v.name
		if present[name] && !seen[name] {
			seen[name] = true
			conflicts = append(conflicts, name)
		}
	}
	return conflicts
}

// formatDryRunCommand formats the command line printed by --dry-run, with
// any child-process env overrides rendered as POSIX shell assignments before
// the resolved executable path and arguments. When baseEnv contains
// conflicting opposite-prefix APPTAINERENV_/SINGULARITYENV_ entries that
// applyApptainerEnv strips, it prefixes the command with "env -u <VAR> ..."
// so replaying the line in the same environment reproduces the child process
// environment.
func formatDryRunCommand(baseEnv []string, path string, argv []string, vars []envVar) string {
	cmd := shellJoin(append([]string{path}, argv[1:]...))
	if len(vars) == 0 {
		return cmd
	}
	prefix := envForwardPrefix(path)
	unset := conflictingApptainerEnv(baseEnv, path, vars)
	parts := make([]string, 0, len(unset)*2+len(vars)+2)
	if len(unset) > 0 {
		parts = append(parts, "env")
		for _, name := range unset {
			parts = append(parts, "-u", name)
		}
	}
	for _, v := range vars {
		parts = append(parts, formatEnvAssignment(prefix+v.name, v.value))
	}
	parts = append(parts, cmd)
	return strings.Join(parts, " ")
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

// checkEnvValue rejects a value that Apptainer would shell-evaluate in the
// container (both --env and APPTAINERENV_* are evaluated inside double quotes
// unless --no-eval is set) or that contains line breaks or control characters.
// Commas are allowed here because envArgs forwards comma-containing values
// through APPTAINERENV_/SINGULARITYENV_ instead of --env; bind paths still
// reject commas via checkBindPath.
func checkEnvValue(name, value string) error {
	if i := strings.IndexAny(value, "$`\\\""); i >= 0 {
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
		quoted[i] = shellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

// shellQuote quotes arg for a POSIX shell when it is empty or contains
// characters a shell word may not hold bare.
func shellQuote(arg string) string {
	if arg == "" || strings.ContainsFunc(arg, needsQuoting) {
		return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	return arg
}

// formatEnvAssignment formats name=value as a POSIX shell environment
// assignment prefix, quoting value when needed.
func formatEnvAssignment(name, value string) string {
	return name + "=" + shellQuote(value)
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
	if len(settings.ignored) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: ignoring apptainer_args that sciget does not accept from a catalog, set for %s by catalog %q: %s\n",
			c.name(), c.catalog, shellJoin(settings.ignored))
	}
	path, err := exec.LookPath(settings.apptainer)
	if err != nil {
		return fmt.Errorf("apptainer not found: %q; install Apptainer or set apptainer_path", settings.apptainer)
	}
	argv, extraEnv, err := apptainerArgs(settings, verb, loc.path, args[1:])
	if err != nil {
		return err
	}
	baseEnv := os.Environ()
	childEnv := applyApptainerEnv(baseEnv, path, extraEnv)
	if verb == "shell" && !setsPrompt(argv, childEnv) {
		// Before the image, which is a shell's last argument.
		argv = slices.Insert(argv, len(argv)-1, "--env", "PS1="+containerPrompt(c))
	}
	if dryRun {
		// The resolved path, so the printed line runs the same binary.
		line := formatDryRunCommand(baseEnv, path, argv, extraEnv)
		_, err := fmt.Fprintln(cmd.OutOrStdout(), line)
		return err
	}
	if stderr := cmd.ErrOrStderr(); verb == "shell" && isTerminal(stderr) {
		fmt.Fprintln(stderr, shellBanner(c, loc))
	}
	return runApptainer(path, argv, childEnv)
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

// setsPrompt reports whether the outgoing child environment or argv, an
// Apptainer command line, already sets the container's PS1: through
// APPTAINERENV_PS1 or SINGULARITYENV_PS1, an --env value, or an env file.
func setsPrompt(argv, env []string) bool {
	for _, kv := range env {
		name, _, ok := strings.Cut(kv, "=")
		if ok && (name == "APPTAINERENV_PS1" || name == "SINGULARITYENV_PS1") {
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
