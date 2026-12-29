// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	cpplugin "github.com/blairham/cluster-providers/plugin"
	"github.com/blairham/plugin-registry/family"
	"github.com/blairham/plugin-registry/host"
	"github.com/blairham/plugin-registry/hostcmd"
	engineplugin "github.com/blairham/stack-spec/plugin"
	"github.com/hashicorp/cli"

	"github.com/blairham/chaos-lab/internal/environment"
	"github.com/blairham/chaos-lab/internal/runstore"
)

// The plugins the cluster-providers runtime launches (cluster providers,
// add-ons and stack engines that are not compiled in) come from the plugin
// registry (github.com/blairham/plugin-registry): resolved,
// signature-verified and pinned in chaos-lab.lock on first use, then run
// from the store every plugin-registry host shares. Their ranges are
// environment.DefaultPlugins, which a backends file's plugins: entries
// replace. PATH is never read.
const (
	// registryNamespace completes a short address: cluster/provider/k3s.
	registryNamespace = "blairham"
	// lockFile is the lock's name, beside the config, else in the working
	// directory.
	lockFile = "chaos-lab.lock"
	// providersGroup holds the registry's plugin commands: providers list.
	providersGroup = "providers"
)

// pluginHost is plugin-registry's host.
type pluginHost = host.Host

// registryHost is the plugin registry host for a run in dir: the default
// plugins, and the plugins: entries of dir's backends.yaml and the user's,
// a later one replacing an earlier one for the same plugin. The lock sits
// beside the config, or in dir when there is none.
func (m Meta) registryHost(cfg *Config, cfgPath, dir string) (*host.Host, error) {
	lock := filepath.Join(dir, lockFile)
	if cfgPath != "" {
		lock = filepath.Join(filepath.Dir(cfgPath), lockFile)
	}
	h := &host.Host{
		Name:      Name,
		Version:   Version,
		Namespace: registryNamespace,
		LockPath:  lock,
		Stderr:    m.Err,
		Families:  []family.Family{cpplugin.ProviderFamily(), cpplugin.AddonFamily(), engineplugin.Family()},
		Requires:  map[string]string{},
	}
	if cfg != nil {
		h.Mirrors = cfg.Mirrors
		for _, t := range cfg.Trust {
			h.Trust = append(h.Trust, host.Trust{Namespace: t.Namespace, Issuer: t.Issuer, Identity: t.Identity})
		}
	}
	project, user, err := environment.Files(context.Background(), dir)
	if err != nil {
		return nil, err
	}
	for _, layer := range []map[string]string{environment.DefaultPlugins, environment.FilePlugins(project, user)} {
		if err := require(h, layer); err != nil {
			return nil, err
		}
	}
	if err := h.LoadDev(); err != nil {
		return nil, err
	}
	return h, nil
}

// require adds layer's constraints to h's requires, each replacing any
// entry that names the same plugin by another spelling (short or full).
func require(h *host.Host, layer map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(layer)) {
		a, err := h.Parse(k)
		if err != nil {
			return fmt.Errorf("plugin %s: %w", k, err)
		}
		for have := range h.Requires {
			if b, perr := h.Parse(have); perr == nil && b == a {
				delete(h.Requires, have)
			}
		}
		h.Requires[k] = layer[k]
	}
	return nil
}

// registryCommands are the plugin registry's shared commands (init, update,
// providers list/search/path/mirror, cache prune, dev ...), each reading the
// config from its default location and the backends files of the working
// directory.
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
			wd, err := os.Getwd()
			if err != nil {
				return nil, err
			}
			return meta.registryHost(cfg, path, wd)
		},
	})
}

// lockedPlugins is what the lock pinned when the run started, for its record.
// A missing or unreadable lock records nothing: the record is not the place
// to fail a run that has already happened.
func lockedPlugins(h *host.Host) []runstore.Plugin {
	if h == nil {
		return nil
	}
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
