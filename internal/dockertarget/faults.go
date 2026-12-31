// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dockertarget

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/internal/dockerapi"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

var timeZero time.Time

// A partition's directions: the component's traffic to the other, the
// other's to it, or both.
const (
	dirTo   = "to"
	dirFrom = "from"
	dirBoth = "both"
)

// fault is one injected fault and how to take it out again.
type fault struct {
	undo  func(context.Context) error
	timer *time.Timer
	err   error
	kind  string
	once  sync.Once
}

// revert undoes the fault once; later calls return the first one's error.
func (f *fault) revert(ctx context.Context) error {
	f.once.Do(func() {
		if f.timer != nil {
			f.timer.Stop()
		}
		f.err = f.undo(ctx)
	})
	return f.err
}

// InjectFault delivers a generic fault on the component's running
// containers, and returns once it is in effect. A kind this Target does not
// offer here is FailedPrecondition with the reason Info gives.
func (t *Target) InjectFault(ctx context.Context, req *chaos.FaultReq) (*chaos.FaultHandle, error) {
	kind := req.GetKind()
	if !slices.Contains(chaos.FaultKinds, kind) {
		return nil, status.Errorf(codes.InvalidArgument,
			"unknown fault kind %q (known: %s)", kind, strings.Join(chaos.FaultKinds, ", "))
	}
	if req.GetComponent() == "" {
		return nil, status.Error(codes.InvalidArgument, "a fault needs a component")
	}
	if kind != chaos.CapPause && !slices.Contains(t.offered, kind) {
		return nil, status.Errorf(codes.FailedPrecondition, "%s: %s", kind, t.why[kind])
	}
	var bound time.Duration
	if d := req.GetDuration(); d != "" {
		var err error
		if bound, err = time.ParseDuration(d); err != nil || bound <= 0 {
			return nil, status.Errorf(codes.InvalidArgument, "duration %q is not a positive duration", d)
		}
	}
	targets, err := t.runningOf(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	var undo func(context.Context) error
	switch kind {
	case chaos.CapNetworkPartition:
		undo, err = t.partition(ctx, req, targets)
	case chaos.CapNetworkDelay:
		undo, err = t.delay(ctx, req, targets)
	case chaos.CapCPUStress, chaos.CapMemoryStress:
		undo, err = t.stress(ctx, req, targets)
	case chaos.CapPause:
		undo, err = t.pause(ctx, targets)
	}
	if err != nil {
		return nil, err
	}
	f := &fault{kind: kind, undo: undo}
	id := kind + "-" + randomID()
	t.mu.Lock()
	t.faults[id] = f
	t.mu.Unlock()
	if bound > 0 {
		// The fault outlives this call: its revert must not end with it.
		later := context.WithoutCancel(ctx)
		f.timer = time.AfterFunc(bound, func() {
			if ferr := t.forget(later, id); ferr != nil {
				slog.WarnContext(later, "a fault was not reverted when its duration ended", "kind", kind, "error", ferr)
			}
		})
	}
	return &chaos.FaultHandle{Id: id, Kind: kind, Component: req.GetComponent()}, nil
}

// RevertFault takes a fault out and returns once it is gone.
func (t *Target) RevertFault(ctx context.Context, h *chaos.FaultHandle) (*chaos.Empty, error) {
	if err := t.forget(ctx, h.GetId()); err != nil {
		return nil, err
	}
	return &chaos.Empty{}, nil
}

func (t *Target) forget(ctx context.Context, id string) error {
	t.mu.Lock()
	f, ok := t.faults[id]
	t.mu.Unlock()
	if !ok {
		return status.Errorf(codes.InvalidArgument, "fault handle %q is not this Target's, or was reverted", id)
	}
	if err := f.revert(ctx); err != nil {
		return status.Errorf(codes.Unavailable, "revert %s: %v", f.kind, err)
	}
	t.mu.Lock()
	delete(t.faults, id)
	t.mu.Unlock()
	return nil
}

// runningOf is a component's running containers; none is Unavailable.
func (t *Target) runningOf(ctx context.Context, comp string) ([]container, error) {
	cs, err := t.containers(ctx, comp)
	if err != nil {
		return nil, err
	}
	var out []container
	for _, c := range cs {
		if c.State.Running && !c.State.Paused && c.State.Pid > 0 {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, status.Errorf(codes.Unavailable, "%s has no running container to fault", comp)
	}
	return out, nil
}

// ips are a container's addresses on every network it joined.
func ips(c container) []string {
	var out []string
	for _, n := range c.NetworkSettings.Networks {
		if ip := net.ParseIP(n.IPAddress); ip != nil && ip.To4() != nil {
			out = append(out, ip.String())
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// clearScript removes the root qdisc the faults add from every interface.
const clearScript = ifaces + `tc qdisc del dev "$i" root 2>/dev/null || true; done`

// blockScript drops traffic to dsts on every interface: a fourth band of a
// prio qdisc that loses everything, and a filter per address into it. The
// priomap keeps every other packet in bands one to three.
func blockScript(dsts []string) string {
	var b strings.Builder
	b.WriteString("set -e; " + ifaces)
	b.WriteString(`tc qdisc add dev "$i" root handle 1: prio bands 4 priomap 1 2 2 2 1 2 0 0 1 1 1 1 1 1 1 1; `)
	b.WriteString(`tc qdisc add dev "$i" parent 1:4 handle 40: netem loss 100%; `)
	for _, ip := range dsts {
		b.WriteString(`tc filter add dev "$i" parent 1:0 protocol ip prio 1 u32 match ip dst ` + ip + `/32 flowid 1:4; `)
	}
	b.WriteString("done")
	return b.String()
}

// tcOn runs a tc script in each container's network namespace, and returns
// an undo that clears them again.
func (t *Target) tcOn(
	ctx context.Context,
	kind string,
	on []container,
	script func(container) string,
) (func(context.Context) error, error) {
	var done []container
	undo := func(ctx context.Context) error {
		var errs []error
		for _, c := range done {
			in, err := t.api.Inspect(ctx, c.ID)
			if errors.Is(err, dockerapi.ErrNotFound) || (err == nil && (!in.State.Running || in.State.Pid != c.State.Pid)) {
				continue // gone or restarted: its network namespace and the rules with it
			}
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if _, herr := t.helper(ctx, kind+"-revert", inNetns(c.State.Pid, clearScript)); herr != nil {
				errs = append(errs, fmt.Errorf("%s: %w", c.name, herr))
			}
		}
		return errors.Join(errs...)
	}
	for _, c := range on {
		done = append(done, c)
		if _, err := t.helper(ctx, kind, inNetns(c.State.Pid, script(c))); err != nil {
			return nil, errors.Join(err, undo(context.WithoutCancel(ctx)))
		}
	}
	return undo, nil
}

// partition cuts the component off from the other component (its traffic
// "to" it, the other's "from" it, or both), or from everything when no other
// component is named.
func (t *Target) partition(
	ctx context.Context,
	req *chaos.FaultReq,
	comp []container,
) (func(context.Context) error, error) {
	dir := req.GetDirection()
	switch dir {
	case "":
		dir = dirBoth
	case dirTo, dirFrom, dirBoth:
	default:
		return nil, status.Errorf(codes.InvalidArgument, "network-partition: direction %q is not to, from or both", dir)
	}
	if req.GetTargetComponent() == "" {
		return t.tcOn(ctx, "partition", comp, func(container) string {
			return "set -e; " + ifaces + `tc qdisc add dev "$i" root netem loss 100%; done`
		})
	}
	other, err := t.runningOf(ctx, req.GetTargetComponent())
	if err != nil {
		return nil, err
	}
	addrs := func(cs []container) []string {
		out := make([]string, 0, len(cs))
		for _, c := range cs {
			out = append(out, ips(c)...)
		}
		return out
	}
	var on []container
	scripts := map[string]string{}
	if dir == dirTo || dir == dirBoth {
		for _, c := range comp {
			on, scripts[c.ID] = append(on, c), blockScript(addrs(other))
		}
	}
	if dir == dirFrom || dir == dirBoth {
		for _, c := range other {
			on, scripts[c.ID] = append(on, c), blockScript(addrs(comp))
		}
	}
	return t.tcOn(ctx, "partition", on, func(c container) string { return scripts[c.ID] })
}

// delay adds latency to everything the component's containers send.
func (t *Target) delay(
	ctx context.Context,
	req *chaos.FaultReq,
	comp []container,
) (func(context.Context) error, error) {
	d, err := time.ParseDuration(req.GetLatency())
	if err != nil || d <= 0 {
		return nil, status.Errorf(
			codes.InvalidArgument,
			"network-delay: latency %q is not a positive duration",
			req.GetLatency(),
		)
	}
	ms := strconv.FormatInt(max(d.Milliseconds(), 1), 10) + "ms"
	return t.tcOn(ctx, "delay", comp, func(container) string {
		return "set -e; " + ifaces + `tc qdisc add dev "$i" root netem delay ` + ms + `; done`
	})
}

var sizeRE = regexp.MustCompile(`^(\d+)\s*(M|MB|Mi|MiB|G|GB|Gi|GiB)$`)

// megabytes parses a stress size: "256MB", "1GB".
func megabytes(s string) (int, error) {
	m := sizeRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, fmt.Errorf("size %q is not a number of MB or GB", s)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("size %q is not positive", s)
	}
	if strings.HasPrefix(m[2], "G") {
		n *= 1024
	}
	return n, nil
}

// maxStressLifetime bounds a stressor whose fault names no duration: one
// whose Target died without reverting it stops by itself after this long.
const maxStressLifetime = time.Hour

// stressScript is a stress helper's script. The helper's own shell stays in
// the helper's cgroup, so removing the helper always stops it; only the
// workers it starts are moved into the cgroup of the target's process pid,
// where their CPU and memory are charged. A CPU worker spins only while the
// helper's shell and the target both live, so it ends with either, however
// the helper is removed; the shell itself exits when the target does, or
// once lifetime has passed. A memory worker writes its share into the
// helper's tmpfs after joining the cgroup, so the pages are charged there,
// and they are freed with the helper's tmpfs.
func stressScript(pid int, cpu bool, workers, mb int, lifetime time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, `T=%d; I=$$; END=$(( $(date +%%s) + %d )); `, pid, int(lifetime.Seconds()))
	b.WriteString(`cg=$(cut -d: -f3 /proc/$T/cgroup); procs="/sys/fs/cgroup${cg}/cgroup.procs"; `)
	b.WriteString(`if [ -z "$cg" ] || [ ! -w "$procs" ]; then echo "cannot join the cgroup of pid $T" >&2; exit 3; fi; `)
	fmt.Fprintf(&b, `for w in $(seq %d); do `, workers)
	if cpu {
		b.WriteString(`( while kill -0 $I 2>/dev/null && kill -0 $T 2>/dev/null; do :; done ) & `)
		b.WriteString(`echo $! > "$procs" || { kill -KILL $!; echo "cannot move worker $w" >&2; exit 3; }; `)
	} else {
		b.WriteString(`mkfifo /tmp/go$w; `)
		fmt.Fprintf(&b, `( read g < /tmp/go$w; dd if=/dev/zero of=/stress/w$w bs=1M count=%d 2>/dev/null ) & `, mb)
		b.WriteString(`echo $! > "$procs" || { kill -KILL $!; echo "cannot move worker $w" >&2; exit 3; }; `)
		b.WriteString(`echo > /tmp/go$w; wait $! || { echo "worker $w could not write its memory" >&2; exit 4; }; `)
	}
	b.WriteString(`done; echo ready; `)
	b.WriteString(`while kill -0 $T 2>/dev/null && [ "$(date +%s)" -lt "$END" ]; do sleep 1; done`)
	return b.String()
}

// stress starts, per container, a helper that joins its cgroup and burns CPU
// or holds memory there until it is removed.
// stressSize checks a stress request: a cpu stress burns whole CPUs, so its
// load is 100 or unset; a memory stress returns each worker's megabytes.
func stressSize(req *chaos.FaultReq, cpu bool) (int, error) {
	if cpu {
		if l := req.GetLoad(); l != 0 && l != 100 {
			return 0, status.Errorf(codes.InvalidArgument,
				"cpu-stress: the docker Target burns whole CPUs, so load must be 100 (or unset), not %d", l)
		}
		return 0, nil
	}
	mb, err := megabytes(req.GetSize())
	if err != nil {
		return 0, status.Errorf(codes.InvalidArgument, "memory-stress: %v", err)
	}
	return mb, nil
}

func (t *Target) stress(
	ctx context.Context,
	req *chaos.FaultReq,
	comp []container,
) (func(context.Context) error, error) {
	workers := max(int(req.GetWorkers()), 1)
	cpu := req.GetKind() == chaos.CapCPUStress
	mb, serr := stressSize(req, cpu)
	if serr != nil {
		return nil, serr
	}
	var tmpfs map[string]string
	if !cpu {
		tmpfs = map[string]string{"/stress": fmt.Sprintf("size=%dm", mb*workers+1)}
	}
	lifetime := maxStressLifetime
	if d, perr := time.ParseDuration(req.GetDuration()); perr == nil && d > 0 {
		lifetime = d + time.Minute // the Target's own timer reverts it first
	}
	if err := t.ensureImage(ctx); err != nil {
		return nil, status.Errorf(codes.Unavailable, "the helper image %s: %v", HelperImage, err)
	}
	var ids []string
	undo := func(ctx context.Context) error {
		var errs []error
		for _, id := range ids {
			if err := t.api.Remove(ctx, id, true); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
				errs = append(errs, err)
				continue
			}
			t.mu.Lock()
			delete(t.helpers, id)
			t.mu.Unlock()
		}
		return errors.Join(errs...)
	}
	for _, c := range comp {
		spec := t.helperSpec("stress", []string{"sh", "-c", stressScript(c.State.Pid, cpu, workers, mb, lifetime)})
		spec.Tmpfs = tmpfs
		id, err := t.startHelper(ctx, spec)
		if id != "" {
			ids = append(ids, id)
		}
		if err == nil {
			err = t.awaitReady(ctx, id)
		}
		if err != nil {
			return nil, errors.Join(status.Errorf(codes.Unavailable, "stress %s: %v", c.name, err),
				undo(context.WithoutCancel(ctx)))
		}
	}
	return undo, nil
}

// awaitReady waits for a stress helper to print ready, and fails as soon as
// it exits.
func (t *Target) awaitReady(ctx context.Context, id string) error {
	var last []string
	ok, err := t.waitFor(ctx, t.timeout, func(ctx context.Context) (bool, error) {
		lines, lerr := t.api.Logs(ctx, id, timeZero)
		if lerr != nil {
			return false, lerr
		}
		last = lines
		if slices.Contains(lines, "ready") {
			return true, nil
		}
		in, ierr := t.api.Inspect(ctx, id)
		if ierr != nil {
			return false, ierr
		}
		if !in.State.Running {
			return false, fmt.Errorf("the helper exited %d: %s", in.State.ExitCode, strings.Join(lines, "\n"))
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the helper was not ready within %s: %s", t.timeout, strings.Join(last, "\n"))
	}
	return nil
}

// pause freezes the component's containers through the Engine API.
func (t *Target) pause(ctx context.Context, comp []container) (func(context.Context) error, error) {
	var paused []container
	undo := func(ctx context.Context) error {
		var errs []error
		for _, c := range paused {
			err := t.api.Unpause(ctx, c.ID)
			if err != nil && !errors.Is(err, dockerapi.ErrNotFound) && !errors.Is(err, dockerapi.ErrConflict) {
				errs = append(errs, fmt.Errorf("unpause %s: %w", c.name, err))
			}
		}
		return errors.Join(errs...)
	}
	for _, c := range comp {
		if err := t.api.Pause(ctx, c.ID); err != nil {
			return nil, errors.Join(status.Errorf(codes.Unavailable, "pause %s: %v", c.name, err),
				undo(context.WithoutCancel(ctx)))
		}
		paused = append(paused, c)
	}
	return undo, nil
}
