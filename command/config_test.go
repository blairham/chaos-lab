// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/tabwriter"

	"github.com/blairham/stack-spec/backends"

	"github.com/blairham/chaos-lab/internal/host"
	"github.com/blairham/chaos-lab/internal/runstore"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// touch makes an empty file at path, and its directory.
func touch(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := RunCustom(args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestParseConfig(t *testing.T) {
	cfg, err := parseConfig([]byte(`mirrors: {ghcr.io/blairham: registry.example/blairham}
trust:
  - {namespace: blairham, issuer: https://issuer.example, identity: ^https://github.com/blairham/}
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mirrors["ghcr.io/blairham"] != "registry.example/blairham" || len(cfg.Trust) != 1 {
		t.Fatalf("cfg = %+v", cfg)
	}
}

// The example shipped in examples/ must stay a valid config.
func TestExampleConfigParses(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "examples", "chaos-lab.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseConfig(raw); err != nil {
		t.Fatalf("examples/chaos-lab.yaml: %v", err)
	}
}

// The example backends.yaml shipped in examples/ must decode.
func TestExampleBackendsDecode(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "examples", "backends.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := backends.Decode("backends.yaml", raw)
	if err != nil {
		t.Fatalf("examples/backends.yaml: %v", err)
	}
	if f.Default == "" || len(f.Backends) == 0 {
		t.Fatalf("examples/backends.yaml has no default backend: %+v", f)
	}
}

func TestParseConfigRejectsMalformed(t *testing.T) {
	for name, yml := range map[string]string{
		"unknown top level": "mirror: {a: b}",
		"incomplete trust":  "trust: [{namespace: blairham}]",
		"not yaml":          "mirrors: [unterminated",
	} {
		if _, err := parseConfig([]byte(yml)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// A config from before v0.14.0 is refused with a backends.yaml that keeps
// what its modes chose, never read as if its modes were not there.
func TestOldConfigIsAMigrationError(t *testing.T) {
	_, err := parseConfig([]byte(`requires:
  providers: {chaos-lab/provider/kind-compose: "~> 0.7"}
default-mode: local
modes:
  local:     { provider: kind-compose, options: { target: kind } }
  container: { provider: k3s }
`))
	if err == nil {
		t.Fatal("a config with modes parsed")
	}
	for _, want := range []string{
		"removed in v0.14.0",
		"docs/migrating-from-providers.md",
		"default: local\n",
		"  container:\n    # was provider k3s: set this provider's options from its reference\n" +
			"    cluster: {provider: k3s}\n",
		"  local:\n    # was provider kind-compose, target=kind: set this provider's options from its reference\n" +
			"    cluster: {provider: kind}\n    addons: [{name: chaosmesh}, {name: prometheus}]\n",
		"-backend <name> instead of -mode <name>",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q:\n%s", want, err)
		}
	}
	// The snippet is a backends.yaml: what it says decodes.
	snippet := err.Error()[strings.Index(err.Error(), "default: local"):strings.Index(err.Error(), "\nThen delete")]
	if _, derr := backends.Decode("backends.yaml", []byte(snippet)); derr != nil {
		t.Errorf("the snippet does not decode: %v\n%s", derr, snippet)
	}
	for name, yml := range map[string]string{
		"requires alone":     "requires: {providers: {}}",
		"default-mode alone": "default-mode: local",
	} {
		if _, err := parseConfig([]byte(yml)); err == nil || !strings.Contains(err.Error(), "removed in v0.14.0") {
			t.Errorf("%s: %v, want a migration error", name, err)
		}
	}
}

// The options of the provider plugins are a migration error, before
// anything starts.
func TestRemovedRunOptionsAreMigrationErrors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{
		{"-mode", "local"},
		{"-m", "local"},
		{"-mode-opt", "a=b"},
		{"-provider", "kind-compose"},
		{"-provider-opt", "a=b"},
	} {
		code, _, stderr := runCLI(t, append([]string{"run", "-s", "S"}, args...)...)
		if code != 1 || !strings.Contains(stderr, "removed in v0.14.0") || !strings.Contains(stderr, "-backend") {
			t.Errorf("%v: exit %d, stderr %q", args, code, stderr)
		}
	}
}

func TestAttachNameNeedsAttach(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	code, _, stderr := runCLI(t, "run", "-s", "S", "-attach-name", "shop")
	if code != 1 || !strings.Contains(stderr, "-attach-name needs -attach") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestAttachOwnerNeedsAttachName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	code, _, stderr := runCLI(t, "run", "-s", "S", "-attach", "-attach-owner", "chaos-lab")
	if code != 1 || !strings.Contains(stderr, "-attach-owner needs -attach-name") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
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
	xdgFile := touch(t, filepath.Join(xdg, "chaos-lab", "config.yaml"))
	if p, _ := configPath(""); p != xdgFile {
		t.Fatalf("got %q, want the XDG config %q", p, xdgFile)
	}
	if err := os.MkdirAll(work, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	touch(t, filepath.Join(work, configFile))
	if p, _ := configPath(""); p != configFile {
		t.Fatalf("got %q, want ./%s over the XDG config", p, configFile)
	}
	envFile := touch(t, filepath.Join(root, "env.yaml"))
	t.Setenv(ConfigEnv, envFile)
	if p, _ := configPath(""); p != envFile {
		t.Fatalf("got %q, want $%s", p, ConfigEnv)
	}
	flagFile := touch(t, filepath.Join(root, "flag.yaml"))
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

// The record's mode is the backend's name, so -by-mode compares backends.
func TestRecordCarriesTheBackend(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	c := &RunCommand{}
	res := &host.RunResult{
		Scenario: "S",
		Status:   chaos.Status_STATUS_PASS,
		Backend:  host.Backend{Provider: "kind", Target: "kube"},
	}
	pins := []runstore.Plugin{{Address: "ghcr.io/blairham/cluster/addon/chaosmesh", Version: "0.0.1", Digest: "sha256:ab"}}
	c.record(res, "backend:local", "local", pins)
	c.record(res, "attach:kind-dev", "", nil)
	recs, err := runstore.New(filepath.Join(home, ".chaos-lab")).Recent(0)
	if err != nil || len(recs) != 2 {
		t.Fatalf("recs = %+v, %v", recs, err)
	}
	if recs[1].Mode != "local" || recs[0].Mode != "" || recs[1].Provider != "kind" {
		t.Fatalf("modes = %q, %q (provider %q)", recs[1].Mode, recs[0].Mode, recs[1].Provider)
	}
	if len(recs[1].Plugins) != 1 || recs[1].Plugins[0] != pins[0] || recs[0].Plugins != nil {
		t.Fatalf("plugins = %+v, %+v", recs[1].Plugins, recs[0].Plugins)
	}
}

func TestHistoryCoverageByMode(t *testing.T) {
	recs := []runstore.Record{ // newest first
		{Scenario: "A", Status: "PASS", Mode: "local", Provider: "kind", TargetKind: "kube"},
		{Scenario: "A", Status: "FAIL", Mode: "remote", Provider: "existing", TargetKind: "kube"},
		{Scenario: "A", Status: "SKIP", Mode: "local", Provider: "kind", TargetKind: "kube"},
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
		{Scenario: "A", Status: "PASS", Mode: "local", Provider: "kind", TargetKind: "kube"},
		{Scenario: "A", Status: "PASS", Mode: "remote", Provider: "kind", TargetKind: "kube"},
	} {
		if err := store.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	code, out, _ := runCLI(t, "history", "-coverage", "-by-mode")
	if got := strings.Join(strings.Fields(out), " "); code != 0 || !strings.Contains(got, "A local=PASS remote=PASS") {
		t.Fatalf("exit %d, out %q", code, out)
	}
	if _, out, _ := runCLI(t, "history", "-coverage"); !strings.Contains(out, "kind/kube=PASS") {
		t.Fatalf("without -by-mode, coverage is by backend: %q", out)
	}
}

func TestHistoryByModeNeedsCoverage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if code, _, stderr := runCLI(t, "history", "-by-mode"); code != 1 || !strings.Contains(stderr, "needs -coverage") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}
