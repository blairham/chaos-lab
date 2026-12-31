// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// bridgeStartTimeout bounds how long the host waits for the bridge to hand-shake. The
// bridge only handshakes once its (possibly slow-cold-starting) child is ready, so this
// must exceed the bridge's own child-ready timeout (120s) with margin — otherwise the
// host kills the bridge mid-cold-start and the plugin looks like it "failed to load".
const bridgeStartTimeout = 150 * time.Second

// Spec is a config-declared scenario plugin, launched via the chaos-lab-exec-scenario
// bridge (so any language works without a pre-placed binary + sidecar manifest).
type Spec struct {
	Env     map[string]string
	Name    string
	Dir     string
	Command []string
}

// LoadSpecs launches each spec via the bridge and appends the loaded plugins.
// A spec that fails to load is logged and skipped.
func (m *Manager) LoadSpecs(specs []Spec) error {
	if len(specs) == 0 {
		return nil
	}
	m.mu.Lock()
	configured := m.bridge
	m.mu.Unlock()
	bridge, err := bridgePath(configured)
	if err != nil {
		return err
	}
	for _, s := range specs {
		l, loadErr := m.loadSpec(bridge, s)
		if loadErr != nil {
			m.log.Warn("skipping config plugin that failed to load", "plugin", s.Name, "err", loadErr)
			continue
		}
		m.log.Debug("loaded config scenario plugin", "name", s.Name)
		m.loaded = append(m.loaded, l)
	}
	return nil
}

func (m *Manager) loadSpec(bridge string, s Spec) (*Loaded, error) {
	if len(s.Command) == 0 {
		return nil, fmt.Errorf("plugin %q has an empty command", s.Name)
	}

	// The bridge reads its child command from a manifest pointed at by env.
	tmp, err := os.CreateTemp("", "chaoslab-spec-*.json")
	if err != nil {
		return nil, err
	}
	// The bridge reads it at startup; safe to drop after connect.
	defer func() { _ = os.Remove(tmp.Name()) }() //nolint:errcheck // a temp file
	manifest := map[string]any{"name": s.Name, "command": s.Command, "env": s.Env, "dir": s.Dir}
	if eerr := json.NewEncoder(tmp).Encode(manifest); eerr != nil {
		_ = tmp.Close() //nolint:errcheck // the encode error is the one to report
		return nil, eerr
	}
	// Close is where the encoder's buffer reaches disk, and tmp.Name() is handed to the
	// bridge below via CHAOSLAB_PLUGIN_MANIFEST — a discarded flush error means the
	// bridge reads a TRUNCATED manifest and dies on a JSON parse error instead.
	if cerr := tmp.Close(); cerr != nil {
		return nil, fmt.Errorf("flush plugin manifest %s: %w", tmp.Name(), cerr)
	}

	// The plugin's stderr (the manager's) carries the bridge child's (dotnet)
	// cold-start output.
	env := []string{"CHAOSLAB_PLUGIN_MANIFEST=" + tmp.Name()}
	client, err := m.start(chaos.ScenarioFamily, &chaos.ScenarioPlugin{}, chaos.DispenseKey, bridge, env,
		bridgeStartTimeout)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	sc, err := as[chaos.ScenarioClient](client, fmt.Sprintf("Scenario (%q)", s.Name))
	if err != nil {
		return nil, err
	}
	return &Loaded{BinName: s.Name, Path: bridge, Client: sc, client: client}, nil
}

// bridgePath locates the bridge: $CHAOSLAB_BRIDGE, then what SetBridge chose
// (configured: a path, or BridgeSelf for the running executable), then a
// chaos-lab-exec-scenario next to the running executable, then one on $PATH.
func bridgePath(configured string) (string, error) {
	if p := os.Getenv("CHAOSLAB_BRIDGE"); p != "" {
		return p, nil
	}
	switch configured {
	case "":
	case BridgeSelf:
		exe, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("locate this executable to use as the bridge: %w", err)
		}
		return exe, nil
	default:
		return configured, nil
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "chaos-lab-exec-scenario")
		if st, statErr := os.Stat(cand); statErr == nil && !st.IsDir() {
			return cand, nil
		}
	}
	if p, err := exec.LookPath("chaos-lab-exec-scenario"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf(
		"chaos-lab-exec-scenario bridge not found (build it with `make build`, set CHAOSLAB_BRIDGE, or place it next to chaos-lab)",
	)
}
