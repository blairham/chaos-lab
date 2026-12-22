// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"text/tabwriter"

	"github.com/blairham/chaos-lab/internal/host"
	"github.com/blairham/chaos-lab/internal/runstore"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

const exampleConfig = `default-mode: local
modes:
  local:     { provider: kind-compose, options: { target: kind } }
  remote:    { provider: kind-compose, options: { context: dev-eks, replicas: 2, verbose: true } }
  container: { provider: k3s }
`

func exampleCfg(t *testing.T) *Config {
	t.Helper()
	cfg, err := parseConfig([]byte(exampleConfig))
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	return cfg
}

func TestParseConfig(t *testing.T) {
	cfg := exampleCfg(t)
	if cfg.DefaultMode != "local" || len(cfg.Modes) != 3 {
		t.Fatalf("cfg = %+v", cfg)
	}
	want := map[string]string{"context": "dev-eks", "replicas": "2", "verbose": "true"}
	if r := cfg.Modes["remote"]; r.Provider != "kind-compose" || !reflect.DeepEqual(r.Options, want) {
		t.Fatalf("remote = %+v, want options %v", r, want)
	}
	if c := cfg.Modes["container"]; c.Provider != "k3s" || len(c.Options) != 0 {
		t.Fatalf("container = %+v", c)
	}
}

// The example shipped in examples/ must stay a valid config.
func TestExampleConfigParses(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "examples", "chaos-lab.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := parseConfig(raw)
	if err != nil {
		t.Fatalf("examples/chaos-lab.yaml: %v", err)
	}
	if _, ok := cfg.Modes[cfg.DefaultMode]; !ok || cfg.DefaultMode == "" {
		t.Fatalf("default-mode %q is not a mode", cfg.DefaultMode)
	}
}

