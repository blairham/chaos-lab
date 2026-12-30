// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Fault is an injected generic fault. Inject returns once it is in effect;
// Revert returns once it is gone, and is safe to defer and to call twice.
type Fault struct {
	h        *chaos.FaultHandle
	cli      chaos.TargetClient
	reverted bool
}

// Kind is the fault's kind, which is also its capability.
func (f *Fault) Kind() string { return f.h.GetKind() }

// Revert removes the fault.
func (f *Fault) Revert(ctx context.Context) error {
	if f.reverted {
		return nil
	}
	if _, err := f.cli.RevertFault(ctx, f.h); err != nil {
		return err
	}
	f.reverted = true
	return nil
}

// InjectFault injects a generic fault as req describes it. Prefer the typed
// helpers below; a scenario that uses one declares its capability (Partition
// needs NetworkPartition, and so on).
func (t *Target) InjectFault(ctx context.Context, req *chaos.FaultReq) (*Fault, error) {
	h, err := t.cli.InjectFault(ctx, req)
	if err != nil {
		return nil, err
	}
	return &Fault{h: h, cli: t.cli}, nil
}

// Partition cuts component off from other in direction ("to", "from" or
// "both"; empty is both). An empty other cuts all of its traffic. duration
// bounds it ("5m"); empty lasts until Revert.
func (t *Target) Partition(ctx context.Context, component, other, direction, duration string) (*Fault, error) {
	return t.InjectFault(ctx, &chaos.FaultReq{
		Kind: chaos.CapNetworkPartition, Component: component, TargetComponent: other,
		Direction: direction, Duration: duration,
	})
}

// Delay adds latency ("250ms") to component's outgoing traffic.
func (t *Target) Delay(ctx context.Context, component, latency, duration string) (*Fault, error) {
	return t.InjectFault(ctx, &chaos.FaultReq{
		Kind: chaos.CapNetworkDelay, Component: component, Latency: latency, Duration: duration,
	})
}

// StressCPUFault burns load percent of a CPU in each of workers processes,
// charged to component's containers.
func (t *Target) StressCPUFault(
	ctx context.Context,
	component string,
	workers, load int32,
	duration string,
) (*Fault, error) {
	return t.InjectFault(ctx, &chaos.FaultReq{
		Kind: chaos.CapCPUStress, Component: component, Workers: workers, Load: load, Duration: duration,
	})
}

// StressMemoryFault holds size ("256MB") of memory in each of workers
// processes, charged to component's containers.
func (t *Target) StressMemoryFault(
	ctx context.Context, component string, workers int32, size, duration string,
) (*Fault, error) {
	return t.InjectFault(ctx, &chaos.FaultReq{
		Kind: chaos.CapMemoryStress, Component: component, Workers: workers, Size: size, Duration: duration,
	})
}

// Pause freezes component's containers until Revert.
func (t *Target) Pause(ctx context.Context, component, duration string) (*Fault, error) {
	return t.InjectFault(ctx, &chaos.FaultReq{Kind: chaos.CapPause, Component: component, Duration: duration})
}
