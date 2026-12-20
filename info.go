package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// containerInfo holds the display values for one container, or for a
// module catalog's entry when module is set.
type containerInfo struct {
	name, catalog, description, build, categories, licence, doi, gui, passEnv, location string

	module                   bool
	modules, init, load, run string
	gpu                      string // "" when the entry needs none
}

// readContainerInfo returns a winner's metadata and local location, from
// catalogName alone when it is not "".
func readContainerInfo(catalogName, name string) (containerInfo, error) {
	containers, err := readContainers(catalogName)
	if err != nil {
		return containerInfo{}, err
	}
	c, err := lookupContainer(containers, name, catalogName)
	if err != nil {
		return containerInfo{}, err
	}
	info := containerInfo{
		name: c.name(), catalog: c.catalog, description: c.description,
		build:      fmt.Sprintf("%s (%s)", c.buildDate, c.fileName()),
		categories: strings.Join(c.categories, ", "),
		licence:    strings.Join(c.licences, ", "), doi: strings.Join(c.dois, ", "),
	}
	var shadowed []string
	for _, other := range containers {
		if other.name() == name && other.shadowed {
			shadowed = append(shadowed, other.catalog)
		}
	}
	if len(shadowed) > 0 {
		info.catalog += " (also in: " + strings.Join(shadowed, ", ") + ", shadowed)"
	}
	if info.description == "" {
		info.description = "(none)"
	}
	if info.categories == "" {
		info.categories = "(none)"
	}
	if len(c.modules) > 0 {
		cfg, err := readConfig()
		if err != nil {
			return containerInfo{}, err
		}
		return moduleEntryInfo(cfg, info, c), nil
	}
	if info.licence == "" {
		info.licence = "(not stated)"
	}
	if info.doi == "" {
		info.doi = "(none)"
	}
	info.gui = "no"
	if c.graphical {
		info.gui = "yes"
	}
	cfg, err := readConfig()
	if err != nil {
		return containerInfo{}, err
	}
	useCatalog, err := cfg.getBool("use_catalog_args")
	if err != nil {
		return containerInfo{}, err
	}
	if allowed, skipped := splitCatalogPassEnv(c.passEnv); len(allowed) > 0 || len(skipped) > 0 {
		var notes []string
		if !useCatalog && len(allowed) > 0 {
			notes = append(notes, "disabled by use_catalog_args")
		}
		if len(skipped) > 0 {
			notes = append(notes, "skipped: "+strings.Join(skipped, ", "))
		}
		if len(allowed) > 0 {
			info.passEnv = strings.Join(allowed, ", ")
			if len(notes) > 0 {
				info.passEnv += " (" + strings.Join(notes, "; ") + ")"
			}
		} else {
			info.passEnv = "(none; " + strings.Join(notes, "; ") + ")"
		}
	}
	loc, err := locate(cfg, c)
	var missing notOnMachineError
	switch {
	case errors.As(err, &missing):
		info.location = "not on this machine"
	case err != nil:
		return containerInfo{}, err
	case loc.older:
		info.location = loc.path + " (an older build)"
	default:
		info.location = loc.path
	}
	return info, nil
}

// moduleEntryInfo fills info's module fields from c, a module catalog's entry.
func moduleEntryInfo(cfg config, info containerInfo, c container) containerInfo {
	info.module = true
	info.modules = strings.Join(c.modules, " ")
	if c.gpu != "" {
		info.gpu = "NVIDIA (" + c.gpu + ")"
		if c.otherMachine {
			info.gpu += ", none found on this machine"
		}
	}
	var guis []string
	for _, e := range c.entries {
		guis = append(guis, e.label+" ("+e.exec+")")
	}
	info.gui = strings.Join(guis, ", ")
	info.init = c.init
	if problem := initProblem(cfg, c.init); problem != "" {
		info.init += " (" + problem + ")"
	}
	info.load = loadLine(c)
	info.run = shellJoin([]string{"sciget", "exec", "--catalog", c.catalog, c.name()}) + " <command>"
	return info
}

func newInfoCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "info <tool/version>",
		Short:             "Show a container's details and location",
		Args:              exactArgs(1),
		ValidArgsFunction: completeContainerNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			catalogName, err := catalogFlag(cmd)
			if err != nil {
				return err
			}
			info, err := readContainerInfo(catalogName, args[0])
			if err != nil {
				return err
			}
			rows := [][2]string{{"Name:", info.name}, {"Catalog:", info.catalog}, {"Description:", info.description}}
			if info.module {
				rows = append(rows, [][2]string{{"Categories:", info.categories}, {"Modules:", info.modules},
					{"GPU:", info.gpu}, {"GUI:", info.gui}, {"Init:", info.init}, {"Load:", info.load}, {"Run:", info.run}}...)
			} else {
				rows = append(rows, [][2]string{{"Build:", info.build}, {"Categories:", info.categories},
					{"Licence:", info.licence}, {"DOI:", info.doi}, {"GUI:", info.gui}, {"Pass env:", info.passEnv}, {"Location:", info.location}}...)
			}
			for _, r := range rows {
				if r[1] == "" { // a module entry's GPU and GUI, when not set
					continue
				}
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%-13s%s\n", r[0], r[1]); err != nil {
					return err
				}
			}
			return nil
		},
	}
	addCatalogFlag(cmd)
	return cmd
}
