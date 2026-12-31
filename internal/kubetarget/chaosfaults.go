// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilversion "k8s.io/apimachinery/pkg/util/version"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/yaml"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// The Chaos Mesh kinds chaos-lab treats specially.
const (
	kindPodChaos     = "PodChaos"
	kindIOChaos      = "IOChaos"
	kindNetworkChaos = "NetworkChaos"
	kindStressChaos  = "StressChaos"
)

// chaosKinds are the Chaos Mesh experiments InjectChaosMesh applies, by kind,
// with their resource names.
var chaosKinds = map[string]string{
	kindPodChaos:     "podchaos",
	kindNetworkChaos: "networkchaos",
	kindStressChaos:  "stresschaos",
	kindIOChaos:      "iochaos",
	"DNSChaos":       "dnschaos",
	"HTTPChaos":      "httpchaos",
	"TimeChaos":      "timechaos",
}

const (
	// chaosPoll is how often Wait and Revert read an experiment.
	chaosPoll = 250 * time.Millisecond
	// chaosTimeout bounds waiting for an experiment to inject or recover.
	chaosTimeout = 2 * time.Minute
)

func chaosGVR(kind string) (schema.GroupVersionResource, error) {
	res, ok := chaosKinds[kind]
	if !ok {
		return schema.GroupVersionResource{}, status.Errorf(codes.InvalidArgument,
			"unsupported Chaos Mesh kind %q (supported: %s)", kind, strings.Join(slices.Sorted(maps.Keys(chaosKinds)), ", "))
	}
	return schema.GroupVersionResource{Group: podChaosGVR.Group, Version: podChaosGVR.Version, Resource: res}, nil
}

// InjectChaosMesh applies a Chaos Mesh experiment. With req.Component (and
// req.TargetComponent) the Target writes the selectors from the environment's
// descriptor, so a fault selects exactly the pods every other primitive does.
// Whatever the selectors, they are pinned to the environment's namespaces: a
// fault never reaches outside the environment.
func (t *Target) InjectChaosMesh(ctx context.Context, req *chaos.ChaosMeshReq) (*chaos.ChaosMeshHandle, error) {
	if !t.chaosMesh {
		return nil, status.Error(codes.FailedPrecondition, "the cluster has no Chaos Mesh")
	}
	gvr, err := chaosGVR(req.GetKind())
	if err != nil {
		return nil, err
	}
	spec := map[string]any{}
	if js := strings.TrimSpace(req.GetSpecJson()); js != "" {
		if jerr := json.Unmarshal([]byte(js), &spec); jerr != nil {
			return nil, status.Errorf(codes.InvalidArgument, "spec_json: %v", jerr)
		}
	}
	ns := t.env.GetNamespace()
	if comp := req.GetComponent(); comp != "" {
		if ns, err = t.selectComponent(ctx, req.GetKind(), comp, spec); err != nil {
			return nil, err
		}
	}
	if tc := req.GetTargetComponent(); tc != "" {
		if serr := t.selectTarget(ctx, tc, spec); serr != nil {
			return nil, serr
		}
	}
	if ns == "" {
		return nil, status.Error(codes.FailedPrecondition, "the environment names no namespace for the experiment")
	}
	pinned, err := t.pinNamespaces(ctx, spec, ns)
	if err != nil {
		return nil, err
	}
	if req.GetComponent() == "" {
		// The experiment lives with its victims, as it does when the Target
		// writes the selector from a component.
		ns = pinned
	}
	if d := req.GetDuration(); d != "" {
		spec["duration"] = d
	}
	return t.createChaos(ctx, gvr, req, ns, spec)
}

// createChaos creates the experiment, or with req.DryRun only renders it.
func (t *Target) createChaos(
	ctx context.Context, gvr schema.GroupVersionResource, req *chaos.ChaosMeshReq, ns string, spec map[string]any,
) (*chaos.ChaosMeshHandle, error) {
	name := req.GetName()
	if name == "" {
		name = "chaoslab-" + strings.ToLower(req.GetKind()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": gvr.GroupVersion().String(),
		"kind":       req.GetKind(),
		"metadata": map[string]any{
			"name": name, "namespace": ns,
			"labels": map[string]any{managedByLabel: managedBy},
		},
		"spec": spec,
	}}
	h := &chaos.ChaosMeshHandle{Name: name, Namespace: ns, Kind: req.GetKind()}
	if req.GetDryRun() {
		b, merr := yaml.Marshal(obj.Object)
		if merr != nil {
			return nil, merr
		}
		h.RenderedYaml = string(b)
		return h, nil
	}
	if _, err := t.dyn.Resource(gvr).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
		return nil, fmt.Errorf("create %s %s/%s: %w", req.GetKind(), ns, name, err)
	}
	return h, nil
}

