package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

func newFindCommand() *cobra.Command {
	var all, asJSON bool
	cmd := &cobra.Command{
		Use:   "find [words...]",
		Short: "List the containers in the catalogs in use",
		RunE: func(cmd *cobra.Command, args []string) error {
			catalogName, err := catalogFlag(cmd)
			if err != nil {
				return err
			}
			containers, err := readContainers(catalogName)
			if err != nil {
				return err
			}
			matches := matchContainers(containers, args, all)
			if asJSON {
				return writeContainersJSON(cmd.OutOrStdout(), matches)
			}
			if len(matches) == 0 {
				_, err := fmt.Fprintf(cmd.ErrOrStderr(), "No containers match %q.\n", strings.Join(args, " "))
				return err
			}
			out := cmd.OutOrStdout()
			return writeContainers(out, matches, isTerminal(out))
		},
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			catalogName, err := catalogFlag(cmd)
			if err != nil {
				return nil, cobra.ShellCompDirectiveError
			}
			containers, err := readContainers(catalogName)
			if err != nil {
				return nil, cobra.ShellCompDirectiveError
			}
			return completeNames(containers, toComplete, all)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "include hidden containers and other machines' builds")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the containers as a JSON array")
	addCatalogFlag(cmd)
	return cmd
}

// matchContainers returns the containers matching every word (see
// matches). Hidden containers are left out unless all is set.
func matchContainers(containers []container, words []string, all bool) []container {
	var found []container
	for _, c := range containers {
		if (!c.hidden || all) && matches(c, words) {
			found = append(found, c)
		}
	}
	return found
}

// matches reports whether every word appears, ignoring case, in c's name,
// one of its categories or its description. find and the TUI share it.
func matches(c container, words []string) bool {
	text := strings.ToLower(c.name() + " " + strings.Join(c.categories, " ") + " " + c.description)
	for _, w := range words {
		if !strings.Contains(text, strings.ToLower(w)) {
			return false
		}
	}
	return true
}

// writeContainers prints one line per container, noting those that are
// shadowed. For a terminal it adds a header and aligns the columns; otherwise
// it writes tab-separated values.
func writeContainers(w io.Writer, containers []container, terminal bool) error {
	var rows strings.Builder
	for _, c := range containers {
		gui := ""
		if c.graphical {
			gui = "yes"
		}
		var notes []string
		if c.gpu != "" {
			notes = append(notes, "NVIDIA GPU")
		}
		if c.shadowed {
			notes = append(notes, "shadowed")
		}
		note := ""
		if len(notes) > 0 {
			note = "(" + strings.Join(notes, ", ") + ")"
		}
		fmt.Fprintf(&rows, "%s\t%s\t%s\t%s\t%s\n",
			c.name(), c.catalog, strings.Join(c.categories, ", "), gui, note)
	}
	return writeTable(w, terminal, "NAME\tCATALOG\tCATEGORIES\tGUI\tNOTE\n", rows.String())
}

// jsonContainer is one element of find --json. The README lists its
// fields as an interface: fields may be added, never renamed or removed.
type jsonContainer struct {
	Name        string         `json:"name"`
	Tool        string         `json:"tool"`
	Version     string         `json:"version"`
	Catalog     string         `json:"catalog"`
	Categories  []string       `json:"categories"`
	Description string         `json:"description"`
	Launchers   []jsonLauncher `json:"launchers"`
	GPU         string         `json:"gpu"`
	Shadowed    bool           `json:"shadowed"`
	Hidden      bool           `json:"hidden"`
}

// jsonLauncher is a graphical entry of a jsonContainer. Args are the words
// after "sciget exec --catalog <catalog> -- <name>", as the TUI runs them.
type jsonLauncher struct {
	Label string   `json:"label"`
	Args  []string `json:"args"`
}

// writeContainersJSON prints containers as one JSON array on one line.
// Empty lists are written as [], never null.
func writeContainersJSON(w io.Writer, containers []container) error {
	list := make([]jsonContainer, 0, len(containers))
	for _, c := range containers {
		j := jsonContainer{Name: c.name(), Tool: c.tool, Version: c.version, Catalog: c.catalog,
			Categories: append([]string{}, c.categories...), Description: c.description,
			Launchers: make([]jsonLauncher, 0, len(c.entries)), GPU: c.gpu, Shadowed: c.shadowed, Hidden: c.hidden}
		for _, e := range c.entries {
			j.Launchers = append(j.Launchers, jsonLauncher{Label: e.label, Args: strings.Fields(e.exec)})
		}
		list = append(list, j)
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(list)
}

// completeNames suggests container names in two stages: without a "/", tool
// names ending in "/"; with one, that tool's names, each described by its
// build date, or a module entry by its description. Shadowed containers are
// never suggested, and hidden ones only if all is set.
func completeNames(containers []container, toComplete string, all bool) ([]string, cobra.ShellCompDirective) {
	tool, _, hasSlash := strings.Cut(toComplete, "/")
	var suggestions []string
	for _, c := range containers {
		if c.shadowed || c.hidden && !all {
			continue
		}
		switch {
		case !hasSlash && strings.HasPrefix(c.tool, toComplete):
			// containers is sorted by tool, so repeats are adjacent.
			if len(suggestions) == 0 || suggestions[len(suggestions)-1] != c.tool+"/" {
				suggestions = append(suggestions, c.tool+"/")
			}
		case hasSlash && c.tool == tool && strings.HasPrefix(c.name(), toComplete):
			description := "built " + c.buildDate
			if c.buildDate == "" {
				description = c.description
			}
			if description != "" {
				description = "\t" + description
			}
			suggestions = append(suggestions, c.name()+description)
		}
	}
	if !hasSlash {
		return suggestions, cobra.ShellCompDirectiveNoSpace | cobra.ShellCompDirectiveNoFileComp
	}
	return suggestions, cobra.ShellCompDirectiveNoFileComp
}
