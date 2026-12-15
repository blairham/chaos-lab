// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command networkpartition-scenario cuts a component off from one dependency
// with a Chaos Mesh NetworkChaos partition, asserts the component reports
// itself not ready while cut off, and ready again once the partition is
// reverted. Needs the chaos-mesh capability.
//
//	chaos-lab run -s NetworkPartitionRecovery --set component=api --set dependency=redis ...
package main

import (
	"context"
	"time"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

type networkPartition struct{}

func (networkPartition) Name() string { return "NetworkPartitionRecovery" }

func (networkPartition) Description() string {
	return "Partition a component from a dependency; assert it goes not ready, then recovers once reverted."
}

func (networkPartition) Required() []scenario.Capability {
	return []scenario.Capability{scenario.ChaosMesh}
}

func (networkPartition) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	comp, dep := t.Param("component"), t.Param("dependency")
	if comp == "" || dep == "" {
		return t.Fail("--set component=<name> and --set dependency=<name> are required")
	}
	if !t.WaitForReady(ctx, comp, 200, time.Minute) {
		return t.Fail("%s was not ready before the partition", comp)
	}
	h, err := t.NetworkPartitionFrom(ctx, comp, dep, "to", "5m")
	if err != nil {
		return t.Fail("partition: %v", err)
	}
	//nolint:errcheck // a safety net; the run reverts explicitly
	defer func() { _ = h.Revert(context.WithoutCancel(ctx)) }()
	if ok, err := h.WaitInjected(ctx); err != nil || !ok {
		return t.Fail("the partition was not injected: %v", err)
	}
	t.Step("partitioned %s from %s", comp, dep)
	code, ok := waitForCode(ctx, t, comp, func(c int) bool { return c != 200 }, 30*time.Second)
	if !ok {
		return t.Fail("%s still answered 200 while cut off from %s: the partition had no effect", comp, dep)
	}
	t.Step("ready while partitioned: %d", code)
	if err := h.Revert(ctx); err != nil {
		return t.Fail("revert: %v", err)
	}
	t.Step("partition reverted")
	if !t.WaitForReady(ctx, comp, 200, time.Minute) {
		return t.Fail("%s did not recover after the partition was reverted", comp)
	}
	t.Step("ready after revert: 200")
	return t.Pass("%s went not ready when cut off from %s, and recovered", comp, dep)
}

// waitForCode polls the component's readiness until want accepts the code.
func waitForCode(
	ctx context.Context,
	t *scenario.Target,
	comp string,
	want func(int) bool,
	timeout time.Duration,
) (int, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c, err := t.HTTPReady(ctx, comp); err == nil && want(c) {
			return c, true
		}
		select {
		case <-ctx.Done():
			return 0, false
		case <-time.After(500 * time.Millisecond):
		}
	}
	return 0, false
}

func main() { scenario.Serve(networkPartition{}) }
