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
	"time"

	"github.com/blairham/chaos-lab/internal/runstore"
)

// HistoryCommand prints recent runs.
type HistoryCommand struct{ Meta }

// HistoryOptions are history's options.
type HistoryOptions struct {
	Limit    int  `long:"limit"    short:"n" default:"20"`
	Coverage bool `long:"coverage"`
}

// Synopsis implements cli.Command.
func (c *HistoryCommand) Synopsis() string { return "Show recent runs" }

// Help implements cli.Command.
func (c *HistoryCommand) Help() string {
	return `Usage: chaos-lab history [options]

  Prints the most recent runs recorded in ~/.chaos-lab/history.jsonl,
  newest first. BACKEND is what the scenario ran on: the provider and the
  Target (kind-compose/kube); a SKIP's summary names the capabilities it
  lacked.

Options:

  -n, -limit=<n>
    How many runs to show. Defaults to 20.

  -coverage
    Instead of runs, list each scenario with the latest status on every
    backend it has been run on, over the whole history. Exits 2 when a
    scenario has only been skipped, on every backend it was tried on.
`
}

// Run implements cli.Command.
func (c *HistoryCommand) Run(args []string) int {
	var opts HistoryOptions
	if rest, err := parse(&opts, args); err != nil || len(rest) > 0 {
		c.UI.Error(usageError(err, rest, c.Help()))
		return 1
	}
	limit := opts.Limit
	if opts.Coverage {
		limit = 0
	}
	recs, err := runstore.New(runstore.DefaultDir()).Recent(limit)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	w := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	code := 0
	if opts.Coverage {
		code = writeCoverage(w, recs)
	} else {
		writeRuns(w, recs)
	}
	if err := w.Flush(); err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	return code
}

func writeRuns(w io.Writer, recs []runstore.Record) {
	//nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintln(w, "WHEN\tSTATUS\tSCENARIO\tBACKEND\tSUMMARY")
	for _, r := range recs {
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			r.At().Format(time.DateTime), r.Status, r.Scenario, r.Backend(), r.Summary)
	}
}

// writeCoverage writes each scenario's latest status per backend, newest
// first in recs, and returns 2 when some scenario was skipped everywhere.
func writeCoverage(w io.Writer, recs []runstore.Record) int {
	latest := map[string]map[string]string{} // scenario -> backend -> status
	for _, r := range recs {
		if latest[r.Scenario] == nil {
			latest[r.Scenario] = map[string]string{}
		}
		if _, seen := latest[r.Scenario][r.Backend()]; !seen {
			latest[r.Scenario][r.Backend()] = r.Status
		}
	}
	//nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintln(w, "SCENARIO\tBACKENDS\tNOTE")
	code := 0
	for _, scenario := range slices.Sorted(maps.Keys(latest)) {
		byBackend := latest[scenario]
		cells := make([]string, 0, len(byBackend))
		skippedEverywhere := true
		for _, b := range slices.Sorted(maps.Keys(byBackend)) {
			cells = append(cells, b+"="+byBackend[b])
			if byBackend[b] != "SKIP" {
				skippedEverywhere = false
			}
		}
		note := ""
		if skippedEverywhere {
			note, code = "skipped on every backend", 2
		}
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(w, "%s\t%s\t%s\n", scenario, strings.Join(cells, " "), note)
	}
	return code
}
