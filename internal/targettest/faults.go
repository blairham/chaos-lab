// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package targettest

import (
	"context"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// injectedLatency is what Fault/NetworkDelay adds; the slowdown it looks for
// is most of it, since a request pays it at least once.
const injectedLatency = 400 * time.Millisecond

// runFaults runs a test per generic fault kind. A kind the Target advertises
// must do what it promises, observed through the Target; one it does not
// advertise must be explained in TargetInfo.unavailable and refused by
// InjectFault with FailedPrecondition, so a scenario that needs it skips with
// that reason instead of dying mid-run.
func (f Fixture) runFaults(t *testing.T, info *chaos.TargetInfo) {
	t.Helper()
	caps := chaos.TargetCapabilityNames(info)
	tests := map[string]func(*testing.T){
		chaos.CapNetworkPartition: f.partition,
		chaos.CapNetworkDelay:     f.delay,
		chaos.CapCPUStress:        f.cpuStress,
		chaos.CapMemoryStress:     f.memoryStress,
		chaos.CapPause:            f.pause,
	}
	for _, kind := range chaos.FaultKinds {
		t.Run("Fault/"+kind, func(t *testing.T) {
			if !slices.Contains(caps, kind) {
				f.refused(t, info, kind)
				return
			}
			tests[kind](t)
		})
	}
	t.Run("KillInPlace/Explained", func(t *testing.T) {
		if !slices.Contains(caps, chaos.CapKillInPlace) && info.GetUnavailable()[chaos.CapKillInPlace] == "" {
			t.Error("kill-in-place is neither advertised nor explained in TargetInfo.unavailable")
		}
	})
}

// refused checks a fault the Target does not advertise is explained and
// refused, and touches nothing.
func (f Fixture) refused(t *testing.T, info *chaos.TargetInfo, kind string) {
	t.Helper()
	why := info.GetUnavailable()[kind]
	if why == "" {
		t.Errorf("%s is neither advertised nor explained in TargetInfo.unavailable", kind)
	}
	_, err := f.Target.InjectFault(t.Context(), faultReq(kind, f.Controlled, f.Peer))
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("InjectFault(%s), not advertised: err = %v, want FailedPrecondition", kind, err)
	}
	t.Logf("%s is not offered: %s", kind, why)
}

// faultReq is a valid request of each kind.
func faultReq(kind, comp, peer string) *chaos.FaultReq {
	r := &chaos.FaultReq{Kind: kind, Component: comp, Duration: "5m"}
	switch kind {
	case chaos.CapNetworkPartition:
		r.TargetComponent = peer
	case chaos.CapNetworkDelay:
		r.Latency = injectedLatency.String()
	case chaos.CapMemoryStress:
		r.Size = "64MB"
	}
	return r
}

// inject injects a fault and reverts it when the test ends, if the test did
// not.
func (f Fixture) inject(t *testing.T, req *chaos.FaultReq) (revert func()) {
	t.Helper()
	h, err := f.Target.InjectFault(t.Context(), req)
	if err != nil {
		t.Fatalf("InjectFault(%s): %v", req.GetKind(), err)
	}
	done := false
	revert = func() {
		t.Helper()
		if done {
			return
		}
		done = true
		if _, rerr := f.Target.RevertFault(context.WithoutCancel(t.Context()), h); rerr != nil {
			t.Fatalf("RevertFault(%s): %v", req.GetKind(), rerr)
		}
	}
	t.Cleanup(revert)
	return revert
}

// reach fetches PeerURL from inside the Controlled component, and reports
// whether it answered and how long the exec took.
func (f Fixture) reach(t *testing.T) (bool, time.Duration) {
	t.Helper()
	start := time.Now()
	r, err := f.Target.Exec(t.Context(), &chaos.ExecReq{
		Component: f.Controlled, Argv: []string{"wget", "-q", "-T", "3", "-O", "/dev/null", f.PeerURL},
	})
	if err != nil {
		t.Fatalf("Exec wget: %v", err)
	}
	return r.GetExitCode() == 0, time.Since(start)
}

