// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"encoding/json"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// ChaosHandle is a live (or rendered) Chaos Mesh experiment. The typical pattern
// is: inject, defer Revert, optionally WaitInjected, then assert.
type ChaosHandle struct {
	h   *chaos.ChaosMeshHandle
	cli chaos.TargetClient
}

// Name is the applied CR name.
func (c *ChaosHandle) Name() string { return c.h.GetName() }

// RenderedYAML is the CR YAML (populated only on a dry-run inject).
func (c *ChaosHandle) RenderedYAML() string { return c.h.GetRenderedYaml() }

// WaitInjected blocks until the experiment reports AllInjected, or times out.
func (c *ChaosHandle) WaitInjected(ctx context.Context) (bool, error) {
	r, err := c.cli.WaitChaosInjected(ctx, c.h)
	if err != nil {
		return false, err
	}
	return r.GetValue(), nil
}

// Revert deletes the experiment CR (recovers the fault). Safe to defer.
func (c *ChaosHandle) Revert(ctx context.Context) error {
	_, err := c.cli.RevertChaosMesh(ctx, c.h)
	return err
}

// InjectChaosMesh applies an arbitrary Chaos Mesh CR (kind + .spec JSON) with
// its own selector. Prefer the typed helpers below, or InjectChaosMeshOn,
// which select a component's pods from the environment; use this for faults
// they don't yet cover.
func (t *Target) InjectChaosMesh(ctx context.Context, kind, specJSON, duration string) (*ChaosHandle, error) {
	return t.inject(ctx, &chaos.ChaosMeshReq{Kind: kind, SpecJson: specJSON, Duration: duration})
}

// InjectChaosMeshOn applies a Chaos Mesh CR to a component's pods: the Target
// writes spec.selector (and, for a container fault, spec.containerNames) from
// the environment's descriptor, so it selects the same pods as every other
// primitive on any provider.
func (t *Target) InjectChaosMeshOn(
	ctx context.Context,
	component, kind string,
	spec map[string]any,
	duration string,
) (*ChaosHandle, error) {
	return t.injectSpec(ctx, kind, component, "", spec, duration)
}

func (t *Target) inject(ctx context.Context, req *chaos.ChaosMeshReq) (*ChaosHandle, error) {
	kind := req.GetKind()
	h, err := t.cli.InjectChaosMesh(ctx, req)
	if err != nil {
		return nil, err
	}
	// On a dry-run, the host renders the CR instead of applying it — surface it.
	if y := h.GetRenderedYaml(); y != "" {
		t.Step("[dry-run] would apply %s:\n%s", kind, y)
	}
	return &ChaosHandle{h: h, cli: t.cli}, nil
}

func (t *Target) injectSpec(
	ctx context.Context,
	kind, component, targetComponent string,
	spec map[string]any,
	dur string,
) (*ChaosHandle, error) {
	b, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return t.inject(ctx, &chaos.ChaosMeshReq{
		Kind: kind, SpecJson: string(b), Duration: dur, Component: component, TargetComponent: targetComponent,
	})
}

// ── typed Chaos Mesh faults ───────────────────────────────────────────────────

// Chaos Mesh spec vocabulary. These are the CR's own field names and enum values, not
// ours — named so a typo becomes a compile error rather than a spec Chaos Mesh silently
// ignores, which is hard to spot because an ignored selector still injects, just at the
// wrong scope.
const (
	specAction   = "action"
	specMode     = "mode"
	modeOne      = "one"
	modeAll      = "all"
	kindPodChaos = "PodChaos"

	kindNetworkChaos = "NetworkChaos"
	kindStressChaos  = "StressChaos"
	kindIOChaos      = "IOChaos"
)

// PodKill SIGKILLs one of a component's pods (one-shot PodChaos pod-kill).
func (t *Target) PodKill(ctx context.Context, component string) (*ChaosHandle, error) {
	return t.injectSpec(ctx, kindPodChaos, component, "", map[string]any{
		specAction: "pod-kill",
		specMode:   modeOne,
	}, "")
}

