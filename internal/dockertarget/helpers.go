// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dockertarget

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/internal/dockerapi"
)

// probeScript reports what the helpers can use on the docker host: tc and
// ip in the host's mount namespace, and a cgroup v2 hierarchy.
const probeScript = `if nsenter -t 1 -m -- sh -c 'command -v tc && command -v ip' >/dev/null 2>&1; ` +
	`then echo tc=ok; else echo tc=missing; fi; ` +
	`if [ -f /sys/fs/cgroup/cgroup.controllers ]; then echo cgroup2=ok; else echo cgroup2=missing; fi`

// probed is what the probe helper found.
type probed struct{ tc, cgroup2 bool }

// probe runs the probe helper once: proof that a privileged helper in the
// host's pid namespace runs at all on this daemon, and what it finds there.
func (t *Target) probe(ctx context.Context) (probed, error) {
	out, err := t.helper(ctx, "probe", []string{"sh", "-c", probeScript})
	if err != nil {
		return probed{}, err
	}
	return probed{
		tc:      strings.Contains(out, "tc=ok"),
		cgroup2: strings.Contains(out, "cgroup2=ok"),
	}, nil
}

// ensureImage has the daemon pull the helper image when it lacks it.
func (t *Target) ensureImage(ctx context.Context) error {
	ok, err := t.api.HasImage(ctx, HelperImage)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return t.api.Pull(ctx, HelperImage)
}

// helperSpec is a privileged helper in the host's pid and cgroup namespaces.
func (t *Target) helperSpec(kind string, cmd []string) dockerapi.HelperSpec {
	return dockerapi.HelperSpec{
		Name:  "chaos-lab-" + kind + "-" + randomID(),
		Image: HelperImage, Cmd: cmd, Privileged: true, PidMode: "host", CgroupNS: "host",
		Labels: map[string]string{HelperLabel: t.env.GetLabel(), HelperLabel + ".kind": kind},
	}
}

// helper runs a one-shot privileged helper to completion, removes it, and
// returns its output. A non-zero exit is an error quoting the output.
func (t *Target) helper(ctx context.Context, kind string, cmd []string) (string, error) {
	if err := t.ensureImage(ctx); err != nil {
		return "", status.Errorf(codes.Unavailable, "the helper image %s: %v", HelperImage, err)
	}
	id, err := t.startHelper(ctx, t.helperSpec(kind, cmd))
	if id != "" {
		defer t.removeHelper(context.WithoutCancel(ctx), id)
	}
	if err != nil {
		return "", status.Errorf(codes.Unavailable, "start the %s helper: %v", kind, err)
	}
	code, err := t.api.Wait(ctx, id)
	if err != nil {
		return "", status.Errorf(codes.Unavailable, "the %s helper: %v", kind, err)
	}
	lines, lerr := t.api.Logs(ctx, id, timeZero)
	out := strings.Join(lines, "\n")
	if lerr != nil {
		slog.DebugContext(ctx, "the helper's output could not be read", "kind", kind, "error", lerr)
	}
	if code != 0 {
		return out, status.Errorf(codes.FailedPrecondition, "the %s helper exited %d: %s", kind, code, out)
	}
	return out, nil
}

// startHelper starts a helper and records it, so Close removes it.
func (t *Target) startHelper(ctx context.Context, spec dockerapi.HelperSpec) (string, error) {
	id, err := t.api.Run(ctx, spec)
	if id != "" {
		t.mu.Lock()
		t.helpers[id] = true
		t.mu.Unlock()
	}
	return id, err
}

// removeHelper removes a helper, logging a failure: the label lets a person
// find one that is left.
func (t *Target) removeHelper(ctx context.Context, id string) {
	err := t.api.Remove(ctx, id, true)
	if err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		slog.WarnContext(ctx, "a helper container was not removed", "id", id, "label", HelperLabel, "error", err)
		return
	}
	t.mu.Lock()
	delete(t.helpers, id)
	t.mu.Unlock()
}

// inNetns is argv that runs script with the host's binaries in the network
// namespace of the process pid.
func inNetns(pid int, script string) []string {
	return []string{"nsenter", "-t", "1", "-m", "--", "nsenter", "-t", fmt.Sprint(pid), "-n", "sh", "-c", script}
}

// ifaces is a shell loop header over every interface but lo, in the
// current network namespace.
const ifaces = `ip -o link show | while read -r _ name _; do i=${name%%:*}; i=${i%%@*}; [ "$i" = lo ] && continue; `