// selectComponent points spec's selector at comp's pods (and, for a fault on
// one container, at its container) and returns comp's namespace.
func (t *Target) selectComponent(ctx context.Context, kind, comp string, spec map[string]any) (string, error) {
	sel, ns, container, err := t.componentSelector(ctx, comp)
	if err != nil {
		return "", err
	}
	if kind == kindIOChaos {
		if ierr := t.ioChaosRuns(ctx, comp); ierr != nil {
			return "", ierr
		}
	}
	spec["selector"] = sel
	if _, has := spec["containerNames"]; !has && needsContainer(kind, spec) {
		spec["containerNames"] = []any{container}
	}
	return ns, nil
}

// selectTarget points spec's target (the other end of a NetworkChaos) at
// comp's pods, all of them unless the spec chose a mode.
func (t *Target) selectTarget(ctx context.Context, comp string, spec map[string]any) error {
	sel, _, _, err := t.componentSelector(ctx, comp)
	if err != nil {
		return err
	}
	target, ok := spec["target"].(map[string]any)
	if !ok || target == nil {
		target = map[string]any{}
	}
	target["selector"] = sel
	if _, has := target["mode"]; !has {
		target["mode"] = "all"
	}
	spec["target"] = target
	return nil
}

// componentSelector is a Chaos Mesh selector for a component's pods: its
// descriptor labels in its namespace, and the container faults act on.
func (t *Target) componentSelector(ctx context.Context, comp string) (map[string]any, string, string, error) {
	pods, ref, ns, err := t.pods(ctx, comp)
	if err != nil {
		return nil, "", "", err
	}
	labels := map[string]any{}
	for k, v := range ref.GetSelector() {
		labels[k] = v
	}
	container := ref.GetContainer()
	if container == "" && len(pods) > 0 {
		if container, err = chooseContainer(&pods[0], comp, ref); err != nil {
			return nil, "", "", err
		}
	}
	if container == "" {
		container = comp
	}
	return map[string]any{"namespaces": []any{ns}, "labelSelectors": labels}, ns, container, nil
}

// ioChaosArm64Since is the first Chaos Mesh whose arm64 chaos-daemon ships an
// arm64 toda. Every earlier arm64 image ships an x86-64 one that cannot start.
var ioChaosArm64Since = utilversion.MustParseSemantic("2.8.10")

// ioChaosRuns refuses IOChaos on an arm64 node unless that node's
// chaos-daemon is known to be 2.8.10 or newer. Chaos Mesh injects IOChaos with
// toda, and before 2.8.10 the arm64 daemon's toda is x86-64: the experiment
// would never inject, and its finalizer would hold it forever. A
// precondition, so the scenario skips with the reason instead of timing out.
// A daemon whose version cannot be read is refused too: the cost of guessing
// wrong is a stuck object, so only a version seen to be good gets through.
func (t *Target) ioChaosRuns(ctx context.Context, comp string) error {
	pods, _, _, err := t.pods(ctx, comp)
	if err != nil {
		return err
	}
	var daemons []corev1.Pod
	for i := range pods {
		name := pods[i].Spec.NodeName
		if name == "" {
			continue
		}
		node, nerr := t.cs.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if nerr != nil {
			return fmt.Errorf("node of %s: %w", pods[i].Name, nerr)
		}
		if node.Labels["kubernetes.io/arch"] != "arm64" {
			continue
		}
		if daemons == nil {
			list, lerr := t.cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{
				LabelSelector: "app.kubernetes.io/component=chaos-daemon",
			})
			if lerr != nil {
				return fmt.Errorf("chaos-daemon pods: %w", lerr)
			}
			daemons = append([]corev1.Pod{}, list.Items...)
		}
		image, v := daemonVersion(daemons, name)
		if v == nil || v.LessThan(ioChaosArm64Since) {
			return status.Errorf(codes.FailedPrecondition,
				"IOChaos cannot run on %s's arm64 node %s: its chaos-daemon (%s) is not known to be %s or newer, "+
					"and arm64 chaos-daemon images before that ship an x86-64 toda",
				comp, name, image, ioChaosArm64Since)
		}
	}
	return nil
}

// daemonVersion is the image and version of the chaos-daemon container on
// node, read from the image tag; the version is nil when there is no daemon
// there or its tag is not a version.
func daemonVersion(daemons []corev1.Pod, node string) (string, *utilversion.Version) {
	for i := range daemons {
		if daemons[i].Spec.NodeName != node {
			continue
		}
		for _, c := range daemons[i].Spec.Containers {
			if c.Name != "chaos-daemon" {
				continue
			}
			ref, _, _ := strings.Cut(c.Image, "@")
			tag := ""
			if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
				tag = ref[colon+1:]
			}
			v, err := utilversion.ParseSemantic(strings.TrimPrefix(tag, "v"))
			if err != nil {
				return c.Image, nil
			}
			return c.Image, v
		}
	}
	return "no chaos-daemon found", nil
}

