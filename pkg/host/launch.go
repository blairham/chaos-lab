// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"fmt"
	"time"

	"github.com/blairham/plugin-registry/family"
	"github.com/blairham/plugin-registry/launch"
	goplugin "github.com/hashicorp/go-plugin"
)

// Plugins are launched by plugin-registry's shared host (package launch):
// the handshake with the family's cookie, the protocol negotiated from the
// family's versions, the plugin's stderr, exit detection and shutdown.

// start launches the plugin at path as fam, dispensed under key through p.
// env is added to its environment and timeout bounds the handshake (0 is
// go-plugin's default).
func (m *Manager) start(
	fam family.Family, p goplugin.Plugin, key, path string, env []string, timeout time.Duration,
) (*launch.Plugin, error) {
	return m.launcher().Launch(context.Background(), launch.Spec{
		Family: fam, Plugin: p, Dispense: key, Path: path, Env: env, StartTimeout: timeout,
	})
}

// launcher is the launch.Manager for scenarios and extensions. One made
// after Close is closed at once, so whatever it starts is stopped as soon
// as it has handshaken.
func (m *Manager) launcher() *launch.Manager {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.plugins == nil {
		name := m.name
		if name == "" {
			name = DefaultName
		}
		opts := launch.Options{Host: name, Stderr: m.stderr, Logger: hclogAdapter()}
		if opts.Stderr == nil {
			opts.Stderr = discard{}
		}
		m.plugins = launch.New(opts)
		if m.closed {
			m.plugins.Close()
		}
	}
	return m.plugins
}

// discard is where a plugin's stderr goes when the manager was given none.
type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// as is the plugin's client as a T, or an error naming what the plugin is
// not; the plugin is stopped then.
func as[T any](p *launch.Plugin, what string) (T, error) {
	t, err := launch.As[T](p)
	if err != nil {
		p.Kill()
		return t, fmt.Errorf("plugin does not implement %s", what)
	}
	return t, nil
}

// Close stops every plugin process the manager started (scenarios and
// extensions), all at once, and returns when they are gone. Always call it
// on shutdown: go-plugin does not reap subprocesses automatically. It is safe
// to call more than once and from another goroutine, such as a signal handler,
// while plugins are still loading; one still handshaking is stopped as soon
// as it has handshaken, or exits by itself once this process is gone
// (sdk/go/hostwatch).
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	lm := m.plugins
	m.mu.Unlock()
	if lm != nil {
		lm.Close()
	}
}
