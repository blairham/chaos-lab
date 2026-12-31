// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// crossTarget is a Target whose environment spans two namespaces: api in the
// default namespace "app", and queue in "data". Both namespaces run a pod
// named "dup-0", so a lookup by that name alone is ambiguous.
func crossTarget(t *testing.T) (*Target, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	queue := &chaos.ComponentRef{Selector: map[string]string{"svc": "queue"}, Namespace: "data", Container: "queue"}
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef(), "queue": queue}),
		apiPod("api-a"),
		pod("queue-0", "data", map[string]string{"svc": "queue"}, corev1.PodRunning, "queue"),
		pod("queue-1", "data", map[string]string{"svc": "queue"}, corev1.PodRunning, "queue"),
		pod("dup-0", "app", nil, corev1.PodRunning, "x"),
		pod("dup-0", "data", nil, corev1.PodRunning, "x"))
	kinds := map[schema.GroupVersionResource]string{}
	for kind, res := range chaosKinds {
		kinds[schema.GroupVersionResource{Group: "chaos-mesh.org", Version: "v1alpha1", Resource: res}] = kind + "List"
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds)
	tg.dyn, tg.chaosMesh = dyn, true
	tg.chaosPoll, tg.chaosTimeout = time.Millisecond, 100*time.Millisecond
	return tg, dyn
}

func strs(t *testing.T, obj map[string]any, path ...string) []string {
	t.Helper()
	v, _, err := unstructured.NestedStringSlice(obj, path...)
	if err != nil {
		t.Fatalf("%v: %v", path, err)
	}
	return v
}

// A partition written as raw spec_json, from one component to a component in
// another namespace, must select the other side in ITS namespace: pinned to the
// experiment's namespace, Chaos Mesh finds no pod and the fault does nothing.
func TestARawPartitionTargetsTheOtherComponentInItsNamespace(t *testing.T) {
	tg, dyn := crossTarget(t)
	_, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{
		Kind: "NetworkChaos",
		SpecJson: `{"action":"partition","mode":"all","direction":"both",` +
			`"selector":{"labelSelectors":{"app":"api"}},` +
			`"target":{"mode":"all","selector":{"labelSelectors":{"svc":"queue"}}}}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	obj := created(t, dyn).Object
	if got := strs(t, obj, "spec", "target", "selector", "namespaces"); len(got) != 1 || got[0] != "data" {
		t.Errorf("target.selector.namespaces = %v, want [data] (queue's namespace)", got)
	}
	if got := strs(t, obj, "spec", "selector", "namespaces"); len(got) != 1 || got[0] != "app" {
		t.Errorf("selector.namespaces = %v, want [app] (api's namespace)", got)
	}
}

// The raw path places the experiment with its victims, as the component path
// does, and pins the victim selector to their namespace.
func TestARawSelectorOnAnotherNamespacesComponentLandsThere(t *testing.T) {
	tg, dyn := crossTarget(t)
	h, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{
		Kind:     "PodChaos",
		SpecJson: `{"action":"pod-kill","mode":"one","selector":{"labelSelectors":{"svc":"queue","extra":"x"}}}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	obj := created(t, dyn)
	if obj.GetNamespace() != "data" || h.GetNamespace() != "data" {
		t.Errorf("experiment in %q (handle %q), want data", obj.GetNamespace(), h.GetNamespace())
	}
	if got := strs(t, obj.Object, "spec", "selector", "namespaces"); len(got) != 1 || got[0] != "data" {
		t.Errorf("selector.namespaces = %v, want [data]", got)
	}
}

// A pod named without its namespace (pods keyed by "") is found among the
// environment's namespaces, and the selector is keyed and pinned to it.
func TestAnUnkeyedPodIsResolvedToItsNamespace(t *testing.T) {
	tg, dyn := crossTarget(t)
	h, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{
		Kind: "NetworkChaos",
		SpecJson: `{"action":"partition","mode":"all","direction":"both",` +
			`"selector":{"pods":{"":["queue-1"]}},` +
			`"target":{"mode":"all","selector":{"labelSelectors":{"app":"api"}}}}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	obj := created(t, dyn)
	if h.GetNamespace() != "data" {
		t.Errorf("experiment in %q, want data", h.GetNamespace())
	}
	if got := strs(t, obj.Object, "spec", "selector", "pods", "data"); len(got) != 1 || got[0] != "queue-1" {
		t.Errorf("selector.pods = %v, want {data: [queue-1]}", obj.Object["spec"])
	}
	if _, has, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "selector", "pods", ""); has {
		t.Error(`selector.pods still has the "" key`)
	}
	if got := strs(t, obj.Object, "spec", "selector", "namespaces"); len(got) != 1 || got[0] != "data" {
		t.Errorf("selector.namespaces = %v, want [data]", got)
	}
	if got := strs(t, obj.Object, "spec", "target", "selector", "namespaces"); len(got) != 1 || got[0] != "app" {
		t.Errorf("target.selector.namespaces = %v, want [app]", got)
	}
}

// An unkeyed pod that no namespace holds, or that two do, is refused: guessing
// would aim the fault at the wrong pod or at none.
func TestAnUnkeyedPodThatIsMissingOrAmbiguousIsRefused(t *testing.T) {
	for name, pods := range map[string]string{"missing": `"gone-0"`, "ambiguous": `"dup-0"`} {
		tg, dyn := crossTarget(t)
		_, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{
			Kind: "PodChaos", SpecJson: `{"action":"pod-kill","mode":"one","selector":{"pods":{"":[` + pods + `]}}}`,
		})
		if code(err) != codes.InvalidArgument || len(dyn.Actions()) != 0 {
			t.Errorf("%s: err %v, actions %v; want InvalidArgument and nothing created", name, err, dyn.Actions())
		}
	}
}

// labelSelectors that match no component, or several, keep the default
// namespace rather than guess.
func TestLabelsMatchingNoOneComponentKeepTheDefault(t *testing.T) {
	for name, lbls := range map[string]string{
		"none":    `{"tier":"web"}`,
		"several": `{"app":"api","svc":"queue"}`,
	} {
		tg, dyn := crossTarget(t)
		if _, err := tg.InjectChaosMesh(context.Background(), &chaos.ChaosMeshReq{
			Kind: "StressChaos", SpecJson: `{"mode":"all","selector":{"labelSelectors":` + lbls + `}}`,
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		obj := created(t, dyn)
		if got := strs(
			t,
			obj.Object,
			"spec",
			"selector",
			"namespaces",
		); obj.GetNamespace() != "app" || len(got) != 1 ||
			got[0] != "app" {
			t.Errorf("%s: experiment in %q, namespaces %v; want app and [app]", name, obj.GetNamespace(), got)
		}
	}
}
