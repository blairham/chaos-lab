// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package bridge_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func build(t *testing.T, out, pkg string) {
	t.Helper()
	if b, err := exec.CommandContext(t.Context(), "go", "build", "-o", out, pkg).CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, b)
	}
}

// selfhost runs the embedding binary with no chaos-lab-exec-scenario anywhere
// it could find one: not beside it, not on PATH, not in $CHAOSLAB_BRIDGE.
func selfhost(t *testing.T, exe string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), exe, args...)
	cmd.Env = append(os.Environ(), "PATH="+t.TempDir(), "CHAOSLAB_BRIDGE=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", exe, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A binary that embeds the host runs a non-Go scenario through itself, with no
// separate bridge installed, both ways a host meets one: a config-declared
// spec (SetBridge(BridgeSelf)), and a copy of the binary installed as
// <name>-scenario beside its manifest.
func TestAnEmbeddingBinaryIsItsOwnBridge(t *testing.T) {
	dir := t.TempDir()
	self, child := filepath.Join(dir, "selfhost"), filepath.Join(dir, "rawchild")
	build(t, self, "./testdata/selfhost")
	build(t, child, "./testdata/rawchild")

	if got := selfhost(t, self, "-child", child); got != "PASS target=self child=spec" {
		t.Errorf("spec through itself = %q", got)
	}

	plugins := filepath.Join(dir, "plugins")
	if err := os.Mkdir(plugins, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self) //nolint:gosec // the binary this test built
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(plugins, "raw-scenario")
	if err := os.WriteFile(installed, b, 0o700); err != nil { //nolint:gosec // it must run
		t.Fatal(err)
	}
	manifest := `{"name":"raw","command":["` + child + `"],"env":{"RAW_TAG":"copy"}}`
	if err := os.WriteFile(installed+".json", []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := selfhost(t, self, "-dir", plugins); got != "PASS target=self child=copy" {
		t.Errorf("installed copy = %q", got)
	}
}

// A host that is its own bridge and is killed outright (SIGKILL, so nothing of
// its own runs) leaves neither the bridge it re-exec'd nor that bridge's
// child: the bridge watches its host, as the separate binary always has.
func TestAKilledSelfBridgingHostLeavesNoBridgeOrChild(t *testing.T) {
	dir := t.TempDir()
	self, child := filepath.Join(dir, "selfhost"), filepath.Join(dir, "rawchild")
	build(t, self, "./testdata/selfhost")
	build(t, child, "./testdata/rawchild")

	pidfile := filepath.Join(dir, "pids")
	cmd := exec.CommandContext(t.Context(), self, "-child", child, "-scenario", "Hold")
	cmd.Env = append(os.Environ(), "PATH="+t.TempDir(), "CHAOSLAB_BRIDGE=", "RAW_PIDFILE="+pidfile)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// The child writes its pid and its parent's (the bridge) once the run has
	// reached it; that file is the state to wait for.
	var childPID, bridgePID int
	for deadline := time.Now().Add(time.Minute); ; {
		if b, err := os.ReadFile(pidfile); err == nil && strings.HasSuffix(string(b), "\n") { //nolint:gosec // our file
			if _, err := fmt.Sscan(string(b), &childPID, &bridgePID); err != nil {
				t.Fatalf("pid file %q: %v", b, err)
			}
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill() //nolint:errcheck // giving up
			t.Fatal("the Hold run never reached the child")
		}
		time.Sleep(20 * time.Millisecond) // a poll interval for the file, not a wait for a state
	}
	if bridgePID == cmd.Process.Pid {
		t.Fatalf("the child's parent is the host itself (%d), not a bridge", bridgePID)
	}

	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait() //nolint:errcheck // killed: the error is the signal

	alive := map[int]bool{childPID: true, bridgePID: true}
	for killed := time.Now(); len(alive) > 0; {
		for pid := range alive {
			if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
				delete(alive, pid)
			}
		}
		if len(alive) > 0 && time.Since(killed) > 3*time.Second {
			for pid := range alive {
				_ = syscall.Kill(pid, syscall.SIGKILL) //nolint:errcheck // clean up what the test caught
			}
			t.Fatalf("still running 3s after the host was killed: %v (bridge %d, child %d)", alive, bridgePID, childPID)
		}
		time.Sleep(10 * time.Millisecond) // a poll interval, not a wait for a state
	}
}
