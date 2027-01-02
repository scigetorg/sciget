# sciget

Install and run scientific software, on a workstation or an HPC login node.
sciget reads catalogs of published containers, fetches each container's image,
and runs it through Apptainer. It also runs software from module stacks such
as EESSI (see Module catalogs). One static binary, no root.

> **Status: `v0.x`** (see Versioning). sciget runs containers on a CVMFS
> share or downloaded with `sciget pull` from Nectar or S3, and
> `sciget install` makes modules for them. Downloads from the Quay and GHCR
> registries are planned.

## Install

sciget is one static binary for Linux on x86_64 or arm64. This downloads the
latest release, checks it against the release's checksums and installs it as
`~/.local/bin/sciget`; if any step fails, nothing is installed:

```sh
case $(uname -m) in
  x86_64) arch=amd64 ;; aarch64) arch=arm64 ;;
  *) echo "sciget: no build for $(uname -m)" >&2; false ;;
esac &&
tmp=$(mktemp -d) && cd "$tmp" &&
base=https://github.com/scigetorg/sciget/releases/latest/download &&
curl --proto '=https' --tlsv1.2 -fLO "$base/sciget-linux-$arch" &&
curl --proto '=https' --tlsv1.2 -fLO "$base/SHA256SUMS" &&
grep " sciget-linux-$arch\$" SHA256SUMS | sha256sum -c - &&
install -Dm755 "sciget-linux-$arch" ~/.local/bin/sciget
```

`~/.local/bin` must be on your `PATH`. To check that the binary was built by
this repository's release workflow, run this in the same shell, which is now
in the download folder:

```sh
gh attestation verify "sciget-linux-$arch" -R scigetorg/sciget \
    --signer-workflow scigetorg/sciget/.github/workflows/release.yml
```

## Building

```sh
CGO_ENABLED=0 go build   # a static binary
go test ./...
```

A release build sets the version: `go build -ldflags "-X main.version=v0.1.0"`.

## First run

sciget starts with no catalogs. Add one, saying where its containers are,
then download it:

```sh
sciget catalog add neurodesk https://apps-catalog.scigetorg.workers.dev/domains.json \
    --dir /cvmfs/neurodesk.ardc.edu.au/containers
sciget refresh
sciget
```

That link is a domains file, so it adds one catalog per domain:
`neurodesk-neuroimaging` and `neurodesk-microscopy`.

Run on a terminal with no command, sciget opens a full-screen interface:
search, pick a container and open a shell in it or launch its applications.
Mouse and keyboard both work; `?` or `F1` opens help.

Catalog URLs must use https. Plain http is allowed only to this machine,
such as a port forwarded through an SSH tunnel
(`http://localhost:8080/catalog.json`). A local file works too
(`sciget catalog add mylab ./catalog.json`). sciget uses the standard
`HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` variables.

## Catalog files

A catalog is a JSON file saying where its apps list is and which mirrors
serve its containers. The file's name does not matter.

```json
{
  "schemaVersion": 1,
  "title": "Neuroimaging",
  "description": "Neuroimaging tools and resources for research and analysis.",
  "appJsonUrl": "apps.json",
  "downloadUrls": [
    "https://object-store.rc.nectar.org.au/v1/AUTH_dead991e1fa847e3afcca2d3a7041f5d/neurodesk/{file}",
    "https://neurocontainers.s3.us-east-2.amazonaws.com/{file}"
  ]
}
```

| Field | Required | Meaning |
|---|---|---|
| `schemaVersion` | yes | 1; 2 for a module catalog (see Module catalogs) |
| `appJsonUrl` | no | The apps list: a URL, or relative to this file. Without it the catalog is empty until a later `sciget refresh` finds one |
| `downloadUrls` | no | Mirrors for the containers, tried in order; each https with `{file}` once. Without them, containers come only from a share (`--dir`) |
| `passEnv` | no | Host environment variable names to forward through `--cleanenv` for containers in this catalog (schemaVersion 1 only; see Environment forwarding) |
| `title`, `description` | no | Shown in a later release |

Other keys are ignored. A **domains file** holds several catalogs under
keys, `{"schemaVersion": 1, "domains": {"neuroimaging": {...}, ...}}`;
`sciget catalog add <name> <url>` adds one catalog per key, named
`<name>-<key>`. Running it again adds only keys new to the file (then run
`sciget refresh` to download them). `catalog add` and `refresh` both validate
`catalog.json` (including `passEnv`), while `refresh` validates `apps.json`
(including `pass_env`).

