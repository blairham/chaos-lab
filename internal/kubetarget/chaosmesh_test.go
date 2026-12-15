// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

func serveChaosMesh(cs *fake.Clientset) {
	d, ok := cs.Discovery().(*fakediscovery.FakeDiscovery)
	if !ok {
		panic("the fake clientset's discovery is not a FakeDiscovery")
	}
	d.Resources = []*metav1.APIResourceList{{
		GroupVersion: "chaos-mesh.org/v1alpha1",
		APIResources: []metav1.APIResource{{Name: "podchaos", Kind: "PodChaos", Namespaced: true}},
	}}
}

// chaosController is Chaos Mesh's controller manager as its chart labels it,
// with available of its replicas available.
func chaosController(available int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "chaos-mesh", Name: "chaos-controller-manager",
			Labels: map[string]string{
				"app.kubernetes.io/name": "chaos-mesh", "app.kubernetes.io/component": "controller-manager",
			},
		},
		Status: appsv1.DeploymentStatus{AvailableReplicas: available},
	}
}

func TestHasChaosMesh(t *testing.T) {
	other := chaosController(1)
	other.Labels["app.kubernetes.io/component"] = "chaos-dns-server"
	for _, tc := range []struct {
		name       string
		objs       []runtime.Object
		crds       bool
		forbidList bool
		want       bool
	}{
		{name: "nothing", want: false},
		{name: "controller without CRDs", objs: []runtime.Object{chaosController(1)}, want: false},
		// helm uninstall leaves the CRDs behind (#3).
		{name: "CRDs left by an uninstall", crds: true, want: false},
		{name: "controller not available", crds: true, objs: []runtime.Object{chaosController(0)}, want: false},
		{name: "another Chaos Mesh deployment", crds: true, objs: []runtime.Object{other}, want: false},
		{name: "CRDs and a running controller", crds: true, objs: []runtime.Object{chaosController(1)}, want: true},
		{name: "not allowed to list deployments", crds: true, forbidList: true, want: true},
	} {
		cs := fake.NewClientset(tc.objs...)
		if tc.crds {
			serveChaosMesh(cs)
		}
		if tc.forbidList {
			cs.PrependReactor("list", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "", nil)
			})
		}
		if got := hasChaosMesh(context.Background(), cs); got != tc.want {
			t.Errorf("%s: hasChaosMesh = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A cluster with Chaos Mesh's CRDs and no controller is a cluster without
// Chaos Mesh: HardKill must not create a PodChaos nobody will act on, and the
// Target must not advertise chaos-mesh.
func TestCRDsWithoutAControllerAreNotChaosMesh(t *testing.T) {
	tg, cs := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), apiPod("api-a"))
	serveChaosMesh(cs)
	tg.chaosMesh = hasChaosMesh(context.Background(), cs)
	ti, err := tg.Info(context.Background(), &chaos.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if contains(chaos.TargetCapabilityNames(ti), chaos.CapChaosMesh) {
		t.Error("advertises chaos-mesh with no controller running")
	}
	_, err = tg.HardKill(context.Background(), &chaos.Component{Component: "api"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("HardKill of a bare pod: err = %v, want FailedPrecondition, not a container-kill", err)
	}
}

func TestInfoAdvertisesChaosMeshOnlyWhenServed(t *testing.T) {
	for _, served := range []bool{false, true} {
		tg, _ := newFake(env(nil))
		tg.chaosMesh = served
		ti, err := tg.Info(context.Background(), &chaos.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		if got := contains(chaos.TargetCapabilityNames(ti), chaos.CapChaosMesh); got != served {
			t.Errorf("served=%v: advertises chaos-mesh = %v", served, got)
		}
	}
}

// chaosMeshTarget is a Target on a cluster serving Chaos Mesh. kill decides
// what Chaos Mesh does when a PodChaos is created: it gets the created object
// and the pod client, as the chaos-daemon would act on the node.
func chaosMeshTarget(
	t *testing.T, kill func(obj *unstructured.Unstructured, cs *fake.Clientset), objs ...runtime.Object,
) (*Target, *fake.Clientset, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	tg, cs := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), objs...)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{podChaosGVR: "PodChaosList"})
	dyn.PrependReactor("create", "podchaos", func(a k8stesting.Action) (bool, runtime.Object, error) {
		create, ok := a.(k8stesting.CreateAction)
		if !ok {
			return true, nil, fmt.Errorf("unexpected action %T", a)
		}
		obj, ok := create.GetObject().(*unstructured.Unstructured)
		if !ok {
			return true, nil, fmt.Errorf("unexpected object %T", create.GetObject())
		}
		kill(obj, cs)
		return false, nil, nil
	})
	tg.dyn, tg.chaosMesh = dyn, true
	tg.killPoll, tg.killTimeout = time.Millisecond, 200*time.Millisecond
	return tg, cs, dyn
}

