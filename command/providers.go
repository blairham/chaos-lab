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

// ProvidersCommand describes environment providers. It is both
// "providers describe" and the bare "providers <name>", which the registry's
// subcommands (providers list, search, path, mirror) leave alone.
type ProvidersCommand struct {
	Meta
	// describe is the "providers describe" subcommand rather than the group.
	describe bool
}

// ProvidersOptions are the providers command's options.
type ProvidersOptions struct {
	PluginOptions
	ConfigOptions
}

// Synopsis implements cli.Command.
func (c *ProvidersCommand) Synopsis() string {
	if c.describe {
		return "Start providers and print what each can do"
	}
	return "Describe providers, and manage the ones the registry pins"
}

// Help implements cli.Command.
func (c *ProvidersCommand) Help() string {
	return `Usage: chaos-lab providers describe [options] <name>...
       chaos-lab providers <subcommand> [args]

  describe starts each named provider and prints what it says about itself:
  whether it can provision or attach, and the capabilities its environments
  can add. A provider the config requires (requires.providers) comes from
  the plugin registry, pinned in chaos-lab.lock; any other is
  <name>-provider in the plugin dir, else the newest from the registry,
  pinned in the lock all the same. "chaos-lab providers <name>"
  is describe too.

  The other subcommands manage what the registry pins: list, search, path
  and mirror. See chaos-lab providers <subcommand> -help.

Options:
` + configOptionsUsage + pluginOptionsUsage
}

// Run implements cli.Command.
func (c *ProvidersCommand) Run(args []string) int {
	var opts ProvidersOptions
	names, err := parse(&opts, args)
	if err != nil || len(names) == 0 {
		c.UI.Error(usageError(err, nil, c.Help()))
		return 1
	}
	cfg, cfgPath := c.lenientConfig(opts.Config)
	mgr, _, err := c.providerManager(pluginDir(opts.PluginDir), cfg, cfgPath)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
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
