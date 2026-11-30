package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// newShellCommand builds "sciget shell": a host session with the named
// containers' commands, a shell inside one container with --container, or
// bash with one module entry's modules loaded.
func newShellCommand() *cobra.Command {
	var container, dryRun bool
	cmd := &cobra.Command{
		Use:   "shell [tool/version...]",
		Short: "Open a shell with containers' commands, or inside a container",
		Long: "Open your own shell with the named containers' commands available, as a\n" +
			"session: add or remove tools with 'sciget add' and 'sciget session', and type\n" +
			"exit to leave. With --container, open a shell inside one container instead.\n" +
			"One module catalog entry opens bash with its modules loaded.",
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if container && len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			// Only a lone name may be a module entry.
			return completeUsedNames(cmd, toComplete, container || len(args) > 0)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if container {
				if len(args) != 1 {
					return usageError{fmt.Sprintf("--container accepts 1 arg(s), received %d", len(args))}
				}
				return runContainerShell(cmd, args[0], dryRun)
			}
			catalogName, err := catalogFlag(cmd)
			if err != nil {
				return err
			}
			cfg, err := readConfig()
			if err != nil {
				return err
			}
			// One module entry opens its own shell, as before sessions.
			if len(args) == 1 {
				containers, err := readContainers(catalogName)
				if err != nil {
					return err
				}
				c, err := lookupContainer(containers, args[0], catalogName)
				if err != nil {
					return err
				}
				if len(c.modules) > 0 {
					return runModule(cfg, cmd.OutOrStdout(), c, nil, dryRun)
				}
			}
			if dryRun {
				return usageError{"--dry-run needs --container, or one module catalog entry"}
			}
			return startSession(cfg, args, catalogName, cmd.ErrOrStderr())
		},
	}
	cmd.Flags().BoolVar(&container, "container", false, "open a shell inside one container")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the command sciget would run instead of running it")
	addCatalogFlag(cmd)
	return cmd
}

// runContainerShell opens a shell inside the container name, which must not
// be a module entry.
func runContainerShell(cmd *cobra.Command, name string, dryRun bool) error {
	catalogName, err := catalogFlag(cmd)
	if err != nil {
		return err
	}
	containers, err := readContainers(catalogName)
	if err != nil {
		return err
	}
	c, err := lookupContainer(containers, name, catalogName)
	if err != nil {
		return err
	}
	if len(c.modules) > 0 {
		return fmt.Errorf("%s in catalog %s is a module, not a container; open it with: %s",
			c.name(), c.catalog, shellJoin([]string{"sciget", "shell", "--catalog", c.catalog, c.name()}))
	}
	return runContainerVerb(cmd, "shell", []string{name}, dryRun)
}

// newAddCommand builds "sciget add", which "sciget session add" repeats.
func newAddCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "add <tool/version>...",
		Short: "Add containers' commands to this session",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usageError{"requires at least 1 arg(s), only received 0"}
			}
			return nil
		},
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			return completeUsedNames(cmd, toComplete, true)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := readConfig()
			if err != nil {
				return err
			}
			dir, err := sessionFolder(cfg)
			if err != nil {
				return err
			}
			catalogName, err := catalogFlag(cmd)
			if err != nil {
				return err
			}
			stderr := cmd.ErrOrStderr()
			st, err := readSession(dir)
			if err != nil {
				return err
			}
			tools, err := prepareTools(cfg, args, catalogName, st.Tools, stderr)
			if err != nil {
				return err
			}
			return editSession(dir, stderr, func(st *sessionState, w io.Writer) error {
				addTools(st, tools, w)
				return nil
			})
		},
	}
	addCatalogFlag(cmd)
	return cmd
}

