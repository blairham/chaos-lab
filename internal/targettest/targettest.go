// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package targettest is the conformance suite every Target must pass. Each
// primitive is defined by what a scenario can observe through the Target
// itself (ListPods' names, UIDs, restart counts and readiness, PodReady,
// Exec's reply), never through the backend, so the same suite judges any
// backend. A Target may advertise a capability only if the behavior that
// capability promises passes here on that backend.
package targettest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Fixture is a Target under test and the components its environment has.
type Fixture struct {
	Target chaos.TargetServer
	// Controlled is a component of one pod that a controller replaces when it
	// is deleted, and that Scale resizes. Its container has a POSIX shell.
	Controlled string
	// Bare is a component of one pod that nothing replaces, whose container
	// restarts in place when it dies. Empty when the backend has none.
	Bare string
	// Peer is a component of one pod that serves HTTP at PeerURL, an address
	// the Controlled component's container reaches with busybox wget. The
	// network faults are observed between the two. Empty skips them.
	Peer    string
	PeerURL string
	// Timeout bounds each wait for a state. Zero means two minutes.
	Timeout time.Duration
}

// pod is one instance as the Target reports it.
type pod struct {
	uid      string
	restarts int32
	ready    bool
}

// Run runs every conformance test against f.
func Run(t *testing.T, f Fixture) {
	t.Helper()
	if f.Timeout == 0 {
		f.Timeout = 2 * time.Minute
	}
	info, err := f.Target.Info(t.Context(), &chaos.Empty{})
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	caps := chaos.TargetCapabilityNames(info)
	has := func(c string) bool { return slices.Contains(caps, c) }
	t.Logf("%s Target %q advertises %v", info.GetName(), info.GetLabel(), caps)

	// The order matters only for speed: every test waits for the component to
	// be back to one ready pod before it returns.
	t.Run("ListPods", func(t *testing.T) { f.listPods(t) })
	t.Run("PodReady", func(t *testing.T) { f.podReady(t) })
	t.Run("Exec", func(t *testing.T) {
		if !has(chaos.CapExec) {
			t.Skip("exec is not advertised")
		}
		f.exec(t)
	})
	t.Run("ContainerUsage", func(t *testing.T) {
		if !has(chaos.CapContainerUsage) {
			t.Skip("container-usage is not advertised")
		}
		f.containerUsage(t)
	})
	t.Run("DeletePod", func(t *testing.T) { f.deletePod(t) })
	t.Run("HardKill/Controlled", func(t *testing.T) { f.hardKillControlled(t, has(chaos.CapKillInPlace)) })
	t.Run("HardKill/Bare", func(t *testing.T) {
		if f.Bare == "" {
			t.Skip("the backend has no bare component")
		}
		f.hardKillBare(t, has(chaos.CapKillInPlace))
	})
	t.Run("Scale", func(t *testing.T) { f.scale(t) })
	f.runFaults(t, info)
}

func (f Fixture) pods(ctx context.Context, t *testing.T, comp string) map[string]pod {
	t.Helper()
	l, err := f.Target.ListPods(ctx, &chaos.Component{Component: comp})
	if err != nil {
		t.Fatalf("ListPods(%s): %v", comp, err)
	}
	if len(l.GetStatuses()) != len(l.GetPods()) {
		t.Fatalf("ListPods(%s): %d statuses for %d pods", comp, len(l.GetStatuses()), len(l.GetPods()))
	}
	out := map[string]pod{}
	for i, name := range l.GetPods() {
		s := l.GetStatuses()[i]
		if s.GetName() != name {
			t.Fatalf("ListPods(%s): status %d is %q, pod %d is %q", comp, i, s.GetName(), i, name)
		}
		out[name] = pod{uid: s.GetUid(), restarts: s.GetRestarts(), ready: s.GetReady()}
	}
	return out
}

