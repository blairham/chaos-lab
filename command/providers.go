// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"
)

// ProvidersCommand describes environment providers.
type ProvidersCommand struct{ Meta }

// Synopsis implements cli.Command.
func (c *ProvidersCommand) Synopsis() string { return "Describe environment providers" }

// Help implements cli.Command.
func (c *ProvidersCommand) Help() string {
	return `Usage: chaos-lab providers [options] <name>...

  Starts each named provider (<name>-provider in the plugin dir or on PATH)
  and prints what it says about itself: whether it can provision or attach,
  and the capabilities its environments can add.

Options:
` + pluginOptionsUsage
}

// Run implements cli.Command.
func (c *ProvidersCommand) Run(args []string) int {
	var opts PluginOptions
	names, err := parse(&opts, args)
	if err != nil || len(names) == 0 {
		c.UI.Error(usageError(err, nil, c.Help()))
		return 1
	}
	mgr := c.manager(pluginDir(opts.PluginDir))
	defer mgr.Close()
	defer stopPluginsOnSignal(mgr)()
	w := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	//nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintln(
		w,
		"PROVIDER\tVERSION\tPROVISION\tATTACH\tCAPABILITIES\tBINARY",
	)
	code := 0
	for _, n := range names {
		lp, err := mgr.LoadProvider(n)
		if err != nil {
			c.UI.Error(err.Error())
			code = 1
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		info, err := lp.Info(ctx)
		cancel()
		lp.Close()
		if err != nil {
			c.UI.Error(fmt.Sprintf("provider %s: %v", n, err))
			code = 1
			continue
		}
		caps := strings.Join(info.GetCapabilityNames(), ",")
		if caps == "" {
			caps = "-"
		}
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(w, "%s\t%s\t%t\t%t\t%s\t%s\n", info.GetName(), info.GetVersion(),
			info.GetCanProvision(), info.GetCanAttach(), caps, lp.Path)
	}
	if err := w.Flush(); err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	return code
}