// needsContainer: the faults that act on one container rather than a pod.
func needsContainer(kind string, spec map[string]any) bool {
	return kind == kindIOChaos || (kind == kindPodChaos && spec["action"] == "container-kill")
}

// envNamespaces are the namespaces the environment's components live in.
func (t *Target) envNamespaces() map[string]bool {
	out := map[string]bool{}
	if ns := t.env.GetNamespace(); ns != "" {
		out[ns] = true
	}
	for _, ref := range t.env.GetComponents() {
		if ns := ref.GetNamespace(); ns != "" {
			out[ns] = true
		}
	}
	return out
}

// pinNamespaces keeps every selector in spec inside the environment: one with
// no namespaces gets the namespace its pods or labels belong in (see
// selectorNamespace), else the experiment's own, and one naming a namespace
// outside the environment is refused. It returns the namespace the top-level
// selector was pinned to, or ns when the selector named its own.
func (t *Target) pinNamespaces(ctx context.Context, spec map[string]any, ns string) (string, error) {
	allowed := t.envNamespaces()
	check := func(where string, sel map[string]any) (string, error) {
		if err := t.resolveUnkeyedPods(ctx, where, sel, allowed); err != nil {
			return "", err
		}
		if list, ok := sel["namespaces"].([]any); ok && len(list) > 0 {
			return ns, pinSelector(where, sel, ns, allowed)
		}
		pinned := t.selectorNamespace(sel, ns)
		return pinned, pinSelector(where, sel, pinned, allowed)
	}
	sel, ok := spec["selector"].(map[string]any)
	if !ok || sel == nil {
		sel = map[string]any{}
		spec["selector"] = sel
	}
	top, err := check("selector", sel)
	if err != nil {
		return "", err
	}
	if target, ok := spec["target"].(map[string]any); ok {
		tsel, tok := target["selector"].(map[string]any)
		if !tok || tsel == nil {
			tsel = map[string]any{}
			target["selector"] = tsel
		}
		if _, err := check("target.selector", tsel); err != nil {
			return "", err
		}
	}
	return top, nil
}

// selectorNamespace is the namespace a selector that names none belongs in:
// that of its pods when they are keyed by one namespace, else that of the one
// component whose descriptor labels its labelSelectors contain, else def. A
// caller on the raw spec_json path cannot name the namespace a component runs
// in, and pinned to the experiment's namespace its selector matches nothing.
func (t *Target) selectorNamespace(sel map[string]any, def string) string {
	if pods, ok := sel["pods"].(map[string]any); ok && len(pods) == 1 {
		for pns := range pods {
			return pns
		}
	}
	lbls, ok := sel["labelSelectors"].(map[string]any)
	if !ok || len(lbls) == 0 {
		return def
	}
	var match string
	n := 0
	for name, ref := range t.env.GetComponents() {
		want := ref.GetSelector()
		if len(want) == 0 {
			continue
		}
		all := true
		for k, v := range want {
			if got, ok := lbls[k].(string); !ok || got != v {
				all = false
				break
			}
		}
		if all {
			match, n = name, n+1
		}
	}
	if n != 1 {
		return def
	}
	if _, ns, err := t.component(match); err == nil {
		return ns
	}
	return def
}

// resolveUnkeyedPods replaces a pods entry keyed by "" (a caller that knows a
// pod's name but not its namespace) with the one environment namespace that
// holds every pod it names, and refuses when none or several do.
func (t *Target) resolveUnkeyedPods(
	ctx context.Context,
	where string,
	sel map[string]any,
	allowed map[string]bool,
) error {
	pods, ok := sel["pods"].(map[string]any)
	if !ok {
		return nil
	}
	raw, ok := pods[""]
	if !ok {
		return nil
	}
	list, names, err := unkeyedPodNames(where, raw)
	if err != nil {
		return err
	}
	var found []string
	for _, ns := range slices.Sorted(maps.Keys(allowed)) {
		holds, herr := t.holdsPods(ctx, ns, names)
		if herr != nil {
			return herr
		}
		if holds {
			found = append(found, ns)
		}
	}
	if len(found) != 1 {
		return status.Errorf(
			codes.InvalidArgument,
			"%s.pods names %v with no namespace, and %d of the environment's namespaces (%s) hold them all; key them by namespace",
			where,
			names,
			len(found),
			strings.Join(slices.Sorted(maps.Keys(allowed)), ", "),
		)
	}
	delete(pods, "")
	if prev, ok := pods[found[0]].([]any); ok {
		list = append(prev, list...)
	}
	pods[found[0]] = list
	return nil
}