// newSessionCommand builds "sciget session" and its subcommands.
func newSessionCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "List or change the tools in this session",
		Args:  noArgs,
		RunE:  runSessionList,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List the tools in this session",
		Args:  noArgs,
		RunE:  runSessionList,
	})
	add := newAddCommand()
	add.Short = "Add containers' commands to this session (as sciget add)"
	cmd.AddCommand(add)
	cmd.AddCommand(&cobra.Command{
		Use:   "remove <tool or tool/version>...",
		Short: "Remove tools from this session",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usageError{"requires at least 1 arg(s), only received 0"}
			}
			return nil
		},
		ValidArgsFunction: completeSessionTools,
		RunE: func(cmd *cobra.Command, args []string) error {
			return changeSession(cmd, func(st *sessionState, w io.Writer) error {
				return removeTools(st, args, w)
			})
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "clear",
		Short: "Remove every tool from this session",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return changeSession(cmd, func(st *sessionState, w io.Writer) error {
				for _, t := range st.Tools {
					fmt.Fprintf(w, "Removed %s\n", t.Name)
				}
				st.Tools = nil
				return nil
			})
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "which <command>",
		Short: "Show which tool in this session provides a command",
		Args:  exactArgs(1),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			st, err := openSession()
			if len(args) > 0 || err != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			var names []string
			for _, t := range st.Tools {
				for _, name := range t.Commands {
					if strings.HasPrefix(name, toComplete) && !slices.Contains(names, name) {
						names = append(names, name)
					}
				}
			}
			slices.Sort(names)
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := openSession()
			if err != nil {
				return err
			}
			var providers []sessionTool
			for _, t := range st.Tools {
				if slices.Contains(t.Commands, args[0]) {
					providers = append(providers, t)
				}
			}
			if len(providers) == 0 {
				return fmt.Errorf("no tool in this session provides %s", args[0])
			}
			slices.Reverse(providers)
			var b strings.Builder
			fmt.Fprintf(&b, "%s: %s (catalog %s)\n", args[0], providers[0].Name, providers[0].Catalog)
			for _, t := range providers[1:] {
				fmt.Fprintf(&b, "  hides %s (catalog %s)\n", t.Name, t.Catalog)
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), b.String())
			return err
		},
	})
	return cmd
}

// sessionFolder returns the folder of the session this process runs in, or
// errNotInSession.
func sessionFolder(cfg config) (string, error) {
	dir, err := currentSession(cfg)
	if err == nil && dir == "" {
		err = errNotInSession
	}
	return dir, err
}

// openSession returns the state of the session this process runs in.
func openSession() (sessionState, error) {
	cfg, err := readConfig()
	if err != nil {
		return sessionState{}, err
	}
	dir, err := sessionFolder(cfg)
	if err != nil {
		return sessionState{}, err
	}
	return readSession(dir)
}

// changeSession applies change to the session this process runs in.
func changeSession(cmd *cobra.Command, change func(st *sessionState, w io.Writer) error) error {
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	dir, err := sessionFolder(cfg)
	if err != nil {
		return err
	}
	return editSession(dir, cmd.ErrOrStderr(), change)
}

// runSessionList prints the session's tools in load order; outside a
// session it says how to start one.
func runSessionList(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	st, err := openSession()
	if err == errNotInSession {
		_, err := fmt.Fprintln(out, "Not in a sciget session. Start one with: sciget shell <tool/version>...")
		return err
	}
	if err != nil {
		return err
	}
	if len(st.Tools) == 0 {
		_, err := fmt.Fprintln(out, "No tools in this session. Add one with: sciget add <tool/version>")
		return err
	}
	var rows strings.Builder
	for _, t := range st.Tools {
		fmt.Fprintf(&rows, "%s\t%s\t%d\n", t.Name, t.Catalog, len(t.Commands))
	}
	return writeTable(out, isTerminal(out), "TOOL\tCATALOG\tCOMMANDS\n", rows.String())
}

// completeSessionTools suggests the session's tools, by tool and by
// tool/version.
func completeSessionTools(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if os.Getenv("SCIGET_SESSION") == "" {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	st, err := openSession()
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	var names []string
	for _, t := range st.Tools {
		for _, name := range []string{t.tool(), t.Name} {
			if strings.HasPrefix(name, toComplete) && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}