// restart bumps a pod's container restart count, as a killed container that
// came back under its restart policy shows.
func restart(cs *fake.Clientset, name string) {
	ctx := context.Background()
	p, _ := cs.CoreV1().Pods("app").Get(ctx, name, metav1.GetOptions{})
	n := restartCount(p, "api")
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "api", RestartCount: n + 1, Ready: true}}
	_, _ = cs.CoreV1().Pods("app").UpdateStatus(ctx, p, metav1.UpdateOptions{})
}

func verbs(dyn *dynamicfake.FakeDynamicClient) []string {
	actions := dyn.Actions()
	out := make([]string, 0, len(actions))
	for _, a := range actions {
		out = append(out, a.GetVerb())
	}
	return out
}

// With Chaos Mesh, a hard kill is a container-kill of exactly the component's
// pods: they stay (bare pods survive it), nothing is deleted, and HardKill
// returns only once each container has restarted.
func TestHardKillKillsContainersThroughChaosMesh(t *testing.T) {
	var spec map[string]any
	tg, cs, dyn := chaosMeshTarget(t, func(obj *unstructured.Unstructured, cs *fake.Clientset) {
		spec, _, _ = unstructured.NestedMap(obj.Object, "spec")
		restart(cs, "api-a")
		restart(cs, "api-b")
	}, apiPod("api-a"), apiPod("api-b"),
		pod("db-0", "app", map[string]string{"app": "db"}, corev1.PodRunning, "db"))

	if _, err := tg.HardKill(context.Background(), &chaos.Component{Component: "api"}); err != nil {
		t.Fatal(err)
	}
	if spec["action"] != "container-kill" || spec["mode"] != "all" {
		t.Errorf("spec = %v, want a container-kill of all selected pods", spec)
	}
	if names, _, _ := unstructured.NestedStringSlice(spec, "containerNames"); !slices.Equal(names, []string{"api"}) {
		t.Errorf("containerNames = %v, want [api]", names)
	}
	if pods, _, _ := unstructured.NestedStringSlice(
		spec,
		"selector",
		"pods",
		"app",
	); !slices.Equal(
		pods,
		[]string{"api-a", "api-b"},
	) {
		t.Errorf("selected pods = %v, want exactly api-a and api-b", pods)
	}
	if d := deletes(cs); len(d) != 0 {
		t.Errorf("deleted pods %v; a container-kill deletes none", d)
	}
	if v := verbs(dyn); !slices.Equal(v, []string{"create", "delete"}) {
		t.Errorf("PodChaos verbs = %v, want create then delete (cleanup)", v)
	}
}

// Applying a PodChaos is asynchronous: HardKill must not return until every
// container has actually restarted.
func TestHardKillWaitsForEveryContainerToRestart(t *testing.T) {
	tg, cs, dyn := chaosMeshTarget(t, func(_ *unstructured.Unstructured, cs *fake.Clientset) {
		restart(cs, "api-a") // api-b is never killed
	}, apiPod("api-a"), apiPod("api-b"))

	_, err := tg.HardKill(context.Background(), &chaos.Component{Component: "api"})
	if status.Code(err) != codes.DeadlineExceeded || !strings.Contains(err.Error(), "[api-b]") {
		t.Fatalf("err = %v, want DeadlineExceeded naming only api-b", err)
	}
	if v := verbs(dyn); !slices.Equal(v, []string{"create", "delete"}) {
		t.Errorf("PodChaos verbs = %v; the PodChaos must be deleted after a timeout too", v)
	}
	_ = cs
}

// A pod that disappears during the kill (its controller replaced it) counts
// as killed: the container that was running is gone.
func TestHardKillCountsAVanishedPodAsKilled(t *testing.T) {
	tg, _, _ := chaosMeshTarget(t, func(_ *unstructured.Unstructured, cs *fake.Clientset) {
		restart(cs, "api-a")
		_ = cs.CoreV1().Pods("app").Delete(context.Background(), "api-b", metav1.DeleteOptions{})
	}, apiPod("api-a"), apiPod("api-b"))
	if _, err := tg.HardKill(context.Background(), &chaos.Component{Component: "api"}); err != nil {
		t.Fatal(err)
	}
}
