// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package host discovers and runs chaos scenario plugins, and serves the host's
// Target service to them over a per-run unix socket.
//
// Discovery follows the usual go-plugin shape: scan a directory for executables with a
// fixed suffix, spawn each via hashicorp/go-plugin, handshake, and dispense the
// Scenario gRPC client. One plugin binary may serve many scenarios (enumerated
// via Scenario.List).
package host

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	hclog "github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// pluginSuffix is the filename convention for scenario plugin binaries, e.g.
// "hardkill-scenario" (likewise "-extension" and "-provider").
const pluginSuffix = "-scenario"

// Loaded is a running plugin subprocess and its Scenario client.
type Loaded struct {
	Client  chaos.ScenarioClient
	client  *goplugin.Client
	BinName string
	Path    string
}

// Manager owns the lifecycle of discovered plugins (scenarios + extensions).
type Manager struct {
	dir    string
	log    *slog.Logger
	stderr io.Writer // where plugin subprocess stderr is streamed (nil = discard)
	// lookup, when set, is asked for a provider before the plugin dir (see
	// SetProviderLookup).
	lookup func(name string) (path string, handled bool, err error)
	// fallback, when set, is asked for a provider the plugin dir lacks (see
	// SetProviderFallback).
	fallback func(name string) (path string, err error)
	// providerEnv is added to every provider process's environment.
	providerEnv []string
	loaded      []*Loaded
	extensions  []*LoadedExtension

	mu      sync.Mutex
	started []*goplugin.Client // every plugin process that handshook: scenarios, extensions, providers
	closed  bool
}

// NewManager returns a Manager that scans dir for "*-scenario" binaries. stderr, if
// non-nil, receives the raw stderr of every plugin subprocess (including the bridge's
// child — e.g. `dotnet` build/JIT output), so a caller can surface the otherwise-
// invisible cold-start progress. Pass nil to discard it (go-plugin's default).
func NewManager(dir string, log *slog.Logger, stderr io.Writer) *Manager {
	return &Manager{dir: dir, log: log, stderr: stderr}
}

func hclogAdapter() hclog.Logger {
	return hclog.New(&hclog.LoggerOptions{Name: "plugin", Output: os.Stderr, Level: hclog.Warn})
}

// Discover spawns every "*-scenario" binary in the plugin dir and dispenses its
// Scenario client, and every "*-extension" binary as an Extension plugin.
// Plugins that fail to load are logged and skipped.
func (m *Manager) Discover() ([]*Loaded, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return m.loaded, nil // no native plugin dir — config plugins may still apply
		}
		return nil, fmt.Errorf("read plugin dir %s: %w", m.dir, err)
	}
	m.discoverExtensions(entries)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), pluginSuffix) {
			continue
		}
		info, statErr := e.Info()
		if statErr != nil || info.Mode()&0o111 == 0 {
			continue // not executable
		}
		path := filepath.Join(m.dir, e.Name())
		l, loadErr := m.load(e.Name(), path)
		if loadErr != nil {
			m.log.Warn("skipping plugin that failed to load", "plugin", e.Name(), "err", loadErr)
			continue
		}
		m.log.Debug("loaded scenario plugin", "binary", e.Name())
		m.loaded = append(m.loaded, l)
	}
	return m.loaded, nil
}

func (m *Manager) load(binName, path string) (*Loaded, error) {
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  chaos.Handshake,
		Plugins:          chaos.PluginMap,
		Cmd:              exec.Command(path), //nolint:noctx // go-plugin owns the plugin process's lifetime
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		Logger:           hclogAdapter(),
		Stderr:           m.stderr, // raw subprocess stderr (the bridge child's cold-start output)
		StartTimeout:     startTimeoutFor(path),
	})
	rpcClient, err := client.Client()
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("connect: %w", err)
	}
	m.track(client)
	raw, err := rpcClient.Dispense(chaos.DispenseKey)
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("dispense: %w", err)
	}
	sc, ok := raw.(chaos.ScenarioClient)
	if !ok {
		client.Kill()
		return nil, fmt.Errorf("plugin does not implement Scenario")
	}
	return &Loaded{BinName: binName, Path: path, Client: sc, client: client}, nil
}

// startTimeoutFor is how long the host waits for the plugin at path to
// handshake. A binary with a "<binary>.json" sidecar is the chaos-lab-exec-scenario
// bridge, which handshakes only once its child is ready and waits up to 120s
// for that (a .NET cold start under load), so it gets the same
// bridgeStartTimeout as a config-declared spec. Without it, go-plugin's 60s
// default killed a slow child the bridge was still waiting on. A native Go
// plugin keeps the default (0 = go-plugin's 60s).
func startTimeoutFor(path string) time.Duration {
	if _, err := os.Stat(path + ".json"); err == nil {
		return bridgeStartTimeout
	}
	return 0
}

// Loaded returns all currently-loaded plugins (native + config specs).
func (m *Manager) Loaded() []*Loaded { return m.loaded }

// track records a plugin process that handshook, so Close stops it. One that
// finishes starting after Close is stopped at once.
func (m *Manager) track(c *goplugin.Client) {
	m.mu.Lock()
	closed := m.closed
	if !closed {
		m.started = append(m.started, c)
	}
	m.mu.Unlock()
	if closed {
		c.Kill()
	}
}

// Close stops every plugin process the manager started (scenarios, extensions
// and providers), all at once, and returns when they are gone. Always call it
// on shutdown: go-plugin does not reap subprocesses automatically. It is safe
// to call more than once and from another goroutine, such as a signal handler,
// while plugins are still loading; one still handshaking is not stopped here,
// and exits by itself once this process is gone (sdk/go/hostwatch).
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	started := m.started
	m.started = nil
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range started {
		wg.Go(c.Kill)
	}
	wg.Wait()
}
