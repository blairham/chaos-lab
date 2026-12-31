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
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/blairham/plugin-registry/launch"
	hclog "github.com/hashicorp/go-hclog"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// pluginSuffix is the filename convention for scenario plugin binaries, e.g.
// "hardkill-scenario" (likewise "-extension" and "-provider").
const pluginSuffix = "-scenario"

// Loaded is a running plugin subprocess and its Scenario client.
type Loaded struct {
	Client  chaos.ScenarioClient
	client  *launch.Plugin
	BinName string
	Path    string
}

// Manager owns the lifecycle of discovered plugins (scenarios + extensions).
type Manager struct {
	dir        string
	log        *slog.Logger
	stderr     io.Writer // where plugin subprocess stderr is streamed (nil = discard)
	name       string    // the host's name in launch errors; empty is DefaultName
	bridge     string    // SetBridge's choice; empty is the lookup bridgePath describes
	loaded     []*Loaded
	extensions []*LoadedExtension

	// plugins launches scenarios and extensions (launch.go), made on first
	// use.
	plugins *launch.Manager
	mu      sync.Mutex
	closed  bool
}

// NewManager returns a Manager that scans dir for "*-scenario" binaries. stderr, if
// non-nil, receives the raw stderr of every plugin subprocess (including the bridge's
// child — e.g. `dotnet` build/JIT output), so a caller can surface the otherwise-
// invisible cold-start progress. Pass nil to discard it (go-plugin's default).
// A nil log discards the manager's own messages.
func NewManager(dir string, log *slog.Logger, stderr io.Writer) *Manager {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Manager{dir: dir, log: log, stderr: stderr}
}

// SetName names the host in the errors a plugin launch reports ("<name>:
// plugin ... failed to start"), for a tool that embeds this package. Call it
// before the first Discover or Load; a launch already started keeps the name it
// had. Empty is DefaultName.
func (m *Manager) SetName(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.name = name
}

// BridgeSelf passed to SetBridge makes the running executable the bridge for
// config-declared (non-Go) scenarios. That executable must call
// bridge.ServeIfRequested first thing in main.
const BridgeSelf = "@self"

// SetBridge chooses the bridge LoadSpecs launches: a path to a bridge binary,
// or BridgeSelf. Empty, the default, looks for chaos-lab-exec-scenario as
// bridgePath describes. $CHAOSLAB_BRIDGE, when set, wins over either. Call it
// before LoadSpecs.
func (m *Manager) SetBridge(bridge string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bridge = bridge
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
	p, err := m.start(chaos.ScenarioFamily, &chaos.ScenarioPlugin{}, chaos.DispenseKey, path, nil,
		startTimeoutFor(path))
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	sc, err := as[chaos.ScenarioClient](p, "Scenario")
	if err != nil {
		return nil, err
	}
	return &Loaded{BinName: binName, Path: path, Client: sc, client: p}, nil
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
