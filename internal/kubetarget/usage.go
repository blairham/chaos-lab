// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// The kubelet's resource metrics: what `kubectl top` and the scheduler see.
const (
	cpuSeries    = "container_cpu_usage_seconds_total"
	memorySeries = "container_memory_working_set_bytes"
)

// nodeMetricsFunc reads one node's kubelet /metrics/resource.
type nodeMetricsFunc func(ctx context.Context, node string) ([]byte, error)

// kubeletResourceMetrics reads a node's kubelet resource metrics through the
// API server's node proxy (RBAC: get on nodes/proxy), so it needs nothing
// installed and no route to the node.
func kubeletResourceMetrics(cs kubernetes.Interface) nodeMetricsFunc {
	return func(ctx context.Context, node string) ([]byte, error) {
		return cs.CoreV1().RESTClient().Get().
			AbsPath("/api/v1/nodes", node, "proxy", "metrics", "resource").DoRaw(ctx)
	}
}

// usageFunc reads the newest usage of pods' containers; pods are Running and
// in one namespace.
type usageFunc func(ctx context.Context, pods []corev1.Pod) ([]*chaos.ContainerUsage, error)

// usageSource picks where ContainerUsage reads from: the environment's
// Prometheus, else the kubelets when the environment opted in. It is nil, with
// the reason, when there is no source that works, and then container-usage is
// not advertised. "Works" is checked on the environment's own containers where
// it has any running: a Prometheus that scrapes other nodes, or names
// containers in a way this cluster's names cannot match (a vcluster's, seen
// from its host), answers queries and finds nothing.
func (t *Target) usageSource(ctx context.Context) (usageFunc, error) {
	running := t.runningPods(ctx)
	if ep := t.env.GetEndpoints()[chaos.EndpointPrometheus]; ep != "" {
		return t.prometheusSource(ctx, ep, running)
	}
	if !t.env.GetKubeletUsage() {
		return nil, errors.New("the environment names no prometheus endpoint")
	}
	return t.kubeletSource(ctx, running)
}

func (t *Target) prometheusSource(ctx context.Context, ep string, running []corev1.Pod) (usageFunc, error) {
	prom, err := parsePrometheus(ep)
	if err != nil {
		return nil, err
	}
	t.prom = prom
	// Any container's CPU says whether cAdvisor is scraped, and how its
	// series name their containers. A Prometheus that has only just become
	// ready has not scraped yet, so this is asked within the same bound as
	// the check below.
	var series []promSeries
	var last error
	probe := func(ctx context.Context) (bool, error) {
		got, err := t.promQuery(ctx, "topk(1, "+cpuSeries+"{container!=\"\"})[30s:5s]")
		if cutShort(ctx) {
			return false, nil // keep the last answer
		}
		series, last = got, err
		return err == nil && len(got) > 0, nil
	}
	if err := wait.PollUntilContextTimeout(ctx, t.usagePoll, t.usageCheck, true, probe); err != nil {
		if last != nil {
			return nil, fmt.Errorf("prometheus, asked for any container's CPU: %w", last)
		}
		return nil, fmt.Errorf("prometheus has no %s after %s: it does not scrape the kubelets' cAdvisor metrics",
			cpuSeries, t.usageCheck)
	}
	t.promMatch = matchOf(series[0].Metric)
	if len(running) == 0 {
		return t.prometheusUsage, nil
	}
	// Scraped and matched: at least one of the environment's containers is
	// found, within a few scrapes of a container that just started.
	byNS := map[string][]corev1.Pod{}
	for _, p := range running {
		byNS[p.Namespace] = append(byNS[p.Namespace], p)
	}
	last = nil
	check := func(ctx context.Context) (bool, error) {
		for _, pods := range byNS {
			got, err := t.prometheusUsage(ctx, pods)
			if cutShort(ctx) {
				return false, nil // keep the last answer
			}
			if err != nil {
				last = err
				continue
			}
			if len(got) > 0 {
				return true, nil
			}
		}
		return false, nil
	}
	if err := wait.PollUntilContextTimeout(ctx, t.usagePoll, t.usageCheck, true, check); err != nil {
		if last != nil {
			return nil, fmt.Errorf("prometheus, asked for the environment's containers: %w", last)
		}
		return nil, fmt.Errorf("prometheus has no samples of the environment's %d running pods after %s, matched by %s: "+
			"is it the Prometheus that scrapes these nodes?", len(running), t.usageCheck, t.promMatch)
	}
	return t.prometheusUsage, nil
}

