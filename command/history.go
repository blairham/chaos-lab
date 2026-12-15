// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/blairham/chaos-lab/internal/runstore"
)

// HistoryCommand prints recent runs.
type HistoryCommand struct{ Meta }

// HistoryOptions are history's options.
type HistoryOptions struct {
	Limit int `long:"limit" short:"n" default:"20"`
}

// Synopsis implements cli.Command.
func (c *HistoryCommand) Synopsis() string { return "Show recent runs" }

// Help implements cli.Command.
func (c *HistoryCommand) Help() string {
	return `Usage: chaos-lab history [options]

  Prints the most recent runs recorded in ~/.chaos-lab/history.jsonl,
  newest first.

Options:

  -n, -limit=<n>
    How many runs to show. Defaults to 20.
`
}

// Run implements cli.Command.
func (c *HistoryCommand) Run(args []string) int {
	var opts HistoryOptions
	if rest, err := parse(&opts, args); err != nil || len(rest) > 0 {
		c.UI.Error(usageError(err, rest, c.Help()))
		return 1
	}
	recs, err := runstore.New(runstore.DefaultDir()).Recent(opts.Limit)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	w := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	//nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintln(
		w,
		"WHEN\tSTATUS\tSCENARIO\tENVIRONMENT\tSUMMARY",
	)
	for _, r := range recs {
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(
			w,
			"%s\t%s\t%s\t%s\t%s\n",
			r.At().Format(time.DateTime),
			r.Status,
			r.Scenario,
			r.Target,
			r.Summary,
		)
	}
	if err := w.Flush(); err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	return 0
}
