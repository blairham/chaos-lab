// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// meshFaultTarget is faultTarget whose Chaos Mesh reports every experiment
// AllInjected as it is created, or never when inject is false.
func meshFaultTarget(t *testing.T, inject bool) (*Target, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	tg, dyn := faultTarget(t)
	dyn.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		c, ok := a.(k8stesting.CreateAction)
		if !ok || !inject {
			return false, nil, nil
		}
		if obj, ok := c.GetObject().(*unstructured.Unstructured); ok {
			if err := unstructured.SetNestedSlice(obj.Object, []any{
				map[string]any{"type": "AllInjected", "status": "True"},
			}, "status", "conditions"); err != nil {
				return true, nil, err
			}
		}
		return false, nil, nil
	})
	return tg, dyn
}

func actions(dyn *dynamicfake.FakeDynamicClient) []string {
	out := make([]string, 0, len(dyn.Actions()))
	for _, a := range dyn.Actions() {
		out = append(out, a.GetVerb()+" "+a.GetResource().Resource)
	}
	return out
}

func TestFaultCapsFollowChaosMesh(t *testing.T) {
	for _, mesh := range []bool{false, true} {
		tg, _ := newFake(env(nil))
		tg.chaosMesh = mesh
		ti, err := tg.Info(context.Background(), &chaos.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		caps := chaos.TargetCapabilityNames(ti)
		for _, c := range meshFaults {
			if contains(caps, c) != mesh {
				t.Errorf("chaos mesh %v: advertises %s = %v", mesh, c, !mesh)
			}
			if !mesh && ti.GetUnavailable()[c] != noChaosMesh {
				t.Errorf("without Chaos Mesh, %s's reason is %q", c, ti.GetUnavailable()[c])
			}
		}
		if contains(caps, chaos.CapPause) || ti.GetUnavailable()[chaos.CapPause] != noPause {
			t.Errorf("chaos mesh %v: pause advertised or unexplained: %v", mesh, ti.GetUnavailable())
		}
	}
}

func TestInjectFaultPartitionIsANetworkChaosBetweenTheComponents(t *testing.T) {
	tg, dyn := meshFaultTarget(t, true)
	ctx := context.Background()
	h, err := tg.InjectFault(ctx, &chaos.FaultReq{
		Kind: chaos.CapNetworkPartition, Component: "api", TargetComponent: "redis", Direction: "to", Duration: "1m",
	})
	if err != nil {
		t.Fatal(err)
	}
	obj := created(t, dyn)
	spec := obj.Object["spec"]
	action, _, _ := unstructured.NestedString(obj.Object, "spec", "action")
	dir, _, _ := unstructured.NestedString(obj.Object, "spec", "direction")
	sel, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "selector", "labelSelectors")
	tsel, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "target", "selector", "labelSelectors")
	dur, _, _ := unstructured.NestedString(obj.Object, "spec", "duration")
	if obj.GetKind() != "NetworkChaos" || action != "partition" || dir != "to" ||
		sel["app"] != "api" || tsel["svc"] != "redis" || dur != "1m" {
		t.Errorf("%s spec = %v", obj.GetKind(), spec)
	}
	if h.GetKind() != chaos.CapNetworkPartition || h.GetComponent() != "api" {
		t.Errorf("handle = %v", h)
	}
	if _, err := tg.RevertFault(ctx, h); err != nil {
		t.Fatalf("RevertFault: %v", err)
	}
	if got := actions(dyn); !slices.Contains(got, "delete networkchaos") {
		t.Errorf("RevertFault did not delete the experiment: %v", got)
	}
}