// PodFailure makes a component's pods unavailable for duration (PodChaos pod-failure).
func (t *Target) PodFailure(ctx context.Context, component, duration string) (*ChaosHandle, error) {
	return t.injectSpec(ctx, kindPodChaos, component, "", map[string]any{
		specAction: "pod-failure",
		specMode:   modeAll,
	}, duration)
}

// NetworkPartition isolates a component's traffic in direction ("to"/"from"/"both")
// for duration (NetworkChaos partition).
func (t *Target) NetworkPartition(ctx context.Context, component, direction, duration string) (*ChaosHandle, error) {
	if direction == "" {
		direction = "both"
	}
	return t.injectSpec(ctx, kindNetworkChaos, component, "", map[string]any{
		specAction:  "partition",
		specMode:    modeAll,
		"direction": direction,
	}, duration)
}

// NetworkPartitionFrom cuts a component off from one other component in
// direction ("to"/"from"/"both") for duration (NetworkChaos partition with a
// target): the rest of its traffic is untouched.
func (t *Target) NetworkPartitionFrom(
	ctx context.Context,
	component, other, direction, duration string,
) (*ChaosHandle, error) {
	if direction == "" {
		direction = "both"
	}
	return t.injectSpec(ctx, kindNetworkChaos, component, other, map[string]any{
		specAction:  "partition",
		specMode:    modeAll,
		"direction": direction,
	}, duration)
}

// NetworkDelay adds latency to a component's traffic for duration (NetworkChaos delay).
func (t *Target) NetworkDelay(ctx context.Context, component, latency, duration string) (*ChaosHandle, error) {
	return t.injectSpec(ctx, kindNetworkChaos, component, "", map[string]any{
		specAction: "delay",
		specMode:   modeAll,
		"delay":    map[string]any{"latency": latency},
	}, duration)
}

// NetworkLoss drops a percentage of a component's packets for duration (NetworkChaos loss).
func (t *Target) NetworkLoss(ctx context.Context, component, lossPercent, duration string) (*ChaosHandle, error) {
	// The action, its spec block and the block's field are all named "loss".
	const loss = "loss"
	return t.injectSpec(ctx, kindNetworkChaos, component, "", map[string]any{
		specAction: loss,
		specMode:   modeAll,
		loss:       map[string]any{loss: lossPercent},
	}, duration)
}

// StressCPU burns CPU on a component's pods for duration (StressChaos).
func (t *Target) StressCPU(
	ctx context.Context,
	component string,
	workers, load int,
	duration string,
) (*ChaosHandle, error) {
	return t.injectSpec(ctx, kindStressChaos, component, "", map[string]any{
		specMode:    modeAll,
		"stressors": map[string]any{"cpu": map[string]any{"workers": workers, "load": load}},
	}, duration)
}

// StressMemory allocates memory on a component's pods for duration (StressChaos).
func (t *Target) StressMemory(
	ctx context.Context,
	component string,
	workers int,
	size, duration string,
) (*ChaosHandle, error) {
	return t.injectSpec(ctx, kindStressChaos, component, "", map[string]any{
		specMode:    modeAll,
		"stressors": map[string]any{"memory": map[string]any{"workers": workers, "size": size}},
	}, duration)
}

// IOFault makes file operations under path on a component's volume fail with
// errno (5 is EIO) for percent of calls, for duration (IOChaos fault).
// volumePath is the volume's mount point in the container; path may be a glob
// under it, empty for all of it.
func (t *Target) IOFault(
	ctx context.Context,
	component, volumePath, path string,
	errno, percent int,
	duration string,
) (*ChaosHandle, error) {
	spec := map[string]any{
		specAction:   "fault",
		specMode:     modeAll,
		"volumePath": volumePath,
		"errno":      errno,
		"percent":    percent,
	}
	if path != "" {
		spec["path"] = path
	}
	return t.injectSpec(ctx, kindIOChaos, component, "", spec, duration)
}
