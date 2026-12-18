// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
)

// ModesCommand lists the configured run modes.
type ModesCommand struct{ Meta }

// ModesOptions are modes' options.
type ModesOptions struct {
	PluginOptions
	ConfigOptions
}

// Synopsis implements cli.Command.
func (c *ModesCommand) Synopsis() string { return "List the configured run modes" }

// Help implements cli.Command.
func (c *ModesCommand) Help() string {
	return `Usage: chaos-lab modes [options]

  Lists the modes in the config: each one's provider, whether that
  provider's binary is found (it is not started), and the options it is
  given. The default mode is marked with *. Run one with
  chaos-lab run -s <scenario> -mode <name>. A provider the config requires
  is resolved and fetched from the plugin registry, as a run would.

  Exits 1 when the config is malformed or a mode's provider is not found.

Options:
` + configOptionsUsage + pluginOptionsUsage
}

// Run implements cli.Command.
func (c *ModesCommand) Run(args []string) int {
	var opts ModesOptions
	if rest, err := parse(&opts, args); err != nil || len(rest) > 0 {
		c.UI.Error(usageError(err, rest, c.Help()))
		return 1
	}
	cfg, path, err := loadConfig(opts.Config)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	if cfg == nil || len(cfg.Modes) == 0 {
		c.UI.Output("no modes configured (looked in " + strings.Join(defaultConfigPaths(), ", ") + ")")
		return 0
	}
	mgr, _, err := c.providerManager(pluginDir(opts.PluginDir), cfg, path)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	defer mgr.Close()
	w := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	code := writeModes(w, cfg, func(name string) (string, error) { return mgr.FindProvider(name) })
	if err := w.Flush(); err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	c.UI.Output("\nfrom " + path)
	return code
}

// writeModes writes one line per mode, resolving each provider with find,
// and returns 1 when one is not found.
func writeModes(w io.Writer, cfg *Config, find func(string) (string, error)) int {
	//nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintln(w, "MODE\tPROVIDER\tFOUND\tOPTIONS")
	code := 0
	for _, name := range slices.Sorted(maps.Keys(cfg.Modes)) {
		m := cfg.Modes[name]
		found, err := find(m.Provider)
		if err != nil {
			found, code = "not found", 1
		}
		opts := make([]string, 0, len(m.Options))
		for _, k := range slices.Sorted(maps.Keys(m.Options)) {
			opts = append(opts, k+"="+m.Options[k])
		}
		optCell := strings.Join(opts, ",")
		if optCell == "" {
			optCell = "-"
		}
		if name == cfg.DefaultMode {
			name += " *"
		}
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", name, m.Provider, found, optCell)
	}
	return code
}
