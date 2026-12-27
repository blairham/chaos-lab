// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blairham/plugin-registry/address"
	"github.com/blairham/plugin-registry/artifact"
	"github.com/blairham/plugin-registry/devconfig"
	"github.com/blairham/plugin-registry/host"
	"github.com/blairham/plugin-registry/publish"
	"github.com/blairham/plugin-registry/signature"
	"github.com/blairham/plugin-registry/source"
	"github.com/blairham/plugin-registry/version"
)

// registryProject is a project whose config requires the provider "fake",
// published dev-signed to a local OCI layout that mirrors ghcr.io/blairham,
// with this machine's dev file trusting the key. Nothing touches the network
// or the real home directory.
type registryProject struct {
	dir    string // the project: chaos-lab.yaml, and chaos-lab.lock once resolved
	layout string // the mirror
	data   string // XDG_DATA_HOME: the plugins land in data/chaos-lab/plugins/registry
}

func newRegistryProject(t *testing.T) registryProject {
	t.Helper()
	p := registryProject{dir: t.TempDir(), layout: t.TempDir(), data: t.TempDir()}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", p.data)
	t.Setenv("CHAOS_LAB_DEV_OVERRIDES", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("CI", "") // CI freezes the lock; these tests write one
	t.Setenv(ConfigEnv, "")
	t.Setenv(PluginDirEnv, t.TempDir())

	priv, pub, err := signature.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kp, err := signature.LoadKeypair(priv)
	if err != nil {
		t.Fatal(err)
	}
	pubPath := filepath.Join(t.TempDir(), "dev-key.pub.pem")
	if err = os.WriteFile(pubPath, pub, 0o600); err != nil {
		t.Fatal(err)
	}
	devPath, err := devconfig.Path(Name)
	if err != nil {
		t.Fatal(err)
	}
	f, err := devconfig.Load(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Trust(registryNamespace, pubPath); err != nil {
		t.Fatal(err)
	}
	if err = f.Save(devPath); err != nil {
		t.Fatal(err)
	}

	a, err := address.Parse("blairham/chaos-lab/provider/fake", address.Defaults{})
	if err != nil {
		t.Fatal(err)
	}
	dst, err := source.Open(t.Context(), source.LayoutScheme+p.layout, a.Repository(), source.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v, err := version.Parse("0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	plat := artifact.Platform{OS: host.Platform().OS, Architecture: host.Platform().Architecture}
	_, err = publish.Publish(t.Context(), publish.Options{
		Target:   dst,
		Signer:   signature.KeySigner{Keypair: kp},
		Address:  a,
		Version:  v,
		Protocol: 1,
		Binaries: []artifact.Binary{{Platform: plat, Data: []byte("#!/bin/sh\nexit 0\n")}},
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := "requires:\n  providers:\n    chaos-lab/provider/fake: \"~> 0.1\"\n" +
		"mirrors:\n  ghcr.io/blairham: " + source.LayoutScheme + p.layout + "\n" +
		"modes:\n  local: {provider: fake}\n"
	if err = os.WriteFile(filepath.Join(p.dir, configFile), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(p.dir)
	return p
}

func registryCLI(t *testing.T, want int, args ...string) (string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	if code := RunCustom(args, strings.NewReader(""), &out, &errOut); code != want {
		t.Fatalf("chaos-lab %s: exit %d, want %d\nstdout: %s\nstderr: %s",
			strings.Join(args, " "), code, want, out.String(), errOut.String())
	}
	return out.String(), errOut.String()
}

// TestRequiredProviderComesFromTheRegistry: a mode's provider that the config
// requires is resolved, verified and pinned on first use, and runs from the
// cache, not from the plugin dir or PATH.
func TestRequiredProviderComesFromTheRegistry(t *testing.T) {
	p := newRegistryProject(t)
	out, errOut := registryCLI(t, 0, "modes")
	if !strings.Contains(errOut, "locked ghcr.io/blairham/chaos-lab/provider/fake 0.1.0") {
		t.Fatalf("first use did not pin the provider: %s", errOut)
	}
	if !strings.Contains(out, p.data) {
		t.Fatalf("the mode's provider is not the downloaded one:\n%s", out)
	}
	// It runs from a path that names it, in the plugin store every
	// plugin-registry host shares.
	named := filepath.Join(
		p.data,
		"plugin-registry",
		"plugins",
		"blairham",
		"chaos-lab-provider",
		"fake",
		"0.1.0",
		"fake-provider",
	)
	if !strings.Contains(out, named) {
		t.Fatalf("the provider does not run from %s:\n%s", named, out)
	}
	lock, err := os.ReadFile(filepath.Join(p.dir, lockFile))
	if err != nil {
		t.Fatalf("no lock beside the config: %v", err)
	}
	if !strings.Contains(string(lock), "version: 0.1.0") {
		t.Fatalf("lock:\n%s", lock)
	}
	path, _ := registryCLI(t, 0, "providers", "path", "chaos-lab/provider/fake")
	if !strings.Contains(out, strings.TrimSpace(path)) {
		t.Fatalf("providers path %q is not what modes found:\n%s", path, out)
	}

	// The lock now answers; a frozen run (CI) uses it and writes nothing.
	t.Setenv("CI", "true")
	if out2, _ := registryCLI(t, 0, "modes"); out2 != out {
		t.Fatalf("frozen run found something else:\n%s\nwant:\n%s", out2, out)
	}
}

// TestFrozenRunRefusesAnUnlockedProvider: in CI a required provider the lock
// lacks is an error naming it, never a resolve.
func TestFrozenRunRefusesAnUnlockedProvider(t *testing.T) {
	p := newRegistryProject(t)
	t.Setenv("CI", "true")
	out, errOut := registryCLI(t, 1, "modes")
	if !strings.Contains(out, "not found") || strings.Contains(out, p.data) {
		t.Fatalf("frozen modes resolved anyway:\n%s\n%s", out, errOut)
	}
	if _, err := os.Stat(filepath.Join(p.dir, lockFile)); err == nil {
		t.Fatal("a frozen run wrote the lock")
	}
}

// TestUnrequiredProviderStillComesFromThePluginDir: a provider the config does
// not require is taken from the plugin dir when it is there (Terraform's
// -plugin-dir), before the registry is asked.
func TestUnrequiredProviderStillComesFromThePluginDir(t *testing.T) {
	newRegistryProject(t)
	bin := filepath.Join(os.Getenv(PluginDirEnv), "other-provider")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // an executable test plugin
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "c.yaml")
	raw, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(cfg, append(raw, []byte("  other: {provider: other}\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut := registryCLI(t, 0, "modes", "-config", cfg)
	if !strings.Contains(out, bin) {
		t.Fatalf("other was not found in the plugin dir:\n%s", out)
	}
	if strings.Contains(errOut, "provider other") {
		t.Fatalf("the registry was asked for a provider the plugin dir has: %s", errOut)
	}
}

// unrequiredConfig is the registry project's config with requires.providers
// dropped: the mode still names fake, which the mirror publishes.
func unrequiredConfig(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(raw), "requires:\n  providers:\n    chaos-lab/provider/fake: \"~> 0.1\"\n", "", 1)
	if cfg == string(raw) {
		t.Fatal("the config's requires block was not removed")
	}
	if err = os.WriteFile(configFile, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestUnrequiredProviderComesFromTheRegistry: a provider the config uses
// without requiring, and the plugin dir lacks, is required implicitly at the
// newest version and pinned, as Terraform does for an undeclared provider.
// Nothing on PATH is looked at, even a provider of that name.
func TestUnrequiredProviderComesFromTheRegistry(t *testing.T) {
	p := newRegistryProject(t)
	unrequiredConfig(t)
	onPath := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(onPath, "fake-provider"),
		[]byte("#!/bin/sh\n"),
		0o700,
	); err != nil { //nolint:gosec // an executable test plugin
		t.Fatal(err)
	}
	t.Setenv("PATH", onPath+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, errOut := registryCLI(t, 0, "modes")
	if !strings.Contains(errOut, "provider fake is not in requires.providers") ||
		!strings.Contains(errOut, "locked ghcr.io/blairham/chaos-lab/provider/fake 0.1.0") {
		t.Fatalf("the undeclared provider was not announced and pinned: %s", errOut)
	}
	if strings.Contains(out, onPath) || !strings.Contains(out, p.data) {
		t.Fatalf("the mode's provider is not the downloaded one:\n%s", out)
	}
	lock, err := os.ReadFile(filepath.Join(p.dir, lockFile))
	if err != nil {
		t.Fatalf("no lock beside the config: %v", err)
	}
	if !strings.Contains(string(lock), "version: 0.1.0") || !strings.Contains(string(lock), implicitConstraint) {
		t.Fatalf("lock:\n%s", lock)
	}

	// Pinned, a frozen run (CI) uses the lock and finds the same binary.
	t.Setenv("CI", "true")
	if out2, _ := registryCLI(t, 0, "modes"); out2 != out {
		t.Fatalf("frozen run found something else:\n%s\nwant:\n%s", out2, out)
	}
}

// TestFrozenRunRefusesAnUnlockedUndeclaredProvider: in CI an undeclared
// provider the lock lacks is an error naming it, never a download.
func TestFrozenRunRefusesAnUnlockedUndeclaredProvider(t *testing.T) {
	p := newRegistryProject(t)
	unrequiredConfig(t)
	t.Setenv("CI", "true")
	out, errOut := registryCLI(t, 1, "modes")
	if !strings.Contains(out, "not found") || strings.Contains(out, p.data) {
		t.Fatalf("frozen modes resolved anyway:\n%s\n%s", out, errOut)
	}
	if _, err := os.Stat(filepath.Join(p.dir, lockFile)); err == nil {
		t.Fatal("a frozen run wrote the lock")
	}
}

func TestRequiresMustNameChaosLabProviders(t *testing.T) {
	for _, tc := range []struct{ req, want string }{
		{`kind-compose/provider/x: "1.0.0"`, "is not a chaos-lab provider"},
		{`chaos-lab/scenario/x: "1.0.0"`, "is not a chaos-lab provider"},
		{`chaos-lab/provider/x: "not a range"`, "chaos-lab/provider/x"},
	} {
		_, err := parseConfig([]byte("requires:\n  providers:\n    " + tc.req + "\n"))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.req, err, tc.want)
		}
	}
	if _, err := parseConfig([]byte("trust:\n  - namespace: acme\n")); err == nil {
		t.Error("a trust entry without issuer and identity parsed")
	}
}
