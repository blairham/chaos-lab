// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/blairham/chaos-lab/internal/host"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// ListCommand lists every scenario the plugin dir serves.
type ListCommand struct{ Meta }

// Synopsis implements cli.Command.
func (c *ListCommand) Synopsis() string { return "List the scenarios the plugins serve" }

// Help implements cli.Command.
func (c *ListCommand) Help() string {
	return `Usage: chaos-lab list [options]

  Starts every *-scenario plugin and lists what it serves: the scenario, the
  plugin binary, the capabilities it requires and its description.

Options:
` + pluginOptionsUsage
}

// Run implements cli.Command.
func (c *ListCommand) Run(args []string) int {
	var opts PluginOptions
	if rest, err := parse(&opts, args); err != nil || len(rest) > 0 {
		c.UI.Error(usageError(err, rest, c.Help()))
		return 1
	}
	mgr := c.manager(pluginDir(opts.PluginDir))
	defer mgr.Close()
	defer stopPluginsOnSignal(mgr)()
	loaded, err := mgr.Discover()
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	cat := host.ListAll(context.Background(), loaded)
	if len(cat) == 0 {
		c.UI.Output("no scenarios found in " + pluginDir(opts.PluginDir))
		return 0
	}
	w := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	//nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintln(
		w,
		"SCENARIO\tPLUGIN\tREQUIRES\tDESCRIPTION",
	)
	for _, e := range cat {
		req := strings.Join(chaos.RequiredNames(e.Info), ",")
		if req == "" {
			req = "-"
		}
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(
			w,
			"%s\t%s\t%s\t%s\n",
			e.Info.GetName(),
			e.Plugin,
			req,
			e.Info.GetDescription(),
		)
	}
	if err := w.Flush(); err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	return 0
}

// usageError explains a parse failure or stray arguments, then the help.
func usageError(err error, rest []string, help string) string {
	if err != nil {
		return err.Error() + "\n\n" + help
	}
	return fmt.Sprintf("unexpected arguments: %s\n\n%s", strings.Join(rest, " "), help)
}
