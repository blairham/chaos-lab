// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"os"
	"path/filepath"
	"testing"
)

// Another tool may install its own bridge as exec-scenario. Both can be on one
// PATH, and chaos-lab must only ever run its own.
func TestBridgePathIgnoresAnotherToolsBridge(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("CHAOSLAB_BRIDGE", "")
	put := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // LookPath needs it executable
			t.Fatal(err)
		}
		return p
	}

	put("exec-scenario")
	if got, err := bridgePath(""); err == nil {
		t.Errorf("bridgePath = %q with only another tool's bridge on PATH, want an error", got)
	}

	want := put("chaos-lab-exec-scenario")
	if got, err := bridgePath(""); err != nil || got != want {
		t.Errorf("bridgePath = %q, %v; want %q", got, err, want)
	}

	// A configured bridge wins over the lookup, and $CHAOSLAB_BRIDGE over both.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := bridgePath(BridgeSelf); err != nil || got != exe {
		t.Errorf("bridgePath(BridgeSelf) = %q, %v; want %q", got, err, exe)
	}
	if got, err := bridgePath("/opt/bridge"); err != nil || got != "/opt/bridge" {
		t.Errorf("bridgePath(path) = %q, %v", got, err)
	}
	t.Setenv("CHAOSLAB_BRIDGE", "/env/bridge")
	if got, err := bridgePath(BridgeSelf); err != nil || got != "/env/bridge" {
		t.Errorf("bridgePath with $CHAOSLAB_BRIDGE = %q, %v", got, err)
	}
}