// cutShort is whether the poll's bound ended ctx, so a query that failed
// with it says nothing about Prometheus.
func cutShort(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// kubeletSource reads a node's kubelet once, where the environment runs, so a
// kubelet that cannot be read (a vcluster's stand-in refuses) is found here
// rather than mid-scenario. With nothing running yet, it asks the API server
// whether the read is allowed.
func (t *Target) kubeletSource(ctx context.Context, running []corev1.Pod) (usageFunc, error) {
	for _, p := range running {
		if p.Spec.NodeName == "" {
			continue
		}
		if _, err := t.nodeMetrics(ctx, p.Spec.NodeName); err != nil {
			return nil, fmt.Errorf("reading node %s's kubelet: %w", p.Spec.NodeName, err)
		}
		return t.kubeletUsage, nil
	}
	review, err := t.cs.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authv1.ResourceAttributes{
			Verb: "get", Resource: "nodes", Subresource: "proxy",
		}},
	}, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("may I read the kubelets: %w", err)
	}
	if !review.Status.Allowed {
		return nil, errors.New("not allowed to get nodes/proxy, which the kubelet read needs")
	}
	return t.kubeletUsage, nil
}

// runningPods are the environment's components' Running pods. A component
// that cannot be listed is passed over: this only picks what to check.
func (t *Target) runningPods(ctx context.Context) []corev1.Pod {
	var out []corev1.Pod
	for _, name := range slices.Sorted(maps.Keys(t.env.GetComponents())) {
		pods, _, _, err := t.pods(ctx, name)
		if err != nil {
			continue
		}
		for _, p := range pods {
			if p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// ContainerUsage reports the CPU seconds and working-set memory of every
// container in the component's Running pods (or in req.pod), from the
// environment's usage source. They count everything in the container's cgroup,
// a Chaos Mesh stressor included.
//
//nolint:revive // the name is the generated chaos.TargetServer method's
func (t *Target) ContainerUsage(ctx context.Context, req *chaos.ContainerUsageReq) (*chaos.ContainerUsageReply, error) {
	if t.usage == nil {
		return nil, status.Error(codes.Unimplemented, "kubetarget: the environment has no container usage source")
	}
	var pods []corev1.Pod
	if name := req.GetPod(); name != "" {
		p, _, _, err := t.member(ctx, req.GetComponent(), name)
		if err != nil {
			return nil, err
		}
		pods = []corev1.Pod{*p}
	} else {
		all, _, _, err := t.pods(ctx, req.GetComponent())
		if err != nil {
			return nil, err
		}
		pods = all
	}
	all := pods
	pods = slices.DeleteFunc(slices.Clone(pods), func(p corev1.Pod) bool {
		return p.Status.Phase != corev1.PodRunning || p.Spec.NodeName == ""
	})
	if len(pods) == 0 {
		return nil, status.Errorf(codes.Unavailable, "component %q has no Running pod%s",
			req.GetComponent(), t.stuckSummary(ctx, all))
	}
	got, err := t.usage(ctx, pods)
	if err != nil {
		return nil, err
	}
	// Prometheus remembers containers that have ended, an init container say.
	ended := endedContainers(pods)
	got = slices.DeleteFunc(got, func(u *chaos.ContainerUsage) bool {
		return ended[[2]string{u.GetPod(), u.GetContainer()}]
	})
	if len(got) == 0 {
		// A container that just started has no sample yet; the caller polls.
		return nil, status.Errorf(codes.Unavailable,
			"no usage for component %q's containers yet", req.GetComponent())
	}
	return &chaos.ContainerUsageReply{Containers: got}, nil
}

// endedContainers are the containers of pods whose status says they are not
// running.
func endedContainers(pods []corev1.Pod) map[[2]string]bool {
	out := map[[2]string]bool{}
	for i := range pods {
		st := pods[i].Status
		for _, c := range slices.Concat(st.InitContainerStatuses, st.ContainerStatuses) {
			if c.State.Running == nil {
				out[[2]string{pods[i].Name, c.Name}] = true
			}
		}
	}
	return out
}

// kubeletUsage reads each pod's node's kubelet.
func (t *Target) kubeletUsage(ctx context.Context, pods []corev1.Pod) ([]*chaos.ContainerUsage, error) {
	byNode := map[string][]corev1.Pod{}
	for _, p := range pods {
		byNode[p.Spec.NodeName] = append(byNode[p.Spec.NodeName], p)
	}
	var out []*chaos.ContainerUsage
	for _, node := range slices.Sorted(maps.Keys(byNode)) {
		body, err := t.nodeMetrics(ctx, node)
		if err != nil {
			return nil, status.Errorf(codes.Unavailable, "kubelet metrics of node %s: %v", node, err)
		}
		got, err := containerUsage(body, byNode[node])
		if err != nil {
			return nil, status.Errorf(codes.Internal, "kubelet metrics of node %s: %v", node, err)
		}
		out = append(out, got...)
	}
	return out, nil
}

// containerUsage picks pods' containers out of one node's resource metrics,
// sorted by pod, then container.
func containerUsage(body []byte, pods []corev1.Pod) ([]*chaos.ContainerUsage, error) {
	want := map[[2]string]bool{}
	for _, p := range pods {
		want[[2]string{p.Namespace, p.Name}] = true
	}
	found := map[[3]string]*chaos.ContainerUsage{}
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		s, err := parseSample(line)
		if err != nil {
			return nil, err
		}
		addSample(found, want, s)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return sortedUsage(found), nil
}

func sortedUsage(found map[[3]string]*chaos.ContainerUsage) []*chaos.ContainerUsage {
	out := slices.Collect(maps.Values(found))
	slices.SortFunc(out, func(a, b *chaos.ContainerUsage) int {
		if c := strings.Compare(a.GetPod(), b.GetPod()); c != 0 {
			return c
		}
		return strings.Compare(a.GetContainer(), b.GetContainer())
	})
	return out
}

// addSample records s in found when it is a CPU or memory series of a wanted
// pod's container.
func addSample(found map[[3]string]*chaos.ContainerUsage, want map[[2]string]bool, s sample) {
	if s.name != cpuSeries && s.name != memorySeries {
		return
	}
	ns, pod, ctr := s.labels["namespace"], s.labels["pod"], s.labels["container"]
	if !want[[2]string{ns, pod}] || ctr == "" {
		return
	}
	k := [3]string{ns, pod, ctr}
	u := found[k]
	if u == nil {
		u = &chaos.ContainerUsage{Pod: pod, Container: ctr}
		found[k] = u
	}
	if s.name == cpuSeries {
		u.CpuSeconds = s.value
	} else {
		u.MemoryBytes = s.value
	}
	// A rate divides CPU seconds by the time between samples, so the CPU
	// sample's time is the one to report.
	if s.name == cpuSeries || u.GetSampledAtMs() == 0 {
		u.SampledAtMs = s.tsMs
	}
}

// stuckSummary is ": <pod>: <reason>; ..." for pods that are stuck and say
// why, or "".
func (t *Target) stuckSummary(ctx context.Context, pods []corev1.Pod) string {
	if len(pods) == 0 {
		return ""
	}
	stuck := t.stuckReasons(ctx, pods[0].Namespace, pods)
	parts := make([]string, 0, len(stuck))
	for _, name := range slices.Sorted(maps.Keys(stuck)) {
		parts = append(parts, name+": "+stuck[name])
	}
	if len(parts) == 0 {
		return ""
	}
	return ": " + strings.Join(parts, "; ")
}
