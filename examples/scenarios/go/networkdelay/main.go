// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command networkdelay-scenario adds latency to a component's outgoing
// traffic with a Chaos Mesh NetworkChaos delay, and asserts its readiness
// check (which calls a dependency) gets slower by at least the injected
// latency, then fast again once reverted. Needs the chaos-mesh capability.
//
//	chaos-lab run -s NetworkDelayIsVisible --set component=api ...
package main

import (
	"context"
	"slices"
	"time"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

type networkDelay struct{}

func (networkDelay) Name() string { return "NetworkDelayIsVisible" }

func (networkDelay) Description() string {
	return "Delay a component's outgoing traffic; assert its readiness check slows by the delay, and recovers."
}

func (networkDelay) Required() []scenario.Capability {
	return []scenario.Capability{scenario.ChaosMesh}
}

// latency is what is injected; a readiness check that opens one connection to
// its dependency pays it at least once. Kept well under the sample api's own
// one-second timeout, so the check slows down rather than fails.
const latency = 250 * time.Millisecond

func (networkDelay) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	comp := t.Param("component")
	if comp == "" {
		return t.Fail("--set component=<name> is required")
	}
	if !t.WaitForReady(ctx, comp, 200, time.Minute) {
		return t.Fail("%s was not ready before the delay", comp)
	}
	base, err := median(ctx, t, comp)
	if err != nil {
		return t.Fail("baseline: %v", err)
	}
	h, err := t.NetworkDelay(ctx, comp, latency.String(), "5m")
	if err != nil {
		return t.Fail("delay: %v", err)
	}
	//nolint:errcheck // a safety net; the run reverts explicitly
	defer func() { _ = h.Revert(context.WithoutCancel(ctx)) }()
	if ok, werr := h.WaitInjected(ctx); werr != nil || !ok {
		return t.Fail("the delay was not injected: %v", werr)
	}
	delayed, err := median(ctx, t, comp)
	if err != nil {
		return t.Fail("under delay: %v", err)
	}
	if rerr := h.Revert(ctx); rerr != nil {
		return t.Fail("revert: %v", rerr)
	}
	// Recovery is not instant: the delay leaves the pod's interface some time
	// after Chaos Mesh lets the experiment go. Wait for it, within a bound.
	var after time.Duration
	recovered := false
	for deadline := time.Now().Add(time.Minute); !recovered && time.Now().Before(deadline); {
		if after, err = median(ctx, t, comp); err != nil {
			return t.Fail("after revert: %v", err)
		}
		recovered = after < base+latency/2
	}
	// Timings vary run to run, so steps report the check, not the numbers.
	slower := delayed-base >= latency
	t.Step("readiness slowed by at least %s under delay: %v", latency, slower)
	t.Step("readiness fast again after revert: %v", recovered)
	if !slower {
		return t.Fail("readiness took %s with %s injected against %s before: the delay had no effect", delayed, latency, base)
	}
	if !recovered {
		return t.Fail("readiness still took %s after revert (was %s)", after, base)
	}
	return t.Pass("%s's readiness slowed by the injected %s and recovered", comp, latency)
}

// median times five readiness checks.
func median(ctx context.Context, t *scenario.Target, comp string) (time.Duration, error) {
	var ds []time.Duration
	for range 5 {
		start := time.Now()
		if _, err := t.HTTPReady(ctx, comp); err != nil {
			return 0, err
		}
		ds = append(ds, time.Since(start))
	}
	slices.Sort(ds)
	return ds[len(ds)/2], nil
}

func main() { scenario.Serve(networkDelay{}) }
