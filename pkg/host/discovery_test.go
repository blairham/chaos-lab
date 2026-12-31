// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"os"
	"path/filepath"
	"testing"
)

// A bridged plugin found in the plugin dir (it has a <binary>.json sidecar) must
// wait as long as a config-declared bridge does; go-plugin's 60s default killed
// a .NET child still inside the bridge's own 120s cold-start window.
func TestStartTimeoutFor(t *testing.T) {
	dir := t.TempDir()
	bridged := filepath.Join(dir, "dotnet-scenario")
	native := filepath.Join(dir, "go-scenario")
	for _, p := range []string{bridged, bridged + ".json", native} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := startTimeoutFor(bridged); got != bridgeStartTimeout {
		t.Errorf("bridged plugin StartTimeout = %v, want %v", got, bridgeStartTimeout)
	}
	if got := startTimeoutFor(native); got != 0 {
		t.Errorf("native plugin StartTimeout = %v, want 0 (go-plugin default)", got)
	}
}