// await polls the component until ok holds for its pods, and fails the test
// with the last state when it does not within the fixture's timeout.
func (f Fixture) await(t *testing.T, comp, what string, ok func(map[string]pod) bool) map[string]pod {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), f.Timeout)
	defer cancel()
	for {
		got := f.pods(ctx, t, comp)
		if ok(got) {
			return got
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %s did not happen within %s; pods: %+v", comp, what, f.Timeout, got)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// oneReady waits for exactly n pods, all ready.
func (f Fixture) nReady(t *testing.T, comp string, n int) map[string]pod {
	t.Helper()
	return f.await(t, comp, fmt.Sprintf("%d ready pods", n), func(ps map[string]pod) bool {
		if len(ps) != n {
			return false
		}
		for _, p := range ps {
			if !p.ready {
				return false
			}
		}
		return true
	})
}

func only(t *testing.T, ps map[string]pod) (string, pod) {
	t.Helper()
	if len(ps) != 1 {
		t.Fatalf("want one pod, have %v", slices.Sorted(maps.Keys(ps)))
	}
	for n, p := range ps {
		return n, p
	}
	panic("unreachable")
}

// ListPods names every instance with a distinct, non-empty UID.
func (f Fixture) listPods(t *testing.T) {
	t.Helper()
	ps := f.nReady(t, f.Controlled, 1)
	seen := map[string]bool{}
	for name, p := range ps {
		if name == "" || p.uid == "" || seen[p.uid] {
			t.Errorf("pod %q has UID %q; want a distinct, non-empty one", name, p.uid)
		}
		seen[p.uid] = true
	}
	if _, err := f.Target.ListPods(t.Context(), &chaos.Component{Component: "no-such-component"}); err == nil {
		t.Error("ListPods of a component the environment does not have succeeded")
	}
}

// PodReady agrees with ListPods for a ready pod, and is false or an error for
// a pod that does not exist.
func (f Fixture) podReady(t *testing.T) {
	t.Helper()
	name, _ := only(t, f.nReady(t, f.Controlled, 1))
	r, err := f.Target.PodReady(t.Context(), &chaos.PodRef{Component: f.Controlled, Pod: name})
	if err != nil || !r.GetValue() {
		t.Errorf("PodReady(%s) = %v, %v; ListPods says it is ready", name, r.GetValue(), err)
	}
	r, err = f.Target.PodReady(t.Context(), &chaos.PodRef{Component: f.Controlled, Pod: name + "-gone"})
	if err == nil && r.GetValue() {
		t.Error("PodReady of a pod that does not exist is true")
	}
}

// Exec runs argv in the component's container and reports its streams and
// exit status; a failing command is a reply, not an error.
func (f Fixture) exec(t *testing.T) {
	t.Helper()
	f.nReady(t, f.Controlled, 1)
	r, err := f.Target.Exec(t.Context(), &chaos.ExecReq{
		Component: f.Controlled, Argv: []string{"sh", "-c", "cat; echo err >&2; exit 4"}, Stdin: []byte("in"),
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if r.GetExitCode() != 4 || string(r.GetStdout()) != "in" || string(r.GetStderr()) != "err\n" {
		t.Errorf("Exec: exit %d, stdout %q, stderr %q; want 4, \"in\", \"err\\n\"",
			r.GetExitCode(), r.GetStdout(), r.GetStderr())
	}
}

// ContainerUsage reports the controlled pod's container with memory in use and
// CPU seconds that only grow as the platform samples them again.
func (f Fixture) containerUsage(t *testing.T) {
	t.Helper()
	ps := f.nReady(t, f.Controlled, 1)
	name, _ := only(t, ps)
	first := f.usage(t, name)
	if first.GetMemoryBytes() <= 0 || first.GetCpuSeconds() < 0 {
		t.Fatalf("ContainerUsage: %v; want memory in use", first)
	}
	deadline := time.Now().Add(f.Timeout)
	for {
		next := f.usage(t, name)
		if next.GetSampledAtMs() > first.GetSampledAtMs() {
			if next.GetCpuSeconds() < first.GetCpuSeconds() {
				t.Errorf("CPU seconds went from %v to %v with no restart", first.GetCpuSeconds(), next.GetCpuSeconds())
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sample time never moved past %d", first.GetSampledAtMs())
		}
		time.Sleep(time.Second)
	}
}

// usage is the controlled component's first container's usage, waiting while
// the platform has not sampled it yet (Unavailable).
func (f Fixture) usage(t *testing.T, pod string) *chaos.ContainerUsage {
	t.Helper()
	deadline := time.Now().Add(f.Timeout)
	for {
		got, err := f.Target.ContainerUsage(t.Context(), &chaos.ContainerUsageReq{Component: f.Controlled})
		if err == nil {
			if len(got.GetContainers()) == 0 || got.GetContainers()[0].GetPod() != pod {
				t.Fatalf("ContainerUsage: %v; want %s's containers", got.GetContainers(), pod)
			}
			return got.GetContainers()[0]
		}
		if status.Code(err) != codes.Unavailable || time.Now().After(deadline) {
			t.Fatalf("ContainerUsage: %v", err)
		}
		time.Sleep(time.Second)
	}
}

// DeletePod (grace 0) of a controlled pod: that instance's UID is gone, and the
// controller brings the component back to one ready pod.
func (f Fixture) deletePod(t *testing.T) {
	t.Helper()
	name, before := only(t, f.nReady(t, f.Controlled, 1))
	if _, err := f.Target.DeletePod(t.Context(), &chaos.DeletePodReq{Component: f.Controlled, Pod: name}); err != nil {
		t.Fatalf("DeletePod: %v", err)
	}
	f.await(t, f.Controlled, "a replacement", func(ps map[string]pod) bool {
		if len(ps) != 1 {
			return false
		}
		_, p := only(t, ps)
		return p.uid != before.uid && p.ready
	})
}

// HardKill of a controlled component. With kill-in-place the container is
// killed in place: same UID, restarts up, ready again. Without it the instance
// is removed with no grace and replaced: new UID, ready.
func (f Fixture) hardKillControlled(t *testing.T, inPlace bool) {
	t.Helper()
	_, before := only(t, f.nReady(t, f.Controlled, 1))
	if _, err := f.Target.HardKill(t.Context(), &chaos.Component{Component: f.Controlled}); err != nil {
		t.Fatalf("HardKill: %v", err)
	}
	if inPlace {
		f.await(t, f.Controlled, "a restart in place", restartedInPlace(t, before))
		return
	}
	f.await(t, f.Controlled, "a replacement", func(ps map[string]pod) bool {
		if len(ps) != 1 {
			return false
		}
		_, p := only(t, ps)
		return p.uid != before.uid && p.ready
	})
}

// HardKill of a bare component. With kill-in-place it restarts in place.
// Without it a removal would lose the instance for good, so HardKill must
// refuse with FailedPrecondition and leave it as it was.
func (f Fixture) hardKillBare(t *testing.T, inPlace bool) {
	t.Helper()
	_, before := only(t, f.nReady(t, f.Bare, 1))
	_, err := f.Target.HardKill(t.Context(), &chaos.Component{Component: f.Bare})
	if !inPlace {
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("HardKill of a bare instance without kill-in-place: err = %v, want FailedPrecondition", err)
		}
		_, after := only(t, f.pods(t.Context(), t, f.Bare))
		if after.uid != before.uid || after.restarts != before.restarts {
			t.Fatalf("a refused HardKill changed the pod: %+v -> %+v", before, after)
		}
		return
	}
	if err != nil {
		t.Fatalf("HardKill: %v", err)
	}
	f.await(t, f.Bare, "a restart in place", restartedInPlace(t, before))
}

func restartedInPlace(t *testing.T, before pod) func(map[string]pod) bool {
	t.Helper()
	return func(ps map[string]pod) bool {
		if len(ps) != 1 {
			return false
		}
		_, p := only(t, ps)
		return p.uid == before.uid && p.restarts > before.restarts && p.ready
	}
}

// Scale changes how many ready pods the component has, and back.
func (f Fixture) scale(t *testing.T) {
	t.Helper()
	f.nReady(t, f.Controlled, 1)
	for _, n := range []int32{2, 1} {
		if _, err := f.Target.Scale(t.Context(), &chaos.ScaleReq{Component: f.Controlled, Replicas: n}); err != nil {
			t.Fatalf("Scale to %d: %v", n, err)
		}
		f.nReady(t, f.Controlled, int(n))
	}
}