// eventually polls cond until it holds or the fixture's timeout passes.
func (f Fixture) eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(f.Timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %s", what, f.Timeout)
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (f Fixture) needPeer(t *testing.T) {
	t.Helper()
	if f.Peer == "" || f.PeerURL == "" {
		t.Skip("the fixture has no peer to observe a network fault against")
	}
	f.nReady(t, f.Controlled, 1)
	f.nReady(t, f.Peer, 1)
	f.eventually(t, "the peer answering", func() bool { ok, _ := f.reach(t); return ok })
}

// partition: the controlled component cannot reach its peer while the fault
// is in, and can again once it is reverted.
func (f Fixture) partition(t *testing.T) {
	t.Helper()
	f.needPeer(t)
	revert := f.inject(t, faultReq(chaos.CapNetworkPartition, f.Controlled, f.Peer))
	if ok, _ := f.reach(t); ok {
		t.Fatal("the peer answered with the partition in effect")
	}
	revert()
	f.eventually(t, "the peer answering after the revert", func() bool { ok, _ := f.reach(t); return ok })
}

// fastest is the quickest of three fetches of the peer.
func (f Fixture) fastest(t *testing.T) time.Duration {
	t.Helper()
	best := time.Duration(1<<63 - 1)
	for range 3 {
		ok, d := f.reach(t)
		if !ok {
			t.Fatal("the peer did not answer")
		}
		best = min(best, d)
	}
	return best
}

// delay: fetching the peer slows by most of the latency while the fault is
// in, and is fast again after the revert.
func (f Fixture) delay(t *testing.T) {
	t.Helper()
	f.needPeer(t)
	base := f.fastest(t)
	revert := f.inject(t, faultReq(chaos.CapNetworkDelay, f.Controlled, f.Peer))
	if d := f.fastest(t); d < base+injectedLatency*3/4 {
		t.Fatalf("a fetch took %s under %s of latency, against %s before", d, injectedLatency, base)
	}
	revert()
	f.eventually(t, "fetches fast again", func() bool { return f.fastest(t) < base+injectedLatency/2 })
}

// rate is the controlled component's CPU in cores and memory in bytes over two
// samples the platform took after now.
func (f Fixture) rate(t *testing.T, pod string, after time.Time) (cores, memory float64) {
	t.Helper()
	var a *chaos.ContainerUsage
	f.eventually(t, "a usage sample", func() bool {
		a = f.usage(t, pod)
		return a.GetSampledAtMs() > after.UnixMilli()
	})
	var b *chaos.ContainerUsage
	f.eventually(t, "a second usage sample", func() bool {
		b = f.usage(t, pod)
		return b.GetSampledAtMs() > a.GetSampledAtMs()
	})
	secs := float64(b.GetSampledAtMs()-a.GetSampledAtMs()) / 1000
	return (b.GetCpuSeconds() - a.GetCpuSeconds()) / secs, b.GetMemoryBytes()
}

func (f Fixture) needUsage(t *testing.T) string {
	t.Helper()
	info, err := f.Target.Info(t.Context(), &chaos.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(chaos.TargetCapabilityNames(info), chaos.CapContainerUsage) {
		t.Skip("stress is observed through container-usage, which is not advertised")
	}
	name, _ := only(t, f.nReady(t, f.Controlled, 1))
	return name
}

// cpuStress: the component's container uses at least half a core more under
// the stress.
func (f Fixture) cpuStress(t *testing.T) {
	t.Helper()
	pod := f.needUsage(t)
	before, _ := f.rate(t, pod, time.Now())
	start := time.Now()
	revert := f.inject(t, faultReq(chaos.CapCPUStress, f.Controlled, ""))
	under, _ := f.rate(t, pod, start)
	revert()
	if under < before+0.5 {
		t.Fatalf("CPU went from %.2f to %.2f cores under cpu-stress; want half a core more", before, under)
	}
}

// memoryStress: the component's container holds at least half the stress's
// 64MB more under it.
func (f Fixture) memoryStress(t *testing.T) {
	t.Helper()
	pod := f.needUsage(t)
	_, before := f.rate(t, pod, time.Now())
	start := time.Now()
	revert := f.inject(t, faultReq(chaos.CapMemoryStress, f.Controlled, ""))
	_, under := f.rate(t, pod, start)
	revert()
	if under < before+32<<20 {
		t.Fatalf("memory went from %.0f to %.0f bytes under a 64MB memory-stress", before, under)
	}
}

// pause: a paused component runs no command, and does again after the revert,
// as the same instance.
func (f Fixture) pause(t *testing.T) {
	t.Helper()
	_, before := only(t, f.nReady(t, f.Controlled, 1))
	revert := f.inject(t, faultReq(chaos.CapPause, f.Controlled, ""))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r, err := f.Target.Exec(ctx, &chaos.ExecReq{Component: f.Controlled, Argv: []string{"true"}})
	if err == nil && r.GetExitCode() == 0 {
		t.Fatal("a paused component ran a command")
	}
	revert()
	_, after := only(t, f.nReady(t, f.Controlled, 1))
	if after.uid != before.uid {
		t.Errorf("pause replaced the instance: %s -> %s", before.uid, after.uid)
	}
	if r, err := f.Target.Exec(t.Context(), &chaos.ExecReq{Component: f.Controlled, Argv: []string{"true"}}); err != nil ||
		r.GetExitCode() != 0 {
		t.Fatalf("Exec after the revert: %v, exit %d", err, r.GetExitCode())
	}
}
