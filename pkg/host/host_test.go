// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// shortRoot points the fallback at a short, private directory for one test. It has
// to be genuinely short (bind needs the whole path under sun_path), so it lives in
// /tmp rather than t.TempDir(), which on macOS is already ~80 characters.
func shortRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "k5h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	old := shortSocketRoot
	shortSocketRoot = root
	t.Cleanup(func() { shortSocketRoot = old })
	return root
}

// A base dir long enough to push the socket past sun_path used to fail at bind,
// AFTER provisioning. The run must fall back to a short private dir and bind there.
func TestTargetSocketFallsBackWhenTheBaseIsTooLong(t *testing.T) {
	root := shortRoot(t)
	long := filepath.Join(t.TempDir(), strings.Repeat("d", 120))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", long)

	dir, err := newTargetSocketDir(DefaultName)
	if err != nil {
		t.Fatalf("newTargetSocketDir: %v", err)
	}
	want := filepath.Join(root, "chaos-lab-"+strconv.Itoa(os.Getuid()))
	if filepath.Dir(dir) != want {
		t.Fatalf("socket dir %s, want one under %s", dir, want)
	}
	fi, err := os.Stat(want)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("fallback dir %s: %v, mode %v, want 0700", want, err, fi.Mode().Perm())
	}
	st, err := serveTarget(context.Background(), chaos.UnimplementedTargetServer{}, dir)
	if err != nil {
		t.Fatalf("serveTarget: %v", err)
	}
	st.stop()
}

func TestTargetSocketKeepsAShortBase(t *testing.T) {
	base := shortRoot(t) // any short existing dir
	t.Setenv("XDG_RUNTIME_DIR", base)
	got, err := targetSocketBase(DefaultName)
	if err != nil || got != base {
		t.Fatalf("targetSocketBase = %q, %v; want %q", got, err, base)
	}
}

// /tmp is shared: a fallback dir with the wrong mode, or a symlink planted at its
// name, must be refused rather than used.
func TestEnsurePrivateDirRefusesAnUnsafeDir(t *testing.T) {
	root := t.TempDir()
	open := filepath.Join(root, "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(open); err == nil {
		t.Fatal("a 0755 dir was accepted")
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(link); err == nil {
		t.Fatal("a symlink was accepted")
	}
	fresh := filepath.Join(root, "fresh")
	if err := ensurePrivateDir(fresh); err != nil {
		t.Fatalf("a new dir: %v", err)
	}
}