func TestParseConfigRejectsMalformed(t *testing.T) {
	for name, yml := range map[string]string{
		"unknown field":      "modes: {local: {provider: p, option: {a: b}}}",
		"unknown top level":  "default_mode: local\nmodes: {local: {provider: p}}",
		"no provider":        "modes: {local: {options: {a: b}}}",
		"non-scalar option":  "modes: {local: {provider: p, options: {a: [1, 2]}}}",
		"default not a mode": "default-mode: remote\nmodes: {local: {provider: p}}",
		"not yaml":           "modes: [unterminated",
	} {
		if _, err := parseConfig([]byte(yml)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The lookup order is the flag, $CHAOS_LAB_CONFIG, ./chaos-lab.yaml, then
// $XDG_CONFIG_HOME/chaos-lab/config.yaml; each one shadows those after it.
func TestConfigLookupOrder(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	xdg := filepath.Join(root, "xdg")
	t.Chdir(t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", root)
	t.Setenv(ConfigEnv, "")

	if p, err := configPath(""); err != nil || p != "" {
		t.Fatalf("no config anywhere: %q, %v", p, err)
	}
	xdgFile := writeFile(t, filepath.Join(xdg, "chaos-lab", "config.yaml"), "")
	if p, _ := configPath(""); p != xdgFile {
		t.Fatalf("got %q, want the XDG config %q", p, xdgFile)
	}
	if err := os.MkdirAll(work, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	writeFile(t, filepath.Join(work, configFile), "")
	if p, _ := configPath(""); p != configFile {
		t.Fatalf("got %q, want ./%s over the XDG config", p, configFile)
	}
	envFile := writeFile(t, filepath.Join(root, "env.yaml"), "")
	t.Setenv(ConfigEnv, envFile)
	if p, _ := configPath(""); p != envFile {
		t.Fatalf("got %q, want $%s", p, ConfigEnv)
	}
	flagFile := writeFile(t, filepath.Join(root, "flag.yaml"), "")
	if p, _ := configPath(flagFile); p != flagFile {
		t.Fatalf("got %q, want the -config file", p)
	}
	// A file that was named must exist: falling back would run somewhere else.
	if _, err := configPath(filepath.Join(root, "missing.yaml")); err == nil {
		t.Fatal("a missing -config file is not an error")
	}
	t.Setenv(ConfigEnv, filepath.Join(root, "missing.yaml"))
	if _, err := configPath(""); err == nil {
		t.Fatalf("a missing $%s file is not an error", ConfigEnv)
	}
}

func TestSelectProvider(t *testing.T) {
	cfg := exampleCfg(t)
	cases := []struct {
		want selection
		name string
		opts RunOptions
	}{
		{
			name: "named mode",
			opts: RunOptions{Mode: "remote"},
			want: selection{
				Mode:     "remote",
				Provider: "kind-compose",
				Options:  map[string]string{"context": "dev-eks", "replicas": "2", "verbose": "true"},
			},
		},
		{
			name: "default mode",
			opts: RunOptions{},
			want: selection{Mode: "local", Provider: "kind-compose", Options: map[string]string{"target": "kind"}},
		},
		{
			name: "mode-opt overrides and adds",
			opts: RunOptions{Mode: "local", ModeOpt: []string{"target=eks", "extra=1"}},
			want: selection{Mode: "local", Provider: "kind-compose", Options: map[string]string{"target": "eks", "extra": "1"}},
		},
		{
			name: "explicit provider ignores default-mode",
			opts: RunOptions{Provider: "example", ProviderOpt: []string{"a=b"}},
			want: selection{Provider: "example", Options: map[string]string{"a": "b"}},
		},
		{
			name: "attach ignores default-mode",
			opts: RunOptions{AttachOptions: AttachOptions{Attach: true}},
			want: selection{Options: map[string]string{}},
		},
		{
			name: "mode with attach uses the mode's provider",
			opts: RunOptions{Mode: "container", AttachOptions: AttachOptions{Attach: true}},
			want: selection{Mode: "container", Provider: "k3s", Options: map[string]string{}},
		},
	}
	for _, tc := range cases {
		got, err := selectProvider(tc.opts, cfg, "chaos-lab.yaml")
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// No config and nothing named: the run's own error says what to name.
	if got, err := selectProvider(RunOptions{}, nil, ""); err != nil || got.Provider != "" || got.Mode != "" {
		t.Errorf("no config: %+v, %v", got, err)
	}
}

func TestSelectProviderErrors(t *testing.T) {
	cfg := exampleCfg(t)
	cases := []struct {
		cfg  *Config
		name string
		want string
		opts RunOptions
	}{
		{name: "mode and provider", opts: RunOptions{Mode: "local", Provider: "example"}, cfg: cfg, want: "conflicts"},
		{
			name: "mode and provider-opt",
			opts: RunOptions{Mode: "local", ProviderOpt: []string{"a=b"}},
			cfg:  cfg,
			want: "conflicts",
		},
		{name: "default mode and provider-opt", opts: RunOptions{ProviderOpt: []string{"a=b"}}, cfg: cfg, want: "conflicts"},
		{name: "unknown mode", opts: RunOptions{Mode: "nope"}, cfg: cfg, want: `unknown mode "nope"`},
		{name: "no config", opts: RunOptions{Mode: "local"}, cfg: nil, want: "no config file"},
		{
			name: "mode-opt without a mode",
			opts: RunOptions{Provider: "example", ModeOpt: []string{"a=b"}},
			cfg:  cfg,
			want: "needs a mode",
		},
		{
			name: "malformed mode-opt",
			opts: RunOptions{Mode: "local", ModeOpt: []string{"novalue"}},
			cfg:  cfg,
			want: "want key=value",
		},
	}
	for _, tc := range cases {
		_, err := selectProvider(tc.opts, tc.cfg, "chaos-lab.yaml")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one containing %q", tc.name, err, tc.want)
		}
	}
	// The unknown-mode error lists what is configured.
	_, err := selectProvider(RunOptions{Mode: "nope"}, cfg, "chaos-lab.yaml")
	if !strings.Contains(err.Error(), "container, local, remote") {
		t.Errorf("err = %v, want the configured modes listed", err)
	}
}

// A run that names its provider never reads the config, so a broken config
// file cannot stop it.
func TestNeedsConfig(t *testing.T) {
	for _, tc := range []struct {
		opts RunOptions
		want bool
	}{
		{opts: RunOptions{}, want: true},
		{opts: RunOptions{Mode: "local"}, want: true},
		{opts: RunOptions{Provider: "example"}, want: false},
		{opts: RunOptions{AttachOptions: AttachOptions{Attach: true}}, want: false},
	} {
		if got := needsConfig(tc.opts); got != tc.want {
			t.Errorf("needsConfig(%+v) = %t, want %t", tc.opts, got, tc.want)
		}
	}
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := RunCustom(args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestRunModeErrorsExitOne(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(ConfigEnv, "")
	// A provider the plugin dir lacks falls through to the registry; a frozen
	// lock makes that an error instead of a download.
	t.Setenv("CI", "true")
	t.Chdir(t.TempDir())
	good := writeFile(t, filepath.Join(t.TempDir(), "c.yaml"), exampleConfig)
	bad := writeFile(t, filepath.Join(t.TempDir(), "bad.yaml"), "modes: {local: {}}")
	empty := t.TempDir()
	for _, tc := range []struct {
		want string
		args []string
	}{
		{args: []string{"run", "-s", "S", "-config", good, "-mode", "nope"}, want: `unknown mode "nope"`},
		{args: []string{"run", "-s", "S", "-config", good, "-m", "local", "-provider", "example"}, want: "conflicts"},
		{args: []string{"run", "-s", "S", "-config", bad, "-mode", "local"}, want: "names no provider"},
		{args: []string{"run", "-s", "S", "-mode", "local"}, want: "no config file"},
		{args: []string{"run", "-s", "S", "-config", good, "-mode", "container", "-plugin-dir", empty}, want: `mode container: provider "k3s" not found`},
	} {
		code, _, stderr := runCLI(t, tc.args...)
		if code != 1 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%v: exit %d, stderr %q; want 1 and %q", tc.args, code, stderr, tc.want)
		}
	}
}

func TestRecordCarriesTheMode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	c := &RunCommand{}
	res := &host.RunResult{
		Scenario: "S",
		Status:   chaos.Status_STATUS_PASS,
		Backend:  host.Backend{Provider: "kind-compose", Target: "kube"},
	}
	pins := []runstore.Plugin{{Address: "ghcr.io/blairham/chaos-lab/provider/k3s", Version: "0.1.0", Digest: "sha256:ab"}}
	c.record(res, "kind-compose", "local", pins)
	c.record(res, "kind-compose", "", nil)
	recs, err := runstore.New(filepath.Join(home, ".chaos-lab")).Recent(0)
	if err != nil || len(recs) != 2 {
		t.Fatalf("recs = %+v, %v", recs, err)
	}
	if recs[1].Mode != "local" || recs[0].Mode != "" || recs[1].Provider != "kind-compose" {
		t.Fatalf("modes = %q, %q (provider %q)", recs[1].Mode, recs[0].Mode, recs[1].Provider)
	}
	if len(recs[1].Plugins) != 1 || recs[1].Plugins[0] != pins[0] || recs[0].Plugins != nil {
		t.Fatalf("plugins = %+v, %+v", recs[1].Plugins, recs[0].Plugins)
	}
}

func TestHistoryCoverageByMode(t *testing.T) {
	recs := []runstore.Record{ // newest first
		{Scenario: "A", Status: "PASS", Mode: "local", Provider: "kind-compose", TargetKind: "kube"},
		{Scenario: "A", Status: "FAIL", Mode: "remote", Provider: "kind-compose", TargetKind: "kube"},
		{Scenario: "A", Status: "SKIP", Mode: "local", Provider: "kind-compose", TargetKind: "kube"},
		{Scenario: "B", Status: "SKIP", Mode: "container", Provider: "k3s"},
		{Scenario: "B", Status: "SKIP", Target: "attach:kind-dev"}, // no mode
	}
	var out strings.Builder
	w := tabwriter.NewWriter(&out, 0, 4, 1, ' ', 0)
	if code := writeCoverage(w, recs, recordMode, "MODE"); code != 2 {
		t.Errorf("exit = %d, want 2: B was skipped in every mode", code)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{
		"SCENARIO MODES NOTE",
		"A local=PASS remote=FAIL",
		"B -=SKIP container=SKIP skipped on every mode",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("coverage lacks %q:\n%s", want, out.String())
		}
	}
}

func TestHistoryCoverageByModeCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	store := runstore.New(filepath.Join(home, ".chaos-lab"))
	for _, r := range []runstore.Record{
		{Scenario: "A", Status: "PASS", Mode: "local", Provider: "kind-compose", TargetKind: "kube"},
		{Scenario: "A", Status: "PASS", Mode: "remote", Provider: "kind-compose", TargetKind: "kube"},
	} {
		if err := store.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	code, out, _ := runCLI(t, "history", "-coverage", "-by-mode")
	if got := strings.Join(strings.Fields(out), " "); code != 0 || !strings.Contains(got, "A local=PASS remote=PASS") {
		t.Fatalf("exit %d, out %q", code, out)
	}
	if _, out, _ := runCLI(t, "history", "-coverage"); !strings.Contains(out, "kind-compose/kube=PASS") {
		t.Fatalf("without -by-mode, coverage is by backend: %q", out)
	}
}

func TestHistoryByModeNeedsCoverage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if code, _, stderr := runCLI(t, "history", "-by-mode"); code != 1 || !strings.Contains(stderr, "needs -coverage") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestWriteModes(t *testing.T) {
	cfg := exampleCfg(t)
	find := func(name string) (string, error) {
		if name == "kind-compose" {
			return "/bin/kind-compose-provider", nil
		}
		return "", errors.New("not found")
	}
	var out strings.Builder
	w := tabwriter.NewWriter(&out, 0, 4, 1, ' ', 0)
	if code := writeModes(w, cfg, find); code != 1 {
		t.Errorf("exit = %d, want 1: k3s is not found", code)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{
		"container k3s not found -",
		"local * kind-compose /bin/kind-compose-provider target=kind",
		"remote kind-compose /bin/kind-compose-provider context=dev-eks,replicas=2,verbose=true",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("modes lacks %q:\n%s", want, out.String())
		}
	}
}

func TestModesCommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(ConfigEnv, "")
	t.Chdir(t.TempDir())
	plugins := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(plugins, "kind-compose-provider"),
		[]byte("#!/bin/sh\n"),
		0o700,
	); err != nil { //nolint:gosec // an executable stand-in
		t.Fatal(err)
	}
	cfg := writeFile(t, filepath.Join(t.TempDir(), "c.yaml"),
		"default-mode: local\nmodes: {local: {provider: kind-compose}}\n")
	code, out, stderr := runCLI(t, "modes", "-config", cfg, "-plugin-dir", plugins)
	if code != 0 || !strings.Contains(out, filepath.Join(plugins, "kind-compose-provider")) {
		t.Fatalf("exit %d, out %q, stderr %q", code, out, stderr)
	}
	bad := writeFile(t, filepath.Join(t.TempDir(), "bad.yaml"), "modes: {local: {provider: p, extra: 1}}")
	if code, _, stderr := runCLI(t, "modes", "-config", bad); code != 1 || !strings.Contains(stderr, bad) {
		t.Fatalf("malformed config: exit %d, stderr %q", code, stderr)
	}
	if code, out, _ := runCLI(t, "modes"); code != 0 || !strings.Contains(out, "no modes configured") {
		t.Fatalf("no config: exit %d, out %q", code, out)
	}
}
