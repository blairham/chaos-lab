// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// faultTarget is a Target on a cluster with Chaos Mesh, components api and
// redis, and a fake dynamic client that keeps what is created.
func faultTarget(t *testing.T) (*Target, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	redis := &chaos.ComponentRef{Selector: map[string]string{"svc": "redis"}, Container: "redis"}
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef(), "redis": redis}),
		apiPod("api-a"), pod("redis-1", "app", map[string]string{"svc": "redis"}, corev1.PodRunning, "redis"))
	kinds := map[schema.GroupVersionResource]string{}
	for kind, res := range chaosKinds {
		kinds[schema.GroupVersionResource{Group: "chaos-mesh.org", Version: "v1alpha1", Resource: res}] = kind + "List"
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds)
	tg.dyn, tg.chaosMesh = dyn, true
	tg.chaosPoll, tg.chaosTimeout = time.Millisecond, 100*time.Millisecond
	return tg, dyn
}

func created(t *testing.T, dyn *dynamicfake.FakeDynamicClient) *unstructured.Unstructured {
	t.Helper()
	for _, a := range dyn.Actions() {
		if c, ok := a.(k8stesting.CreateAction); ok {
			obj, ok := c.GetObject().(*unstructured.Unstructured)
			if !ok {
				t.Fatalf("created a %T", c.GetObject())
			}
			return obj
		}
	}
	t.Fatal("nothing was created")
	return nil
}

