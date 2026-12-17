// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/blairham/chaos-lab/internal/runstore"
)

const (
	statusPass    = "PASS"
	statusMissing = "missing" // no run recorded: shown in the table, never a recorded status
)

// Parity is what a parity file declares: the scenarios that must pass in every
// one of the modes, and the differences that are known and explained.
type Parity struct {
	Modes       []string           `json:"modes"`
	Scenarios   []string           `json:"scenarios"`
	Differences []ParityDifference `json:"differences"`
}

// ParityDifference is one scenario that does not pass in one mode, and why.
type ParityDifference struct {
	Scenario string `json:"scenario"`
	Mode     string `json:"mode"`
	Status   string `json:"status"` // what it is there instead of PASS
	Reason   string `json:"reason"`
}

func loadParity(path string) (*Parity, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the file the user named
	if err != nil {
		return nil, fmt.Errorf("parity: %w", err)
	}
	p, err := parseParity(raw)
	if err != nil {
		return nil, fmt.Errorf("parity %s: %w", path, err)
	}
	return p, nil
}

// parseParity decodes and checks a parity file. One that would compare nothing
// (a single mode, no scenarios) is an error, and so is a difference that
// explains nothing or names something the file does not.
func parseParity(raw []byte) (*Parity, error) {
	var p Parity
	if err := yaml.UnmarshalStrict(raw, &p); err != nil {
		return nil, err
	}
	if len(p.Modes) < 2 {
		return nil, errors.New("modes: name at least two to compare")
	}
	if len(p.Scenarios) == 0 {
		return nil, errors.New("scenarios: none are named")
	}
	for what, names := range map[string][]string{"modes": p.Modes, "scenarios": p.Scenarios} {
		for i, n := range names {
			if n == "" || slices.Contains(names[:i], n) {
				return nil, fmt.Errorf("%s: %q is empty or named twice", what, n)
			}
		}
	}
	seen := map[[2]string]bool{}
	for _, d := range p.Differences {
		at := [2]string{d.Scenario, d.Mode}
		switch {
		case !slices.Contains(p.Scenarios, d.Scenario):
			return nil, fmt.Errorf("differences: %q is not one of the scenarios", d.Scenario)
		case !slices.Contains(p.Modes, d.Mode):
			return nil, fmt.Errorf("differences: %q is not one of the modes", d.Mode)
		case d.Status != "FAIL" && d.Status != "SKIP":
			return nil, fmt.Errorf("differences: %s in %s: status %q is not FAIL or SKIP", d.Scenario, d.Mode, d.Status)
		case strings.TrimSpace(d.Reason) == "":
			return nil, fmt.Errorf("differences: %s in %s has no reason", d.Scenario, d.Mode)
		case seen[at]:
			return nil, fmt.Errorf("differences: %s in %s is listed twice", d.Scenario, d.Mode)
		}
		seen[at] = true
	}
	return &p, nil
}

// difference is the listed difference for a scenario in a mode, or nil.
func (p *Parity) difference(scenario, mode string) *ParityDifference {
	for i, d := range p.Differences {
		if d.Scenario == scenario && d.Mode == mode {
			return &p.Differences[i]
		}
	}
	return nil
}

// parityReport is what a set of runs says about a parity file.
type parityReport struct {
	latest   map[[2]string]runstore.Record // by scenario and mode
	backends map[string][]string           // what each mode ran on
	known    []string
	problems []string
}

// report takes each scenario's latest run in each of the modes from recs
// (newest first). A run in one of the modes of a scenario the file does not
// name is a problem: something ran that nothing compares.
func (p *Parity) report(recs []runstore.Record) *parityReport {
	rep := &parityReport{latest: map[[2]string]runstore.Record{}, backends: map[string][]string{}}
	for _, r := range recs {
		at := [2]string{r.Scenario, r.Mode}
		if _, seen := rep.latest[at]; seen || !slices.Contains(p.Modes, r.Mode) {
			continue
		}
		rep.latest[at] = r
		if b := strings.TrimSpace(r.Backend() + " " + r.ProviderVersion); !slices.Contains(rep.backends[r.Mode], b) {
			rep.backends[r.Mode] = append(rep.backends[r.Mode], b)
		}
		if !slices.Contains(p.Scenarios, r.Scenario) {
			rep.problem("%s ran in %s and is not one of the parity file's scenarios", r.Scenario, r.Mode)
		}
	}
	return rep
}

func (rep *parityReport) problem(format string, args ...any) {
	rep.problems = append(rep.problems, fmt.Sprintf(format, args...))
}

// status is a scenario's latest outcome in a mode, and what it said.
func (rep *parityReport) status(scenario, mode string) (status, why string) {
	if r, ok := rep.latest[[2]string{scenario, mode}]; ok {
		return r.Status, r.Summary
	}
	return statusMissing, "no run was recorded"
}

// compare is a scenario's status in every mode and what they add up to. Only
// PASS in every mode is parity: FAIL or SKIP in all of them is a check that
// showed nothing.
func (p *Parity) compare(rep *parityReport, scenario string) (cells []string, result string) {
	before, knownBefore := len(rep.problems), len(rep.known)
	for _, m := range p.Modes {
		status, why := rep.status(scenario, m)
		cells = append(cells, status)
		d := p.difference(scenario, m)
		switch {
		case d != nil && d.Status == status:
			rep.known = append(rep.known, fmt.Sprintf("%s in %s is %s: %s", scenario, m, status, d.Reason))
		case d != nil:
			rep.problem("%s in %s is %s, listed as a known %s: %s", scenario, m, status, d.Status, why)
		case status != statusPass:
			rep.problem("%s in %s is %s: %s", scenario, m, status, why)
		}
	}
	switch {
	case !slices.Contains(cells, statusPass):
		rep.problem("%s passed in no mode, so nothing was compared", scenario)
		return cells, "NO PASS"
	case len(rep.problems) > before:
		return cells, "DIFFERS"
	case len(rep.known) > knownBefore:
		return cells, "known difference"
	}
	return cells, "same"
}

// writeParity writes the scenarios against the modes, what each mode ran on,
// the known differences and every problem, and returns 2 when there is one.
func (p *Parity) writeParity(w io.Writer, recs []runstore.Record) int {
	rep := p.report(recs)
	//nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(w, "SCENARIO\t%s\tRESULT\n", strings.Join(p.Modes, "\t"))
	for _, s := range p.Scenarios {
		cells, result := p.compare(rep, s)
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(w, "%s\t%s\t%s\n", s, strings.Join(cells, "\t"), result)
	}

	//nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintln(w)
	for _, m := range p.Modes {
		on := strings.Join(rep.backends[m], ", ")
		if on == "" {
			on = "nothing"
			rep.problem("mode %s ran nothing", m)
		}
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintf(w, "%s ran on %s\n", m, on)
	}
	for _, l := range rep.known {
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintln(w, "known: "+l)
	}
	for _, l := range rep.problems {
		//nolint:errcheck // tabwriter buffers; Flush reports write errors
		fmt.Fprintln(w, "problem: "+l)
	}
	if len(rep.problems) > 0 {
		return 2
	}
	return 0
}
