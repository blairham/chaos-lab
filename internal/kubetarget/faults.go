// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// noPause is why the kube Target never offers the pause fault.
const noPause = "Kubernetes cannot freeze a container"

// Chaos Mesh spec keys and values the faults use.
const (
	specAction = "action"
	specMode   = "mode"
	modeAll    = "all"
)

// noChaosMesh is why the Chaos Mesh-backed faults are not offered.
const noChaosMesh = "the cluster has no Chaos Mesh"

// meshFaults are the generic faults this Target delivers through Chaos Mesh,
// and kill-in-place, which its PodChaos container-kill gives HardKill.
var meshFaults = []string{
	chaos.CapKillInPlace, chaos.CapNetworkPartition, chaos.CapNetworkDelay, chaos.CapCPUStress, chaos.CapMemoryStress,
}

// faultCaps adds the fault capabilities to extra, and the reason for each one
// not offered to why.
func (t *Target) faultCaps(extra []string, why map[string]string) []string {
	if t.chaosMesh {
		extra = append(extra, meshFaults...)
	} else {
		for _, c := range meshFaults {
			why[c] = noChaosMesh
		}
	}
	why[chaos.CapPause] = noPause
	return extra
}

// faultSpec renders a generic fault as the Chaos Mesh experiment that does
// it: its kind and spec.
func faultSpec(req *chaos.FaultReq) (string, map[string]any, error) {
	switch req.GetKind() {
	case chaos.CapNetworkPartition:
		dir := req.GetDirection()
		switch dir {
		case "":
			dir = "both"
		case "to", "from", "both":
		default:
			return "", nil, status.Errorf(codes.InvalidArgument,
				"network-partition: direction %q is not to, from or both", dir)
		}
		return kindNetworkChaos, map[string]any{specAction: "partition", specMode: modeAll, "direction": dir}, nil
	case chaos.CapNetworkDelay:
		d, err := time.ParseDuration(req.GetLatency())
		if err != nil || d <= 0 {
			return "", nil, status.Errorf(codes.InvalidArgument,
				"network-delay: latency %q is not a positive duration", req.GetLatency())
		}
		return kindNetworkChaos, map[string]any{
			specAction: "delay", specMode: modeAll, "delay": map[string]any{"latency": d.String()},
		}, nil
	case chaos.CapCPUStress:
		load := req.GetLoad()
		if load == 0 {
			load = 100
		}
		if load < 0 || load > 100 {
			return "", nil, status.Errorf(codes.InvalidArgument, "cpu-stress: load %d is not 1 to 100", load)
		}
		return kindStressChaos, map[string]any{
			specMode:    modeAll,
			"stressors": map[string]any{"cpu": map[string]any{"workers": workers(req), "load": load}},
		}, nil
	case chaos.CapMemoryStress:
		if req.GetSize() == "" {
			return "", nil, status.Error(codes.InvalidArgument, "memory-stress: size is required (\"256MB\")")
		}
		return kindStressChaos, map[string]any{
			specMode:    modeAll,
			"stressors": map[string]any{"memory": map[string]any{"workers": workers(req), "size": req.GetSize()}},
		}, nil
	case chaos.CapPause:
		return "", nil, status.Error(codes.FailedPrecondition, "pause: "+noPause)
	}
	return "", nil, status.Errorf(codes.InvalidArgument,
		"unknown fault kind %q (known: %s)", req.GetKind(), strings.Join(chaos.FaultKinds, ", "))
}

func workers(req *chaos.FaultReq) int32 {
	if w := req.GetWorkers(); w > 0 {
		return w
	}
	return 1
}

// InjectFault delivers a generic fault as a Chaos Mesh experiment on the
// component's pods, and returns once Chaos Mesh reports it injected. An
// experiment that does not inject is deleted before the error returns.
func (t *Target) InjectFault(ctx context.Context, req *chaos.FaultReq) (*chaos.FaultHandle, error) {
	if req.GetComponent() == "" {
		return nil, status.Error(codes.InvalidArgument, "a fault needs a component")
	}
	kind, spec, err := faultSpec(req)
	if err != nil {
		return nil, err
	}
	if !t.chaosMesh {
		return nil, status.Errorf(codes.FailedPrecondition, "%s: %s", req.GetKind(), noChaosMesh)
	}
	if req.GetDuration() != "" {
		if _, derr := time.ParseDuration(req.GetDuration()); derr != nil {
			return nil, status.Errorf(codes.InvalidArgument, "duration %q: %v", req.GetDuration(), derr)
		}
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	mreq := &chaos.ChaosMeshReq{
		Kind: kind, SpecJson: string(b), Duration: req.GetDuration(), Component: req.GetComponent(),
	}
	if req.GetKind() == chaos.CapNetworkPartition {
		mreq.TargetComponent = req.GetTargetComponent()
	}
	h, err := t.InjectChaosMesh(ctx, mreq)
	if err != nil {
		return nil, err
	}
	ok, err := t.WaitChaosInjected(ctx, h)
	if err != nil || !ok.GetValue() {
		_, rerr := t.RevertChaosMesh(context.WithoutCancel(ctx), h)
		if err == nil {
			err = status.Errorf(codes.DeadlineExceeded, "%s was not injected within %s", req.GetKind(), t.chaosTimeout)
		}
		if rerr != nil {
			err = status.Errorf(status.Code(err), "%v (and its revert: %v)", err, rerr)
		}
		return nil, err
	}
	return &chaos.FaultHandle{
		Id: h.GetKind() + "/" + h.GetNamespace() + "/" + h.GetName(), Kind: req.GetKind(), Component: req.GetComponent(),
	}, nil
}

// RevertFault deletes the fault's experiment and returns once Chaos Mesh has
// recovered it.
func (t *Target) RevertFault(ctx context.Context, h *chaos.FaultHandle) (*chaos.Empty, error) {
	parts := strings.SplitN(h.GetId(), "/", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, status.Errorf(codes.InvalidArgument, "fault handle %q is not this Target's", h.GetId())
	}
	return t.RevertChaosMesh(ctx, &chaos.ChaosMeshHandle{Kind: parts[0], Namespace: parts[1], Name: parts[2]})
}