func TestInjectSelectsTheComponentsOwnPods(t *testing.T) {
	tg, dyn := faultTarget(t)
	h, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{
		Kind: "NetworkChaos", Component: "api", TargetComponent: "redis", Duration: "30s",
		SpecJson: `{"action":"partition","mode":"all","direction":"to"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	obj := created(t, dyn)
	if obj.GetNamespace() != "app" || h.GetNamespace() != "app" || h.GetKind() != "NetworkChaos" {
		t.Errorf("created in %q, handle %v", obj.GetNamespace(), h)
	}
	sel, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "selector", "labelSelectors")
	tsel, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "target", "selector", "labelSelectors")
	ns, _, _ := unstructured.NestedStringSlice(obj.Object, "spec", "selector", "namespaces")
	dur, _, _ := unstructured.NestedString(obj.Object, "spec", "duration")
	mode, _, _ := unstructured.NestedString(obj.Object, "spec", "target", "mode")
	if sel["app"] != "api" || tsel["svc"] != "redis" || len(ns) != 1 || ns[0] != "app" || dur != "30s" || mode != "all" {
		t.Errorf("spec = %v", obj.Object["spec"])
	}
}

func TestInjectNamesTheContainerForContainerFaults(t *testing.T) {
	tg, dyn := faultTarget(t)
	if _, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{
		Kind: "IOChaos", Component: "redis", SpecJson: `{"action":"fault","volumePath":"/data","errno":5}`,
	}); err != nil {
		t.Fatal(err)
	}
	names, _, _ := unstructured.NestedStringSlice(created(t, dyn).Object, "spec", "containerNames")
	if len(names) != 1 || names[0] != "redis" {
		t.Errorf("containerNames = %v, want [redis]", names)
	}
}

func TestInjectNeverReachesOutsideTheEnvironment(t *testing.T) {
	for name, spec := range map[string]string{
		"namespaces":        `{"action":"pod-kill","selector":{"namespaces":["kube-system"]}}`,
		"pods":              `{"action":"pod-kill","selector":{"pods":{"kube-system":["coredns"]}}}`,
		"target namespaces": `{"action":"partition","selector":{},"target":{"selector":{"namespaces":["other"]}}}`,
	} {
		tg, dyn := faultTarget(t)
		kind := "PodChaos"
		if strings.Contains(name, "target") {
			kind = "NetworkChaos"
		}
		_, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{Kind: kind, SpecJson: spec})
		if status.Code(err) != codes.InvalidArgument || len(dyn.Actions()) != 0 {
			t.Errorf("%s: err %v, actions %v; want InvalidArgument and nothing created", name, err, dyn.Actions())
		}
	}
}

func TestInjectPinsAnUnscopedSelectorToTheEnvironment(t *testing.T) {
	tg, dyn := faultTarget(t)
	if _, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{
		Kind: "StressChaos", SpecJson: `{"mode":"all","selector":{"labelSelectors":{"app":"api"}}}`,
	}); err != nil {
		t.Fatal(err)
	}
	ns, _, _ := unstructured.NestedStringSlice(created(t, dyn).Object, "spec", "selector", "namespaces")
	if len(ns) != 1 || ns[0] != "app" {
		t.Errorf("namespaces = %v, want [app]: an unscoped selector would match every namespace", ns)
	}
}

func TestInjectRefusals(t *testing.T) {
	tg, _ := faultTarget(t)
	if _, err := tg.InjectChaosMesh(
		context.Background(),
		&chaos.ChaosMeshReq{Kind: "KernelChaos"},
	); status.Code(
		err,
	) != codes.InvalidArgument {
		t.Errorf("unknown kind: %v", err)
	}
	if _, err := tg.InjectChaosMesh(
		context.Background(),
		&chaos.ChaosMeshReq{Kind: "PodChaos", Component: "nope"},
	); status.Code(
		err,
	) != codes.InvalidArgument {
		t.Errorf("unknown component: %v", err)
	}
	tg.chaosMesh = false
	if _, err := tg.InjectChaosMesh(
		context.Background(),
		&chaos.ChaosMeshReq{Kind: "PodChaos"},
	); status.Code(
		err,
	) != codes.FailedPrecondition {
		t.Errorf("no Chaos Mesh: %v", err)
	}
}

func TestDryRunRendersAndCreatesNothing(t *testing.T) {
	tg, dyn := faultTarget(t)
	h, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{
		Kind: "PodChaos", Component: "api", DryRun: true,
		SpecJson: `{"action":"pod-kill","mode":"one"}`,
	})
	if err != nil || !strings.Contains(h.GetRenderedYaml(), "kind: PodChaos") || len(dyn.Actions()) != 0 {
		t.Fatalf("dry run: %v, %q, actions %v", err, h.GetRenderedYaml(), dyn.Actions())
	}
}

// Wait must report injection only once Chaos Mesh says AllInjected.
func TestWaitReportsAllInjected(t *testing.T) {
	tg, dyn := faultTarget(t)
	ctx := context.Background()
	h, err := tg.InjectChaosMesh(
		ctx,
		&chaos.ChaosMeshReq{Kind: "StressChaos", Component: "api", SpecJson: `{"mode":"all"}`},
	)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := tg.WaitChaosInjected(ctx, h); err != nil || r.GetValue() {
		t.Fatalf("before AllInjected: %v, %v; want false", r.GetValue(), err)
	}
	gvr, _ := chaosGVR("StressChaos")
	obj, _ := dyn.Resource(gvr).Namespace("app").Get(ctx, h.GetName(), metav1.GetOptions{})
	_ = unstructured.SetNestedSlice(obj.Object, []any{
		map[string]any{"type": "Selected", "status": "True"},
		map[string]any{"type": "AllInjected", "status": "True"},
	}, "status", "conditions")
	if _, err := dyn.Resource(gvr).Namespace("app").Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if r, err := tg.WaitChaosInjected(ctx, h); err != nil || !r.GetValue() {
		t.Fatalf("after AllInjected: %v, %v; want true", r.GetValue(), err)
	}
}

// Revert returns only once the experiment is gone (recovered), and is
// idempotent.
func TestRevertDeletesAndWaitsForTheExperimentToGo(t *testing.T) {
	tg, dyn := faultTarget(t)
	ctx := context.Background()
	h, err := tg.InjectChaosMesh(
		ctx,
		&chaos.ChaosMeshReq{Kind: "NetworkChaos", Component: "api", SpecJson: `{"action":"delay"}`},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tg.RevertChaosMesh(ctx, h); err != nil {
		t.Fatal(err)
	}
	gvr, _ := chaosGVR("NetworkChaos")
	if _, err := dyn.Resource(gvr).Namespace("app").Get(ctx, h.GetName(), metav1.GetOptions{}); err == nil {
		t.Fatal("the experiment is still there after Revert")
	}
	if _, err := tg.RevertChaosMesh(ctx, h); err != nil {
		t.Fatalf("second revert: %v", err)
	}
	// A finalizer that never lets go: Revert times out instead of lying.
	h2, _ := tg.InjectChaosMesh(
		ctx,
		&chaos.ChaosMeshReq{Kind: "NetworkChaos", Component: "api", SpecJson: `{"action":"delay"}`},
	)
	dyn.PrependReactor(
		"delete",
		"networkchaos",
		func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, nil },
	)
	if _, err := tg.RevertChaosMesh(ctx, h2); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("stuck experiment: %v, want DeadlineExceeded", err)
	}
}

// Before Chaos Mesh 2.8.10 IOChaos never injects on arm64 (the daemon ships
// an x86-64 toda), so it is refused up front, naming the node, and nothing is
// created. Only a daemon on the pod's own node seen to be 2.8.10 or newer lets
// it through.
func TestIOChaosOnArm64DependsOnTheNodesDaemon(t *testing.T) {
	cases := []struct {
		name, arch, daemonNode, image string
		refused                       bool
	}{
		{"arm64 without a daemon", "arm64", "", "", true},
		{"arm64 with 2.8.9", "arm64", "node-1", "ghcr.io/chaos-mesh/chaos-daemon:v2.8.9", true},
		{"arm64 with 2.7.2", "arm64", "node-1", "ghcr.io/chaos-mesh/chaos-daemon:v2.7.2", true},
		{"arm64 with 2.8.10", "arm64", "node-1", "ghcr.io/chaos-mesh/chaos-daemon:v2.8.10", false},
		{"arm64 with 2.9.0 by digest", "arm64", "node-1", "localhost:5000/chaos-daemon:v2.9.0@sha256:abc", false},
		{"arm64 with a prerelease of 2.8.10", "arm64", "node-1", "ghcr.io/chaos-mesh/chaos-daemon:v2.8.10-rc.1", true},
		{"arm64 with latest", "arm64", "node-1", "ghcr.io/chaos-mesh/chaos-daemon:latest", true},
		{"arm64 with an untagged image on a registry port", "arm64", "node-1", "localhost:5000/chaos-daemon", true},
		{"arm64 with 2.8.10 on another node", "arm64", "node-2", "ghcr.io/chaos-mesh/chaos-daemon:v2.8.10", true},
		{"amd64 without a daemon", "amd64", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tg, dyn := faultTarget(t)
			cs, ok := tg.cs.(*fake.Clientset)
			if !ok {
				t.Fatalf("clientset is a %T", tg.cs)
			}
			ctx := context.Background()
			_, _ = cs.CoreV1().Nodes().Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{
				Name: "node-1", Labels: map[string]string{"kubernetes.io/arch": tc.arch},
			}}, metav1.CreateOptions{})
			p, _ := cs.CoreV1().Pods("app").Get(ctx, "redis-1", metav1.GetOptions{})
			p.Spec.NodeName = "node-1"
			_, _ = cs.CoreV1().Pods("app").Update(ctx, p, metav1.UpdateOptions{})
			if tc.image != "" {
				_, _ = cs.CoreV1().Pods("chaos-mesh").Create(ctx, &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name: "chaos-daemon-x", Namespace: "chaos-mesh",
						Labels: map[string]string{"app.kubernetes.io/component": "chaos-daemon"},
					},
					Spec: corev1.PodSpec{NodeName: tc.daemonNode, Containers: []corev1.Container{
						{Name: "sidecar", Image: "ghcr.io/chaos-mesh/chaos-daemon:v2.8.10"},
						{Name: "chaos-daemon", Image: tc.image},
					}},
				}, metav1.CreateOptions{})
			}
			_, err := tg.InjectChaosMesh(
				ctx,
				&chaos.ChaosMeshReq{
					Kind:      "IOChaos",
					Component: "redis",
					SpecJson:  `{"action":"fault","volumePath":"/data","errno":5}`,
				},
			)
			if tc.refused {
				if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "node-1") ||
					len(dyn.Actions()) != 0 {
					t.Errorf("err %v, actions %v; want FailedPrecondition naming the node, nothing created", err, dyn.Actions())
				}
			} else if err != nil || len(dyn.Actions()) == 0 {
				t.Errorf("err %v, actions %v; want the IOChaos created", err, dyn.Actions())
			}
		})
	}
}
