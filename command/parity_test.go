// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/blairham/stack-spec/backends"
	"github.com/hashicorp/cli"

	"github.com/blairham/chaos-lab/internal/runstore"
)

const parityFile = `modes: [container, local, remote]
scenarios: [Kill, Stress]
`

// parityRuns is a history per mode, each in its own directory, in which
// everything passed.
func parityRuns() map[string]map[string]string {
	runs := map[string]map[string]string{}
	for _, m := range []string{"container", "local", "remote"} {
		runs[m] = map[string]string{"Kill": "PASS", "Stress": "PASS"}
	}
	return runs
}

// history runs `history -coverage -by-mode -parity` over one history file per
// mode, as the parity workflow does.
func runParity(t *testing.T, file string, runs map[string]map[string]string) (code int, out string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // never the real history
	dir := t.TempDir()
	path := filepath.Join(dir, "parity.yaml")
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-coverage", "-by-mode", "-parity=" + path}
	for mode, scenarios := range runs {
		store := runstore.New(filepath.Join(dir, mode))
		for s, status := range scenarios {
			if err := store.Append(runstore.Record{
				Scenario:        s,
				Mode:            mode,
				Status:          status,
				Summary:         "why " + mode,
				Provider:        mode + "-provider",
				ProviderVersion: "v1",
			}); err != nil {
				t.Fatal(err)
			}
		}
		if len(scenarios) > 0 {
			args = append(args, "-from="+filepath.Join(dir, mode, "history.jsonl"))
		}
	}
	var b bytes.Buffer
	ui := cli.NewMockUi()
	c := &HistoryCommand{Meta{UI: ui, Out: &b}}
	code = c.Run(args)
	return code, b.String() + ui.ErrorWriter.String()
}

func TestParity(t *testing.T) {
	knownSkip := parityFile + `differences:
  - {scenario: Stress, mode: remote, status: SKIP, reason: no metrics there}
`
	cases := map[string]struct {
		alter func(runs map[string]map[string]string)
		file  string
		want  string
		code  int
	}{
		"everything passes everywhere": {code: 0, want: "same"},
		"one mode fails": {
			alter: func(r map[string]map[string]string) { r["local"]["Kill"] = "FAIL" },
			code:  2, want: "problem: Kill in local is FAIL: why local",
		},
		"one mode skips": {
			alter: func(r map[string]map[string]string) { r["remote"]["Stress"] = "SKIP" },
			code:  2, want: "problem: Stress in remote is SKIP: why remote",
		},
		"one mode loses its environment": {
			alter: func(r map[string]map[string]string) { r["remote"]["Stress"] = "ERROR" },
			code:  2, want: "problem: Stress in remote is ERROR",
		},
		"one mode never ran one scenario": {
			alter: func(r map[string]map[string]string) { delete(r["container"], "Kill") },
			code:  2, want: "problem: Kill in container is missing",
		},
		"one mode ran nothing": {
			alter: func(r map[string]map[string]string) { r["container"] = nil },
			code:  2, want: "problem: mode container ran nothing",
		},
		"nothing ran at all": {
			alter: func(r map[string]map[string]string) { clear(r) },
			code:  2, want: "problem: mode local ran nothing",
		},
		"every mode skips": { // agreement about nothing
			alter: func(r map[string]map[string]string) {
				for _, m := range r {
					m["Stress"] = "SKIP"
				}
			},
			code: 2, want: "NO PASS",
		},
		"every mode fails": {
			alter: func(r map[string]map[string]string) {
				for _, m := range r {
					m["Stress"] = "FAIL"
				}
			},
			code: 2, want: "NO PASS",
		},
		"a scenario the file does not name": {
			alter: func(r map[string]map[string]string) { r["local"]["Other"] = "PASS" },
			code:  2, want: "problem: Other ran in local",
		},
		"a known difference": {
			file:  knownSkip,
			alter: func(r map[string]map[string]string) { r["remote"]["Stress"] = "SKIP" },
			code:  0, want: "known: Stress in remote is SKIP: no metrics there",
		},
		"a known difference that is gone": {
			file: knownSkip,
			code: 2, want: "problem: Stress in remote is PASS, listed as a known SKIP",
		},
		"a known skip that became a failure": {
			file:  knownSkip,
			alter: func(r map[string]map[string]string) { r["remote"]["Stress"] = "FAIL" },
			code:  2, want: "problem: Stress in remote is FAIL, listed as a known SKIP",
		},
		"a known difference in one mode excuses no other": {
			file: knownSkip,
			alter: func(r map[string]map[string]string) {
				r["remote"]["Stress"], r["local"]["Stress"] = "SKIP", "SKIP"
			},
			code: 2, want: "problem: Stress in local is SKIP",
		},
		"differences in every mode": {
			file: parityFile + `differences:
  - {scenario: Stress, mode: container, status: SKIP, reason: r}
  - {scenario: Stress, mode: local, status: SKIP, reason: r}
  - {scenario: Stress, mode: remote, status: SKIP, reason: r}
`,
			alter: func(r map[string]map[string]string) {
				for _, m := range r {
					m["Stress"] = "SKIP"
				}
			},
			code: 2, want: "problem: Stress passed in no mode",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			runs := parityRuns()
			if tc.alter != nil {
				tc.alter(runs)
			}
			file := tc.file
			if file == "" {
				file = parityFile
			}
			code, out := runParity(t, file, runs)
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, want %d and %q in:\n%s", code, tc.code, tc.want, out)
			}
		})
	}
}

