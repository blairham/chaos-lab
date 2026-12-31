// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"

	"google.golang.org/grpc"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// servedTarget is a running host-side Target gRPC server on a unix socket.
type servedTarget struct {
	srv      *grpc.Server
	endpoint string
}

// targetSocketName is the socket's file name inside its per-run directory.
const targetSocketName = "target.sock"

// targetDirPattern names the per-run directory; MkdirTemp replaces the * with up
// to 10 digits, which longestSocketPath budgets for.
const targetDirPattern = "chaoslab-target-*"

// maxSocketPath is the longest unix socket path bind(2) accepts: sun_path is 104
// bytes on macOS and the BSDs and 108 on Linux, NUL included.
func maxSocketPath() int {
	if runtime.GOOS == "linux" {
		return 107
	}
	return 103
}

// longestSocketPath is the worst-case socket path under base.
func longestSocketPath(base string) int {
	return len(filepath.Join(base, "chaoslab-target-4294967295", targetSocketName))
}

// shortSocketRoot is where the short fallback directory goes. A var only so a
// test can keep its fixture out of the real /tmp/<name>-<uid>.
var shortSocketRoot = "/tmp"

// targetSocketBase picks the directory the per-run socket directory goes in:
// $XDG_RUNTIME_DIR, else the temp dir, unless the socket path under it would
// exceed sun_path. Then it falls back to a short /tmp/<name>-<uid>, made 0700,
// where name is the host's name (RunOptions.HostName).
//
// ⚠ macOS's TMPDIR is already ~49 characters (/var/folders/xx/…/T/), and a tool
// that nests its own temp dir under it (an agent harness, a CI runner) pushes
// the socket past 104 bytes. bind then fails with "invalid argument", AFTER the
// rig was provisioned, so the whole bring-up was paid for a run that never
// started. The run resolves this before it provisions (newTargetSocketDir).
func targetSocketBase(name string) (string, error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		base = os.TempDir()
	}
	if longestSocketPath(base) <= maxSocketPath() {
		return base, nil
	}
	short := filepath.Join(shortSocketRoot, name+"-"+strconv.Itoa(os.Getuid()))
	if err := ensurePrivateDir(short); err != nil {
		return "", fmt.Errorf(
			"target socket: %s is too long for a unix socket path, and the fallback: %w",
			base, err,
		)
	}
	return short, nil
}

// ensurePrivateDir makes dir a 0700 directory owned by this user, refusing one
// that already exists as anything else. /tmp is shared, so a directory another
// user created at the same name (or a symlink planted there) must not be used.
func ensurePrivateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s exists and is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not this user", dir, st.Uid)
	}
	if fi.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s has mode %o, want 0700", dir, fi.Mode().Perm())
	}
	return nil
}

// newTargetSocketDir creates the run's private socket directory. Called BEFORE
// provisioning, so a socket path that cannot be bound fails the run up front.
func newTargetSocketDir(name string) (string, error) {
	base, err := targetSocketBase(name)
	if err != nil {
		return "", err
	}
	// os.MkdirTemp creates the dir 0700, so the socket is owner-only. That
	// directory is the Target socket's ONLY access control: RunRequest.run_token
	// is sent but never verified (see chaos.proto).
	dir, err := os.MkdirTemp(base, targetDirPattern)
	if err != nil {
		return "", fmt.Errorf("create target socket dir: %w", err)
	}
	return dir, nil
}

// serveTarget starts a gRPC server exposing ts on a unix socket in dir (from
// newTargetSocketDir) and returns its endpoint. The scenario plugin dials this
// endpoint to drive the target. Call stop() when the run completes; the caller
// removes dir.
func serveTarget(ctx context.Context, ts chaos.TargetServer, dir string) (*servedTarget, error) {
	sock := filepath.Join(dir, targetSocketName)
	lis, err := (&net.ListenConfig{}).Listen(ctx, "unix", sock)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", sock, err)
	}
	srv := grpc.NewServer()
	chaos.RegisterTargetServer(srv, ts)
	go func() { _ = srv.Serve(lis) }() //nolint:errcheck // Serve returns when stop() stops the server

	endpoint := "unix://" + sock
	// Extension routing needs to hand each Ext call THIS run's Target endpoint
	// (the extension dials back like a scenario child). Set before the endpoint
	// is given to anyone, so no Ext call can observe it unset.
	if w, ok := ts.(*extTarget); ok {
		w.setEndpoint(endpoint)
	}
	return &servedTarget{endpoint: endpoint, srv: srv}, nil
}

func (s *servedTarget) stop() { s.srv.Stop() }
