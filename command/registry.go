// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/blairham/plugin-registry/family"
	"github.com/blairham/plugin-registry/host"
	"github.com/blairham/plugin-registry/hostcmd"
	"github.com/hashicorp/cli"

	hhost "github.com/blairham/chaos-lab/internal/host"
	"github.com/blairham/chaos-lab/internal/runstore"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Providers come from the plugin registry (github.com/blairham/plugin-registry),
// the way Terraform installs providers: resolved, signature-verified and
// pinned in chaos-lab.lock on first use, then run from chaos-lab's plugin
// directory. A provider the config requires is resolved within its range. One
// it does not require, and the plugin dir lacks, is required implicitly at
// the newest version (blairham/chaos-lab/provider/<name>), as Terraform does
// for a provider a configuration uses without declaring. PATH is never read.
const (
	// registryNamespace completes a short address: chaos-lab/provider/k3s.
	registryNamespace = "blairham"
	// providerKind is the registry's name for a provider plugin.
	providerKind = "provider"
	// lockFile is the lock's name, beside the config that requires providers.
	lockFile = "chaos-lab.lock"
	// providersGroup holds the registry's plugin commands: providers list.
	providersGroup = "providers"
)

// providerAddress is the registry address of the provider a mode or -provider
// names.
func providerAddress(name string) string { return Name + "/" + providerKind + "/" + name }

// registryHost is the plugin registry host for a config. With no config it
// requires nothing, but dev overrides still apply. The lock sits beside the
// config, or in the working directory when there is none.
func (m Meta) registryHost(cfg *Config, cfgPath string) (*host.Host, error) {
	lock := lockFile
	if cfgPath != "" {
		lock = filepath.Join(filepath.Dir(cfgPath), lockFile)
	}
	h := &host.Host{
		Name:      Name,
		Version:   Version,
		Namespace: registryNamespace,
		LockPath:  lock,
		Stderr:    m.Err,
		Families:  []family.Family{chaos.ProviderFamily},
	}
	if cfg != nil {
		h.Requires, h.Mirrors = cfg.Requires, cfg.Mirrors
		for _, t := range cfg.Trust {
			h.Trust = append(h.Trust, host.Trust{Namespace: t.Namespace, Issuer: t.Issuer, Identity: t.Identity})
		}
	}
	if err := h.LoadDev(); err != nil {
		return nil, err
	}
	return h, nil
}

// providerLookup resolves a provider name through the registry host: a dev
// override or a required provider is the registry's (handled); anything else
// is left to the plugin dir, then to providerFallback.
func (m Meta) providerLookup(h *host.Host) func(name string) (string, bool, error) {
	return func(name string) (string, bool, error) {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		path, err := h.Plugin(ctx, providerAddress(name))
		if errors.Is(err, host.ErrNotRequired) {
			return "", false, nil
		}
		if err != nil {
			return "", true, err
		}
		return path, true, nil
	}
}

// implicitConstraint is what an undeclared provider is required at.
const implicitConstraint = "latest"

// providerFallback resolves a provider the config does not require and the
// plugin dir lacks: it is required implicitly at the newest version, pinned in
// the lock like any other, and announced, since `update` moves it and only
// requires.providers holds it to a range. In CI (a frozen lock) one the lock
// lacks is an error, never a download.
func (m Meta) providerFallback(h *host.Host) func(name string) (string, error) {
	return func(name string) (string, error) {
		addr := providerAddress(name)
		reqs := make(map[string]string, len(h.Requires)+1)
		maps.Copy(reqs, h.Requires)
		reqs[addr] = implicitConstraint
		h.Requires = reqs
		//nolint:errcheck // a notice with nowhere better to go
		fmt.Fprintf(m.Err, "chaos-lab: provider %s is not in requires.providers; "+
			"using the newest %s from the registry (require it to hold it to a range)\n", name, addr)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return h.Plugin(ctx, addr)
	}
}

// registryCommands are the plugin registry's shared commands (init, update,
// providers list/search/path/mirror, cache prune, dev ...), each reading the
// config from its default location.
func registryCommands(meta Meta) map[string]cli.CommandFactory {
	return hostcmd.Commands(hostcmd.Options{
		UI:    meta.UI,
		Out:   meta.Out,
		Name:  Name,
		Group: providersGroup,
		Host: func() (*host.Host, error) {
			cfg, path, err := loadConfig("")
			if err != nil {
				return nil, err
			}
			return meta.registryHost(cfg, path)
		},
	})
}

// providerManager is manager(dir) with providers resolved through the plugin
// registry host for cfg. The host is returned for the run record.
func (m Meta) providerManager(dir string, cfg *Config, cfgPath string) (*hhost.Manager, *host.Host, error) {
	h, err := m.registryHost(cfg, cfgPath)
	if err != nil {
		return nil, nil, err
	}
	mgr := m.manager(dir)
	mgr.SetProviderLookup(m.providerLookup(h))
	mgr.SetProviderFallback(m.providerFallback(h))
	mgr.SetProviderEnv(h.PluginEnv())
	return mgr, h, nil
}

// lenientConfig reads the config for its requirements when a command does not
// otherwise need it: a broken config must not stop a run that named its
// provider, so it is warned about and treated as no config.
func (m Meta) lenientConfig(flag string) (*Config, string) {
	cfg, path, err := loadConfig(flag)
	if err != nil {
		m.UI.Warn("chaos-lab: ignoring the config's requires.providers: " + err.Error())
		return nil, ""
	}
	return cfg, path
}

// lockedPlugins is what the lock pinned when the run started, for its record.
// A missing or unreadable lock records nothing: the record is not the place
// to fail a run that has already happened.
func lockedPlugins(h *host.Host) []runstore.Plugin {
	l, err := h.Lock()
	if err != nil || l == nil {
		return nil
	}
	out := make([]runstore.Plugin, 0, len(l.Plugins))
	for _, a := range slices.Sorted(maps.Keys(l.Plugins)) {
		e := l.Plugins[a]
		out = append(out, runstore.Plugin{Address: a, Version: e.Version, Digest: string(e.Digest)})
	}
	return out
}