// The latest run counts, whichever file it is in.
func TestParityTakesTheLatestRun(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	args := make([]string, 0, 2)
	for _, r := range []struct {
		dir    string
		status string
		at     int64
	}{{"new", "FAIL", 200}, {"old", "PASS", 100}} {
		if err := runstore.New(filepath.Join(dir, r.dir)).Append(
			runstore.Record{Scenario: "S", Mode: "a", Status: r.status, AtUnix: r.at},
		); err != nil {
			t.Fatal(err)
		}
		args = append(args, "-from="+filepath.Join(dir, r.dir, "history.jsonl"))
	}
	for _, order := range [][]string{args, {args[1], args[0]}} {
		var b bytes.Buffer
		c := &HistoryCommand{Meta{UI: cli.NewMockUi(), Out: &b}}
		if code := c.Run(
			append([]string{"-coverage", "-by-mode"}, order...),
		); code != 0 ||
			!strings.Contains(b.String(), "a=FAIL") {
			t.Errorf("%v: exit %d, want the newer FAIL in:\n%s", order, code, b.String())
		}
	}
}

// A history that is named and not there is an error, not an empty one.
func TestHistoryFromAMissingFile(t *testing.T) {
	ui := cli.NewMockUi()
	c := &HistoryCommand{Meta{UI: ui, Out: &bytes.Buffer{}}}
	if code := c.Run([]string{"-from=" + filepath.Join(t.TempDir(), "none.jsonl")}); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if got := c.Run([]string{"-coverage", "-parity=x.yaml"}); got != 1 {
		t.Errorf("-parity without -by-mode: exit %d, want 1", got)
	}
}

func TestParityFileErrors(t *testing.T) {
	for name, tc := range map[string]struct{ file, want string }{
		"one mode":         {"modes: [a]\nscenarios: [S]\n", "at least two"},
		"no scenarios":     {"modes: [a, b]\n", "none are named"},
		"a mode twice":     {"modes: [a, a]\nscenarios: [S]\n", "named twice"},
		"an unknown key":   {"modes: [a, b]\nscenarios: [S]\nignore: [S]\n", "ignore"},
		"unknown scenario": {"modes: [a, b]\nscenarios: [S]\ndifferences: [{scenario: T, mode: a, status: SKIP, reason: r}]\n", "not one of the scenarios"},
		"unknown mode":     {"modes: [a, b]\nscenarios: [S]\ndifferences: [{scenario: S, mode: c, status: SKIP, reason: r}]\n", "not one of the modes"},
		"no reason":        {"modes: [a, b]\nscenarios: [S]\ndifferences: [{scenario: S, mode: a, status: SKIP}]\n", "no reason"},
		"a missing run":    {"modes: [a, b]\nscenarios: [S]\ndifferences: [{scenario: S, mode: a, status: missing, reason: r}]\n", "not FAIL or SKIP"},
		"listed twice":     {"modes: [a, b]\nscenarios: [S]\ndifferences: [{scenario: S, mode: a, status: SKIP, reason: r}, {scenario: S, mode: a, status: FAIL, reason: r}]\n", "listed twice"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseParity([]byte(tc.file)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// The workflow's own files: the backends the check compares are the backends
// its backends.yaml defines, so neither can gain one the other lacks.
func TestParityWorkflowFiles(t *testing.T) {
	p, err := loadParity("../test/parity/parity.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f, err := backends.Load(t.Context(), os.DirFS("../test/parity"), backends.FileName())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Modes) != len(f.Backends) {
		t.Errorf("parity.yaml compares %v; backends.yaml has %v", p.Modes, slices.Sorted(maps.Keys(f.Backends)))
	}
	for _, m := range p.Modes {
		if _, ok := f.Backends[m]; !ok {
			t.Errorf("parity.yaml compares backend %s, which backends.yaml does not define", m)
		}
	}
}
