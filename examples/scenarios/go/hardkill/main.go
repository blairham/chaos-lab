// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command hardkill-scenario is an example scenario plugin: it SIGKILLs every
// pod of a component and asserts the component comes back ready. It needs
// nothing but the infra-fault capability, so it runs on any environment.
//
// Build it into the plugin dir (make examples) and run it against an existing
// deployment:
//
//	chaos-lab run -s HardKillRecovery --set component=api \
//	  -attach -context kind-dev -namespace shop \
//	  -component api=app=api -port api=8080
//
// The component must serve its readiness path (ComponentRef.ready_path,
// default /ready) on its HTTP port. On a cluster with Chaos Mesh the Target
// kills containers and the pods' restart policy brings them back, so bare pods
// work; without it the pods need a controller that replaces them, and a
// component without one is skipped.
package main

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

type hardKillRecovery struct{}

func (hardKillRecovery) Name() string { return "HardKillRecovery" }

func (hardKillRecovery) Description() string {
	return "SIGKILL every pod of a component; assert it is replaced and ready again within a timeout."
}

func (hardKillRecovery) Required() []scenario.Capability {
	return []scenario.Capability{scenario.InfraFault}
}

// Parameters (--set key=value).
const (
	componentParam = "component" // what to kill; required
	timeoutParam   = "timeout"   // how long to wait for readiness; default 60s
)

func (hardKillRecovery) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	comp := t.Param(componentParam)
	if comp == "" {
		return t.Fail("--set %s=<name> is required", componentParam)
	}
	timeout, err := time.ParseDuration(t.ParamOr(timeoutParam, "60s"))
	if err != nil {
		return t.Fail("--set %s: %v", timeoutParam, err)
	}

	before, err := t.PodStatuses(ctx, comp)
	if err != nil {
		return t.Fail("list %s pods: %v", comp, err)
	}
	if len(before) == 0 {
		return t.Skip("%s has no pods to kill", comp)
	}
	t.Step("hard-killing %d pod(s) of %s: %v", len(before), comp, podNames(before))
	if kerr := t.HardKill(ctx, comp); kerr != nil {
		if status.Code(kerr) == codes.FailedPrecondition {
			return t.Skip("%s cannot be hard-killed here: %v", comp, status.Convert(kerr).Message())
		}
		return t.Fail("hard-kill failed: %v", kerr)
	}

	if !t.WaitForReady(ctx, comp, 200, timeout) {
		return t.Fail("%s did not answer its readiness path with 200 within %s", comp, timeout)
	}
	after, err := t.PodStatuses(ctx, comp)
	if err != nil {
		return t.Fail("list %s pods after recovery: %v", comp, err)
	}
	t.Step("after recovery: %d pod(s) %v", len(after), podNames(after))

	// Evidence the kill happened. A pod that kept its UID was not replaced,
	// so its container must have restarted in place; one with a new UID was
	// replaced by its controller. A pod with the same UID and the same
	// restart count was never killed at all.
	inPlace, replaced := 0, 0
	byUID := map[string]scenario.PodStatus{}
	for _, p := range after {
		byUID[p.UID] = p
	}
	for _, b := range before {
		a, kept := byUID[b.UID]
		switch {
		case !kept:
			replaced++
		case a.Restarts > b.Restarts:
			inPlace++
			t.Step("pod %s: same uid, restarts %d -> %d", a.Name, b.Restarts, a.Restarts)
		default:
			return t.Fail("pod %s was not killed: same uid and still %d restart(s)", b.Name, b.Restarts)
		}
	}
	t.Step("kill evidence: %d restarted in place, %d replaced", inPlace, replaced)
	return t.Pass("%s recovered from a hard kill within %s", comp, timeout)
}

func podNames(ps []scenario.PodStatus) []string {
	names := make([]string, 0, len(ps))
	for _, p := range ps {
		names = append(names, p.Name)
	}
	return names
}

func main() { scenario.Serve(hardKillRecovery{}) }
