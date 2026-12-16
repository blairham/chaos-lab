// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command cpustress-scenario burns CPU in a component's pods with a Chaos Mesh
// StressChaos and asserts it stays ready throughout. The evidence the stress
// ran is measured: the component's CPU, as the platform counts its containers
// (ContainerUsage), rises by at least half a core while the stressor runs.
// Needs chaos-mesh and container-usage.
//
//	chaos-lab run -s CPUStressStaysReady --set component=api ...
package main

import (
	"context"
	"time"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

// measureWindow is how much of the stress each CPU reading covers, at least.
const measureWindow = 20 * time.Second

// minRise is how much CPU one stress worker at 100% must add, in cores; less
// than one so a CPU-limited container still passes.
const minRise = 0.5

type cpuStress struct{}

func (cpuStress) Name() string { return "CPUStressStaysReady" }

func (cpuStress) Description() string {
	return "Burn CPU in a component's pods; assert it stays ready under the load."
}

func (cpuStress) Required() []scenario.Capability {
	return []scenario.Capability{scenario.ChaosMesh, scenario.ContainerUsage}
}

func (cpuStress) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	comp := t.Param("component")
	if comp == "" {
		return t.Fail("--set component=<name> is required")
	}
	if !t.WaitForReady(ctx, comp, 200, time.Minute) {
		return t.Fail("%s was not ready before the stress", comp)
	}
	baseline, err := t.CPUCores(ctx, comp, measureWindow)
	if err != nil {
		return t.Fail("CPU before the stress: %v", err)
	}
	t.Step("%s uses %.2f cores before the stress", comp, baseline)
	h, err := t.StressCPU(ctx, comp, 1, 100, "15m")
	if err != nil {
		return t.Fail("stress: %v", err)
	}
	//nolint:errcheck // a safety net; the run reverts explicitly
	defer func() { _ = h.Revert(context.WithoutCancel(ctx)) }()
	if ok, err := h.WaitInjected(ctx); err != nil || !ok {
		return t.Fail("the stress was not injected: %v", err)
	}
	t.Step("CPU stress injected on %s (Chaos Mesh reports AllInjected)", comp)
	under, err := t.CPUCores(ctx, comp, measureWindow)
	if err != nil {
		return t.Fail("CPU under the stress: %v", err)
	}
	if under-baseline < minRise {
		return t.Fail("%s uses %.2f cores under the stress, %.2f before: the load did not land", comp, under, baseline)
	}
	t.Step("%s uses %.2f cores under the stress (measured)", comp, under)
	for range 10 {
		if c, err := t.HTTPReady(ctx, comp); err != nil || c != 200 {
			return t.Fail("%s answered %d (%v) under CPU stress", comp, c, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Step("ready 200 on 10 checks under stress")
	if err := h.Revert(ctx); err != nil {
		return t.Fail("revert: %v", err)
	}
	t.Step("stress reverted")
	return t.Pass("%s stayed ready under CPU stress", comp)
}

func main() { scenario.Serve(cpuStress{}) }
