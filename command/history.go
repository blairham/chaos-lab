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
	ByMode   bool `long:"by-mode"`
}

// Synopsis implements cli.Command.
func (c *HistoryCommand) Synopsis() string { return "Show recent runs" }

// Help implements cli.Command.
func (c *HistoryCommand) Help() string {
	return `Usage: chaos-lab history [options]

  Prints the most recent runs recorded in ~/.chaos-lab/history.jsonl,
  newest first. MODE is the config mode the run was started with (- when
  it named its provider). BACKEND is what the scenario ran on: the
  provider and the Target (kind-compose/kube); a SKIP's summary names the
  capabilities it lacked.

Options:

  -n, -limit=<n>
    How many runs to show. Defaults to 20.

  -coverage
    Instead of runs, list each scenario with the latest status on every
    backend it has been run on, over the whole history. Exits 2 when a
    scenario has only been skipped, on every backend it was tried on.

  -by-mode
    With -coverage, group by mode instead of backend, so "same scenario,
    same verdict in every mode" can be read off one line. Runs that named
    their provider are grouped under -.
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
	} else if opts.ByMode {
		c.UI.Error("history: -by-mode needs -coverage\n\n" + c.Help())
		return 1
	}
	recs, err := runstore.New(runstore.DefaultDir()).Recent(limit)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	w := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	code := 0
	if opts.Coverage {
		group, what := runstore.Record.Backend, "BACKEND"
		if opts.ByMode {
			group, what = recordMode, "MODE"
		}
		code = writeCoverage(w, recs, group, what)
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
	fmt.Fprintln(w, "WHEN\tSTATUS\tSCENARIO\tMODE\tBACKEND\tSUMMARY")
	for _, r := range recs {
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			r.At().Format(time.DateTime), r.Status, r.Scenario, recordMode(r), r.Backend(), r.Summary)
	}
}

// recordMode is a record's mode, or - for a run that named its provider (and
// every record written before modes existed).
func recordMode(r runstore.Record) string {
	if r.Mode == "" {
		return "-"
	}
	return r.Mode
}

// writeCoverage writes each scenario's latest status per group (backend or
// mode, named by what), newest first in recs, and returns 2 when some
// scenario was skipped everywhere.
func writeCoverage(w io.Writer, recs []runstore.Record, group func(runstore.Record) string, what string) int {
	latest := map[string]map[string]string{} // scenario -> group -> status
	for _, r := range recs {
		if latest[r.Scenario] == nil {
			latest[r.Scenario] = map[string]string{}
		}
		if _, seen := latest[r.Scenario][group(r)]; !seen {
			latest[r.Scenario][group(r)] = r.Status
		}
	}
	//nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(w, "SCENARIO\t%sS\tNOTE\n", what)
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
			note, code = "skipped on every "+strings.ToLower(what), 2
		}
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(w, "%s\t%s\t%s\n", scenario, strings.Join(cells, " "), note)
	}
	return code
}