func TestInjectFaultRendersEachKind(t *testing.T) {
	for _, c := range []struct {
		want any
		req  *chaos.FaultReq
		kind string
		path []string
	}{
		{
			req:  &chaos.FaultReq{Kind: chaos.CapNetworkDelay, Latency: "250ms"},
			kind: "NetworkChaos", path: []string{"delay", "latency"}, want: "250ms",
		},
		{
			req:  &chaos.FaultReq{Kind: chaos.CapNetworkPartition},
			kind: "NetworkChaos", path: []string{"direction"}, want: "both",
		},
		{
			req:  &chaos.FaultReq{Kind: chaos.CapCPUStress, Workers: 2},
			kind: "StressChaos", path: []string{"stressors", "cpu", "load"},
			want: float64(100), // through spec_json
		},
		{
			req:  &chaos.FaultReq{Kind: chaos.CapMemoryStress, Size: "64MB"},
			kind: "StressChaos", path: []string{"stressors", "memory", "size"}, want: "64MB",
		},
	} {
		t.Run(c.req.GetKind(), func(t *testing.T) {
			tg, dyn := meshFaultTarget(t, true)
			c.req.Component = "api"
			if _, err := tg.InjectFault(context.Background(), c.req); err != nil {
				t.Fatal(err)
			}
			obj := created(t, dyn)
			got, _, _ := unstructured.NestedFieldNoCopy(obj.Object, append([]string{"spec"}, c.path...)...)
			if obj.GetKind() != c.kind || got != c.want {
				t.Errorf("%s spec.%v = %#v, want %#v; spec %v", obj.GetKind(), c.path, got, c.want, obj.Object["spec"])
			}
		})
	}
}

func TestInjectFaultNotInjectedIsDeletedAndAnError(t *testing.T) {
	tg, dyn := meshFaultTarget(t, false)
	_, err := tg.InjectFault(context.Background(), &chaos.FaultReq{Kind: chaos.CapCPUStress, Component: "api"})
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if got := actions(dyn); !slices.Contains(got, "delete stresschaos") {
		t.Errorf("an experiment that never injected was left behind: %v", got)
	}
}

func TestInjectFaultRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		req  *chaos.FaultReq
		mesh bool
		code codes.Code
	}{
		"no component":    {&chaos.FaultReq{Kind: chaos.CapCPUStress}, true, codes.InvalidArgument},
		"unknown kind":    {&chaos.FaultReq{Kind: "melt", Component: "api"}, true, codes.InvalidArgument},
		"pause":           {&chaos.FaultReq{Kind: chaos.CapPause, Component: "api"}, true, codes.FailedPrecondition},
		"bad latency":     {&chaos.FaultReq{Kind: chaos.CapNetworkDelay, Component: "api", Latency: "soon"}, true, codes.InvalidArgument},
		"bad direction":   {&chaos.FaultReq{Kind: chaos.CapNetworkPartition, Component: "api", Direction: "up"}, true, codes.InvalidArgument},
		"no size":         {&chaos.FaultReq{Kind: chaos.CapMemoryStress, Component: "api"}, true, codes.InvalidArgument},
		"load over 100":   {&chaos.FaultReq{Kind: chaos.CapCPUStress, Component: "api", Load: 101}, true, codes.InvalidArgument},
		"bad duration":    {&chaos.FaultReq{Kind: chaos.CapCPUStress, Component: "api", Duration: "later"}, true, codes.InvalidArgument},
		"no chaos mesh":   {&chaos.FaultReq{Kind: chaos.CapCPUStress, Component: "api"}, false, codes.FailedPrecondition},
		"unknown handles": {nil, true, codes.InvalidArgument},
	} {
		t.Run(name, func(t *testing.T) {
			tg, dyn := meshFaultTarget(t, true)
			tg.chaosMesh = c.mesh
			var err error
			if c.req == nil {
				_, err = tg.RevertFault(context.Background(), &chaos.FaultHandle{Id: "not-ours"})
			} else {
				_, err = tg.InjectFault(context.Background(), c.req)
			}
			if status.Code(err) != c.code {
				t.Errorf("err = %v, want %s", err, c.code)
			}
			if got := actions(dyn); len(got) != 0 {
				t.Errorf("a refused fault touched the cluster: %v", got)
			}
		})
	}
}
