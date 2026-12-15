// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
)

// podChaosGVR is Chaos Mesh's PodChaos. chaos-lab never installs Chaos Mesh;
// whoever provides the environment does, and the Target uses it when present.
var podChaosGVR = schema.GroupVersionResource{Group: "chaos-mesh.org", Version: "v1alpha1", Resource: "podchaos"}

const (
	// killPoll is how often a container-kill reads the killed pods.
	killPoll = 250 * time.Millisecond
	// killTimeout bounds how long Chaos Mesh may take to kill every container.
	killTimeout = time.Minute
	// cleanupTimeout bounds deleting the PodChaos after the kill.
	cleanupTimeout = 10 * time.Second
	// managedByLabel marks the chaos objects chaos-lab creates.
	managedByLabel = "app.kubernetes.io/managed-by"
	managedBy      = "chaos-lab"
	componentLabel = "chaos-lab/component"
)

// controllerSelector finds Chaos Mesh's controller manager, as its Helm chart
// labels it whatever the release and namespace are called.
const controllerSelector = "app.kubernetes.io/name=chaos-mesh,app.kubernetes.io/component=controller-manager"

// hasChaosMesh reports whether the cluster serves Chaos Mesh's PodChaos and
// runs a controller to act on it. helm uninstall leaves the CRDs behind, and a
// PodChaos nobody acts on would hold HardKill until it times out.
func hasChaosMesh(ctx context.Context, cs kubernetes.Interface) bool {
	if !servesPodChaos(cs.Discovery()) {
		return false
	}
	deps, err := cs.AppsV1().Deployments("").List(ctx, metav1.ListOptions{LabelSelector: controllerSelector})
	if apierrors.IsForbidden(err) {
		// Not allowed to look: the CRDs are all there is to go on.
		return true
	}
	if err != nil {
		return false
	}
	for i := range deps.Items {
		if deps.Items[i].Status.AvailableReplicas > 0 {
			return true
		}
	}
	return false
}

// servesPodChaos reports whether the cluster serves Chaos Mesh's PodChaos.
func servesPodChaos(d discovery.DiscoveryInterface) bool {
	list, err := d.ServerResourcesForGroupVersion(podChaosGVR.GroupVersion().String())
	if err != nil {
		return false
	}
	for _, r := range list.APIResources {
		if r.Name == podChaosGVR.Resource {
			return true
		}
	}
	return false
}

// containerKill SIGKILLs the component's container in each of pods through a
// Chaos Mesh container-kill, and returns once every one has restarted (its
// restart count rose) or its pod is gone. The pods stay, so this works on bare
// pods: their restart policy brings the container back. The PodChaos is
// deleted afterwards, whatever happened.
func (t *Target) containerKill(ctx context.Context, comp string, pods []corev1.Pod, container, ns string) error {
	names := make([]any, 0, len(pods))
	before := make(map[string]int32, len(pods))
	for i := range pods {
		names = append(names, pods[i].Name)
		before[pods[i].Name] = restartCount(&pods[i], container)
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": podChaosGVR.GroupVersion().String(),
		"kind":       kindPodChaos,
		"metadata": map[string]any{
			"name":      "chaoslab-hardkill-" + strconv.FormatInt(time.Now().UnixNano(), 36),
			"namespace": ns,
			"labels":    map[string]any{managedByLabel: managedBy, componentLabel: comp},
		},
		"spec": map[string]any{
			"action":         "container-kill",
			"mode":           "all",
			"containerNames": []any{container},
			"selector":       map[string]any{"pods": map[string]any{ns: names}},
		},
	}}
	res := t.dyn.Resource(podChaosGVR).Namespace(ns)
	created, err := res.Create(ctx, obj, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create PodChaos in %s: %w", ns, err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		//nolint:errcheck // best effort: the kill is done either way
		_ = res.Delete(
			cctx,
			created.GetName(),
			metav1.DeleteOptions{},
		)
	}()

	pending := map[string]bool{}
	err = wait.PollUntilContextTimeout(ctx, t.killPoll, t.killTimeout, true, func(ctx context.Context) (bool, error) {
		clear(pending)
		for name, n := range before {
			p, gerr := t.cs.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
			switch {
			case apierrors.IsNotFound(gerr):
				// gone: killed and replaced, or deleted under us; either way
				// the container that was running is not running any more
			case gerr != nil:
				return false, gerr
			case restartCount(p, container) <= n:
				pending[name] = true
			}
		}
		return len(pending) == 0, nil
	})
	if err != nil {
		if wait.Interrupted(err) {
			return status.Errorf(codes.DeadlineExceeded,
				"Chaos Mesh did not kill container %q of %s within %s: still running in %v",
				container, comp, t.killTimeout, slices.Sorted(maps.Keys(pending)))
		}
		return err
	}
	return nil
}

// restartCount is the container's restart count, 0 before it has a status.
func restartCount(p *corev1.Pod, container string) int32 {
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name == container {
			return cs.RestartCount
		}
	}
	return 0
}