In a container catalog's apps list, a tool may have a `description` (a
string). `info` shows it and `find` searches it, on one line with spaces
collapsed and control and format characters removed. An entry in `apps.json`
may also list `pass_env` (an array of environment variable names; all entries
of a container version must agree as a set).

### Environment forwarding

Containers run with Apptainer's `--cleanenv`, forwarding only non-empty
variables listed in `apptainer_pass_env` (default `["DISPLAY"]`) plus, when
`use_catalog_args` is `true`, any allowed names requested by the container's
catalog (`passEnv`) or entry (`pass_env`). `sciget info` shows a container's
catalog variables, including any that were skipped by name or disabled;
embedded URI-credential filtering inspects runtime values at launch time.

- **Comma-containing values and `--dry-run`:** Values without commas are
  passed via `--env NAME=VALUE`. Values containing commas (for example
  `PGHOST=db1,db2` or `PGOPTIONS=-c search_path=cdm,public`) are passed
  through the child process environment as `APPTAINERENV_<name>` (or
  `SINGULARITYENV_<name>` when `apptainer_path` names a Singularity binary)
  so Apptainer and Singularity do not split them on commas, replacing any
  inherited `APPTAINERENV_<name>` or `SINGULARITYENV_<name>`. `--dry-run`
  prints any such child-process environment overrides as POSIX shell
  assignments before the command (for example
  `APPTAINERENV_PGOPTIONS='-c search_path=cdm,public' /usr/bin/apptainer …`),
  using `env -u <VAR>` when a conflicting inherited `APPTAINERENV_*` or
  `SINGULARITYENV_*` variable must be removed so replaying the command
  reproduces the child environment.
  Shell metacharacters (`$`, `` ` ``, `\`, `"`) and control characters remain
  rejected for both `--env` and `APPTAINERENV_*` because Apptainer evaluates
  injected values inside the container unless `--no-eval` is set.
- **Safeguards and trust boundary:** Adding a catalog trusts its publisher
  (container images and `$HOME` access are already in its control). As a safeguard against accidental leakage into `--env` arguments,
  child environments and `--dry-run` output, sciget skips reserved
  host/runtime variables (such as `PATH`, `LD_*`, `GLIBC_TUNABLES`,
  `APPTAINER*`, `JAVA_*`, `PYTHON*`, `R_HOME`, `R_DEFAULT_PACKAGES`,
  `R_LIBS*`, `R_PROFILE*`, `R_ENVIRON*`, `R_MAKEVARS*`, `R_CHECK_ENVIRON`,
  `HTTP_PROXY`, `SSL_CERT_FILE`, `SSL_CERT_DIR`, `REQUESTS_CA_BUNDLE`,
  `CURL_CA_BUNDLE`, `AWS_CA_BUNDLE`) and credential-like names (such as
  `PGPASSWORD`, `*_PASSWORD`, `*_PASS` and credential-prefixed `*_PASS_*`
  such as `DB_PASS_PROD`, `*_PWD`, `*_SECRET`, `*_TOKEN`, `*_KEY` credential
  patterns, `*_DATABASE_URL`, `*_DB_URL`, DB/ORM/broker URLs,
  `*_CONNECTION_STRING`, `*_DSN`, including with trailing suffixes such as
  `_PROD`, `_RO`, or digits) when requested by a catalog. As a further
  safeguard at launch time, catalog-requested variables whose runtime value
  contains embedded URI credentials (`scheme://user:pass@host` or
  omitted-host URIs such as `postgresql://user:pass@/db`) or URI, JDBC, or
  libpq connection password parameters are skipped silently. Users and admins can
  still forward site-specific variables (for example `HTTP_PROXY` or
  `SSL_CERT_FILE`) via `apptainer_pass_env`, or disable catalog-supplied
  arguments and variables with `sciget config set use_catalog_args false`.
- **Database credentials and host paths:** Prefer permission-restricted
  (`0600`) credential files such as `PGPASSFILE` rather than `PGPASSWORD`.
  Forwarding a path-valued variable (such as `PGPASSFILE`, `USAGI_INDEX_DIR`,
  `WHITERABBIT_EXTRA_JDBC_DIR`, `DBT_PROFILES_DIR`, `EUNOMIA_DATA_FOLDER`, or
  `DATABASECONNECTOR_JAR_FOLDER`) does not bind the path automatically; ensure
  the path is under `$HOME` or bound via `apptainer_extra_args` or
  `APPTAINER_BINDPATH`.
- **Precedence:** Values forwarded through `--env` override container image
  defaults and `APPTAINERENV_*`. Comma-containing values forwarded through
  `APPTAINERENV_*`/`SINGULARITYENV_*` override container image defaults and
  any inherited `APPTAINERENV_*`/`SINGULARITYENV_*` for that variable, while
  explicit `--env`, `--env-file`, and `APPTAINER_ENV_FILE` overrides (for
  example via `apptainer_extra_args` or the host environment) still take precedence. Command discovery (`sciget install` and
  sessions) strips `APPTAINERENV_*` and `SINGULARITYENV_*` so host overrides
  do not pollute cached command lists.

### Catalog arguments

With `use_catalog_args` on, an entry's `apptainer_args` are added to the
Apptainer command line, if they are among these:

- `--nv`, `--rocm`
- `--contain`, `--containall`, `--compat`, `--cleanenv`, `--ipc`, `--pid`,
  `--uts`, `--net`, `--userns` and their short forms
- `--no-home`, `--no-init`, `--no-umask`, `--no-eval`, `--no-privs`,
  `--writable-tmpfs`
- `--network <names>`, and `--pwd` or `--cwd` with an absolute path
- `--bind /dev/fuse` or `-B /dev/fuse`, and no other bind

sciget ignores any other option, with a warning on stderr when the container
runs. To use one, set it yourself in `apptainer_extra_args`: your own
arguments are passed as they are.

A catalog name can be almost any text: it must not start with "." or "-",
start or end with a space, or have "/", "\\", "..", ":" or a control
character, and two names may not differ only in case.

## Module catalogs

A module catalog lists host modules from a module stack, such as
[EESSI](https://www.eessi.io), instead of containers. Its catalog file has
`schemaVersion` 2 and an `init` script that sets up the stack's `module`
command:

```json
{
  "schemaVersion": 2,
  "title": "EESSI 2025.06",
  "init": "/cvmfs/software.eessi.io/versions/2025.06/init/lmod/bash",
  "appJsonUrl": "apps.json"
}
```

Its apps list is a JSON array. Each entry names the modules to load, the
stack's own module first:

```json
[{"name": "gromacs", "version": "2026.2", "description": "Molecular dynamics",
  "categories": ["molecular biology"], "modules": ["EESSI/2025.06", "GROMACS/2026.2-foss-2025b"]}]
```

An entry may list graphical programs in `launchers`, each a label and a
command (one string, split on spaces), as a container catalog's GUI entries:

```json
"launchers": [{"label": "GNU Octave", "exec": "octave --gui"}]
```

The TUI shows a button for each, which runs `sciget exec` with its command,
and find marks the entry GUI. The command's first word is a program name,
not a path or an option.

apps-catalog publishes one module catalog per EESSI stack. On a machine with
EESSI mounted:

```sh
sciget catalog add --append eessi-2025.06 https://apps-catalog.scigetorg.workers.dev/eessi/2025.06/catalog.json
sciget refresh
sciget find --catalog eessi-2025.06 gromacs
sciget exec --catalog eessi-2025.06 gromacs/2026.2 gmx --version
```

When two catalogs list the same name, the first in order with a build
for this machine provides it, container or module, for every command and
launcher (when none has, the first in order); `--catalog` picks another.
`--append` puts the stack after your container catalogs, so a container
keeps its name when the stack also lists it. A description is
shown on one line.

An EESSI GPU build has its own name, such as `gromacs/2026.2-cuda` beside
the CPU build `gromacs/2026.2` (its entry carries `"gpu": "cuda"`); find
marks it `(NVIDIA GPU)`. On a machine without an NVIDIA GPU (sciget looks
for `/dev/nvidiactl` and `/dev/nvidia0`, ...) it is hidden as another
machine's build is (`find --all cuda` lists it, `info` says none was found)
and sciget refuses to run it. EESSI itself also needs `nvidia-smi` on PATH
to pick its GPU modules and the NVIDIA driver libraries linked into its
compat layer, or Apptainer's `--nv` libraries ([EESSI GPU
support](https://www.eessi.io/docs/site_specific_config/gpu/)); without them,
loading the build fails with Lmod's or EESSI's message. On a node where the
device files appear only after the first `nvidia-smi`, or one that uses
`EESSI_ACCELERATOR_TARGET_OVERRIDE` (and `EESSI_OVERRIDE_GPU_CHECK=1`)
without a GPU, an admin can turn sciget's check off with
`sciget config set --system gpu_cuda_check '[]'`.

`sciget exec` sources `init` in bash, purges any loaded modules, loads the
entry's modules and runs the command on the host, not in a container;
`sciget shell` opens bash with them loaded. Nothing is downloaded: when
`init` is missing (the stack is not mounted) there is nothing to run. The
run inherits your environment, as `module load` in a terminal does.

`init` must sit under one of `lmod_init_roots` (default
`["/cvmfs/software.eessi.io"]`); an admin adds a site's stack with
`sciget config set --system lmod_init_roots '[...]'`. Adding any catalog
trusts its publisher to run code as you: a module run has no sandbox, and
sees everything your account can. Module catalogs are added on their own,
not through a domains file, and have no share (`--dir`).

## Architectures

A build for another CPU is hidden from `find`, completion and the
interface (`find --all` shows it). An entry's `architecture` field says
which CPU it is for (`x86_64`, `amd64`, `x64`, `x86-64`, `aarch64` or
`arm64`; `any`, `all` or `noarch` for every machine); any other value hides
it. Without one, sciget reads arch words set off by anything but a letter
or digit in the tool, entry or image name, such as `ants_arm64`, and shows
the entry on each machine named; `sciget config set arch_from_names false`
turns that off. An entry with neither is shown on every machine.

## Commands

| Command | What it does |
|---|---|
| `sciget` or `sciget ui` | Browse and launch containers in a full-screen interface |
| `sciget catalog [add\|remove\|use\|unuse\|list]` | Manage catalogs; of those in use, the first listing a name for this machine wins |
| `sciget refresh` | Download the latest catalogs in use; other sciget commands wait while it writes, and a catalog it could not finish writing is refused ("not fully refreshed") until the next refresh |
| `sciget find [words...]` | List the containers in the catalogs in use (`--all` includes hidden ones and other machines' builds; `--json` prints them as JSON, see Find as JSON) |
| `sciget info <tool/version>` | Show a container's details and where it is |
| `sciget exec <tool/version> <command> [args...]` | Run a command in a container, or with a module catalog entry's modules loaded |
| `sciget shell [tool/version...]` | Open your shell with containers' commands, as a session (see Sessions); one module catalog entry opens bash with its modules loaded |
| `sciget shell --container <tool/version>` | Open a shell inside a container |
| `sciget add <tool/version>...` | Add containers' commands to the session you are in |
| `sciget session [list\|add\|remove\|clear\|which]` | List or change the session's tools; `which <command>` says which tool provides it |
| `sciget pull <tool/version>...` | Download containers into `container_dir`, `parallel_pulls` (3) at a time |
| `sciget install <tool/version>...` | Download containers, then make a module for each, so `module load` works |
| `sciget doctor` | Report problems, such as stopped downloads, and the commands that fix them |
| `sciget config [get\|set\|unset\|list]` | Show and change settings |
| `--catalog <name>` (on `find`, `info`, `exec`, `shell`, `pull` and `install`) | Use only that catalog in use, as if it were the only one; it picks a copy another catalog shadows |
| `--system` (on `catalog add/remove/use/unuse` and `config set/unset`) | Change the system files in `/etc/sciget` for every user; needs root |
| `sciget completion <shell>` | Print a shell completion script |
| `sciget version` | Print the version |

## Find as JSON

`sciget find --json [words...]` prints the containers `find` would list as
one JSON array on one line; no match prints `[]` and exits 0. On an error it prints
nothing on stdout, the error on stderr, and exits non-zero. Each element:

| Field | Type | Meaning |
|---|---|---|
| `name` | string | `tool/version`, the name every command takes |
| `tool`, `version` | string | The two parts of the name |
| `catalog` | string | The catalog it comes from |
| `categories` | array of strings | As the catalog lists them |
| `description` | string | One line, whitespace collapsed; empty when the catalog gives none |
| `launchers` | array of `{"label", "args"}` | Its graphical programs: a container's visible ones for this machine in key order, a module entry's in catalog order. `args` are the words after `sciget exec --catalog <catalog> -- <name>`, the program first |
| `gpu` | string | `cuda` when it needs an NVIDIA GPU, otherwise empty |
| `shadowed` | bool | Another catalog in use wins this name (the first that lists it for this machine), so a command without `--catalog` runs that one. Always false with `--catalog` |
| `hidden` | bool | Hidden, or for another machine; only with `--all`. Its launchers may not run here |

The order is find's: by tool, then version, oldest first, then catalog
order. Versions compare by their runs of digits as numbers (6.0.9 before
6.0.10); the order of versions that compare equal, such as 1.0 and 1.00,
is not fixed. Every field is always present; an empty value is `""`,
`false` or `[]`, never `null`. Fields may be added, never renamed or
removed, in `0.x` minor releases too, so ignore those you do not know;
`gpu` may gain values. A field of several words will be snake_case.

## Pulling containers

`sciget pull fsl/6.0.7.8` downloads a container that is not already on
the machine (on its catalog's share, or downloaded before) into
`container_dir` (default `~/.local/share/sciget/containers`). It tries each of its catalog's `downloadUrls` in turn. A download counts only when its size matches what the server
reported, its SHA-256 matches the catalog's (when the catalog gives
one), and Apptainer can open it. Set `warn_missing_checksum` to true to be
told when no SHA-256 was published, or `require_checksum` to true to refuse
such a download before anything is fetched:

```sh
sciget config set require_checksum true
```

It is off by default, because many catalog images have no SHA-256 yet. It
covers downloads only: a container already on the machine, or on a share
such as CVMFS, still runs. With `--system` it is a default for every user,
who can still change it. Before downloading, sciget checks the
disk has room (quotas are not seen).

Running a container that is not on the machine (`sciget exec`, `sciget
shell`, or a launch in the interface) asks first, since the cause may be
a share that is not mounted: `[y]es, [n]o, [A]lways (yes, saved as the
default)`. Always sets `auto_pull`, after which sciget downloads without
asking. Outside a terminal, with `auto_pull` off, it stops and says how
to get the container. In the interface, downloads show in Activity with a
Cancel button; quitting while one runs asks first, then stops it.

A stopped download starts again from the beginning; a killed one leaves a
`*.incomplete` file, which `sciget doctor` lists. sciget does not delete
containers: to remove one, delete its folder in `container_dir`.

Keep `container_dir` separate from neurocommand's container folder: an
image sciget puts there makes neurocommand skip setting it up.

## Sessions

`sciget shell fsl/6.0.7.8 ants/2.5.3` opens your own shell, with your
startup files, prompt and host tools, and the containers' commands on PATH.
Inside it, `sciget add afni/24.0` adds a tool, a new version of a loaded
tool replaces it, and `sciget session remove fsl` removes one, in any order;
`sciget session list`, `which` and `clear` do what they say. A container's
settings (its `DEPLOY_ENV_*`, with the same exceptions as `install`) are
set while it is loaded, and the earlier value comes back when it is
removed, unless you changed it yourself. The prompt shows the newest tool
(`SCIGET_DISABLE_PROMPT=1` hides it). Type `exit` to leave: everything is
gone, though a job you started in the background keeps its commands until
it ends.

Sessions work on Linux and macOS, in bash, zsh and sh (dash, ksh); with
another shell sciget starts bash. In sh, a change applies when `sciget`
itself runs; bash and zsh also apply one made elsewhere (by the TUI or a
script) at the next prompt. `suspend` does not work in a session. They need
no Lmod: `module load` works in a session as usual, but session tools are
not in `module list`. sciget runs no code it builds
into your shell: one fixed function reads the session's changes as data.
`sciget shell --container fsl/6.0.7.8` opens a shell inside the container
instead, with the prompt `[fsl/6.0.7.8] Apptainer> `.

## Using modules

`sciget install fsl/6.0.7.8` downloads the container if needed, then writes
a Lmod module for it: `<module_dir>/<catalog>/fsl/6.0.7.8.lua`
(`module_dir` defaults to `~/.local/share/sciget/modules`). Each command in
the container gets a small wrapper that runs it through sciget, so it gets
the same Apptainer settings as `sciget exec`. Each wrapper names its catalog,
so a catalog added later that lists the same name does not take it over;
wrappers written by an earlier sciget run whichever catalog wins, so run
`sciget install --catalog <catalog> <tool/version>` again to pin them. A container on a
share, such as CVMFS, gets no module from sciget: use the share's own
modules. One that is also in your own `container_dir` gets one (see
Shared machines).

sciget never edits your shell files. If the module folder is not on your
`MODULEPATH`, `install` prints the line to add to `~/.bashrc`, once per
catalog:

```sh
module use ~/.local/share/sciget/modules/neuroimaging
```

Then `module load fsl/6.0.7.8` puts its commands on your PATH. sciget finds
the commands by looking inside the container once, and caches what it
finds. Names in `finder_excludes`, such as `bash` and `sudo`, are never
wrapped from a container's own folders. Wrappers call sciget by the name in
`module_sciget` (default `sciget`, found on PATH). Run `sciget install`
again to rebuild a module.

## System setup

An admin, or an image's Dockerfile, sets sciget up for every user with
`--system`, run as root. It writes `/etc/sciget/config.json` and
`/etc/sciget/catalogs.json`, which sciget reads on every run, under each
user's own files:

```sh
sudo sciget catalog add --system neurodesk https://apps-catalog.scigetorg.workers.dev/domains.json \
    --dir /cvmfs/neurodesk.ardc.edu.au/containers
sudo sciget config set --system display_start_command '["/opt/scidesktop/start_desktop.sh"]'
```

- These are defaults, not rules. A user's own settings win, and their own
  catalogs come before the system's. `sciget config list` and
  `sciget catalog list` show where each comes from.
- A user can switch a system catalog off or on (`sciget catalog unuse` and
  `use`); the system's later changes to it still arrive. They cannot change
  or remove it, or add their own under its name.
- `cache_dir`, `container_dir` and `module_dir` are always each user's
  own: sciget writes into them, so one shared folder would let one user
  change what another runs.
- `sciget doctor` names a user's catalog that hides a system one, and a
  user setting that only repeats the system's (often a copy left by an
  older setup), so later system changes would not reach them.
- Each user downloads catalogs into their own cache with `sciget refresh`.

## Shared machines

On a shared workstation or cluster, the admin keeps containers and modules
in folders only root can write, and every user reads them:

1. As root, set root's own `container_dir` and `module_dir` to shared
   folders, such as `/opt/sciget/containers` and `/opt/sciget/modules`.
2. Add the catalog for everyone with that folder as its share:
   `sudo sciget catalog add --system neuroimaging <url> --dir /opt/sciget/containers`.
3. Install containers as root, with a umask such as 022 so every user can
   read what is written: `sudo sciget install fsl/6.0.7.8`. Each gets its
   module in the shared module folder.
4. Add `/opt/sciget/modules/neuroimaging` to `MODULEPATH` for everyone,
   for example in `/etc/profile.d/`.
5. Keep the shared folders current with a scheduled job as root, such as
   `sciget refresh && sciget install fsl/6.0.7.8 …`.

Users then run the shared containers and load the shared modules with no
copies. A container the admin has not provided is downloaded into the
user's own `container_dir`, and `sciget install` writes its module into
their own `module_dir`.

## Versioning

Releases follow [semantic versioning](https://semver.org). These are the
public interface; a release that breaks one says so:

- Commands, their arguments and flags, including the hidden
  `sciget apptainer exec|shell` that installed module wrappers call.
- Exit codes: sciget's own are 0 (success), 1 (failure) and 2 (usage);
  `exec` and `shell` exit with the program's or shell's own status.
- The output of `sciget version` (`sciget <version>`), `sciget config get`,
  and `find --json` (see Find as JSON).
- The files sciget keeps between versions: the config file
  (`$XDG_CONFIG_HOME/sciget/config.json`, `SCIGET_CONFIG`, or `/etc/sciget/`
  with `--system`) and its keys, `catalogs.json`, module files
  (`<module_dir>/<catalog>/<tool>/<version>.lua`) and the container store
  (`container_dir`, `container_layout`).
- The catalog formats it reads (`schemaVersion` 1 and 2, and domains files),
  and the variables `SCIGET_CONFIG` and `SCIGET_DISABLE_PROMPT`.
- The release files: `sciget-linux-amd64`, `sciget-linux-arm64` and
  `SHA256SUMS`.

Other output and error text, the full-screen interface, `--dry-run` text,
the cache and sessions' internals may change in any release.

Until `v1.0.0`, a breaking change raises the minor version (`v0.1` to
`v0.2`), listed under "Breaking" in the release notes, and anything else the
patch version. `find --json` stays additive even then (see Find as JSON). A version is never reused: a release with a problem is followed by
a new one, not replaced. Release candidates (`v0.2.0-rc.1`) are marked as
pre-releases and never offered as the latest.

## Licence

MIT. See [LICENSE](LICENSE).