// unkeyedPodNames reads the pod names of a pods entry keyed by "".
func unkeyedPodNames(where string, raw any) ([]any, []string, error) {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return nil, nil, status.Errorf(codes.InvalidArgument, "%s.pods[\"\"] names no pods", where)
	}
	names := make([]string, 0, len(list))
	for _, v := range list {
		s, ok := v.(string)
		if !ok || s == "" {
			return nil, nil, status.Errorf(codes.InvalidArgument, "%s.pods[\"\"] holds %v, not a pod name", where, v)
		}
		names = append(names, s)
	}
	return list, names, nil
}

// holdsPods reports whether namespace ns holds every named pod.
func (t *Target) holdsPods(ctx context.Context, ns string, names []string) (bool, error) {
	for _, name := range names {
		if _, err := t.cs.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{}); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, fmt.Errorf("look up pod %s/%s: %w", ns, name, err)
		}
	}
	return true, nil
}

// pinSelector gives sel ns when it names no namespaces, and refuses one that
// names a namespace outside allowed, by its namespaces or by its pods.
func pinSelector(where string, sel map[string]any, ns string, allowed map[string]bool) error {
	if pods, ok := sel["pods"].(map[string]any); ok {
		for pns := range pods {
			if !allowed[pns] {
				return status.Errorf(codes.InvalidArgument, "%s.pods names namespace %q, outside the environment", where, pns)
			}
		}
	}
	list, ok := sel["namespaces"].([]any)
	if !ok || len(list) == 0 {
		sel["namespaces"] = []any{ns}
		return nil
	}
	for _, v := range list {
		if s, ok := v.(string); !ok || !allowed[s] {
			return status.Errorf(codes.InvalidArgument, "%s.namespaces names %v, outside the environment", where, v)
		}
	}
	return nil
}

// WaitChaosInjected reports whether the experiment reached AllInjected within
// the timeout. A dry-run handle has nothing to wait for.
func (t *Target) WaitChaosInjected(ctx context.Context, h *chaos.ChaosMeshHandle) (*chaos.BoolReply, error) {
	if h.GetRenderedYaml() != "" {
		return &chaos.BoolReply{Value: true}, nil
	}
	gvr, err := chaosGVR(h.GetKind())
	if err != nil {
		return nil, err
	}
	res := t.dyn.Resource(gvr).Namespace(h.GetNamespace())
	err = wait.PollUntilContextTimeout(ctx, t.chaosPoll, t.chaosTimeout, true, func(ctx context.Context) (bool, error) {
		obj, gerr := res.Get(ctx, h.GetName(), metav1.GetOptions{})
		if gerr != nil {
			return false, gerr
		}
		return condition(obj, "AllInjected"), nil
	})
	if wait.Interrupted(err) {
		return &chaos.BoolReply{Value: false}, nil
	}
	if err != nil {
		return nil, err
	}
	return &chaos.BoolReply{Value: true}, nil
}

// RevertChaosMesh deletes the experiment and returns once it is gone: Chaos
// Mesh recovers the fault before its finalizer lets the object go.
func (t *Target) RevertChaosMesh(ctx context.Context, h *chaos.ChaosMeshHandle) (*chaos.Empty, error) {
	if h.GetRenderedYaml() != "" {
		return &chaos.Empty{}, nil
	}
	gvr, err := chaosGVR(h.GetKind())
	if err != nil {
		return nil, err
	}
	res := t.dyn.Resource(gvr).Namespace(h.GetNamespace())
	if derr := res.Delete(ctx, h.GetName(), metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
		return nil, fmt.Errorf("delete %s %s/%s: %w", h.GetKind(), h.GetNamespace(), h.GetName(), derr)
	}
	var last *unstructured.Unstructured
	err = wait.PollUntilContextTimeout(ctx, t.chaosPoll, t.chaosTimeout, true, func(ctx context.Context) (bool, error) {
		obj, gerr := res.Get(ctx, h.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(gerr) {
			return true, nil
		}
		if gerr == nil {
			last = obj
		}
		return false, gerr
	})
	if wait.Interrupted(err) {
		return nil, status.Errorf(
			codes.DeadlineExceeded,
			"%s %s was not recovered within %s, so its fault may still be in place: %s",
			h.GetKind(),
			h.GetName(),
			t.chaosTimeout,
			t.whyStuck(ctx, last),
		)
	}
	return &chaos.Empty{}, err
}

// condition reports whether a Chaos Mesh object's status condition is True.
func condition(obj *unstructured.Unstructured, typ string) bool {
	conds, found, err := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if err != nil || !found {
		return false
	}
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if ok && m["type"] == typ && m["status"] == "True" {
			return true
		}
	}
	return false
}
