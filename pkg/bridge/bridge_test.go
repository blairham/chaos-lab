// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package bridge

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

// A child that dies before it serves must fail the dial on its exit, not after
// the ready timeout. The exit is already reported before the first poll, so the
// outcome cannot depend on timing: the old loop, which never looked at the
// child, returns the timeout error instead and fails the errors.Is check.
func TestDialChildReturnsWhenTheChildExits(t *testing.T) {
	dir, err := os.MkdirTemp("", "clab-bridge-") // short path: unix socket names are length-limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	exited := make(chan error, 1)
	exited <- errors.New("exit status 1")

	_, err = dialChild(
		slog.New(slog.DiscardHandler),
		filepath.Join(dir, "none.sock"),
		exited,
		5*time.Second,
	)
	if !errors.Is(err, errChildExited) {
		t.Fatalf("err = %v, want errChildExited", err)
	}
}

func TestChildEnvStripsTheGoPluginHandshake(t *testing.T) {
	in := []string{
		"HOME=/home/me",
		"CHAOSLAB_SCENARIO_PLUGIN=chaoslab-scenario",
		"CHAOSLAB_EXTENSION_PLUGIN=chaoslab-extension",
		"PLUGIN_MIN_PORT=10000",
		"PLUGIN_PROTOCOL_VERSIONS=1",
		"PLUGIN_UNIX_SOCKET_DIR=/tmp/x",
		"CHAOS_LAB_LOG_LEVEL=debug",
		// Inherited from some other bridge: the child's host is this one.
		"CHAOSLAB_HOST_PID=1234",
	}
	got := childEnv(in, "/s.sock", map[string]string{"CHAOSLAB_PROTO": "/p.proto"})
	want := []string{
		"HOME=/home/me",
		"CHAOS_LAB_LOG_LEVEL=debug",
		"CHAOSLAB_SCENARIO_SOCKET=/s.sock",
		"CHAOSLAB_HOST_PID=" + strconv.Itoa(os.Getpid()),
		"CHAOSLAB_PROTO=/p.proto",
	}
	if !slices.Equal(got, want) {
		t.Errorf("childEnv = %v\nwant       %v", got, want)
	}
}
