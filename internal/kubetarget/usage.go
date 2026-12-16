// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"bufio"
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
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

// ContainerUsage reports the CPU seconds and working-set memory of every
// container in the component's Running pods (or in req.pod), as the kubelet
// measures them. They count everything in the container's cgroup, a Chaos
// Mesh stressor included.
//
//nolint:revive // the name is the generated chaos.TargetServer method's
func (t *Target) ContainerUsage(ctx context.Context, req *chaos.ContainerUsageReq) (*chaos.ContainerUsageReply, error) {
	if t.nodeMetrics == nil {
		return nil, status.Error(codes.Unimplemented, "kubetarget: no kubelet metrics reader")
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
	byNode := map[string][]corev1.Pod{}
	for _, p := range pods {
		if p.Status.Phase == corev1.PodRunning && p.Spec.NodeName != "" {
			byNode[p.Spec.NodeName] = append(byNode[p.Spec.NodeName], p)
		}
	}
	if len(byNode) == 0 {
		return nil, status.Errorf(codes.Unavailable, "component %q has no Running pod", req.GetComponent())
	}
	out := &chaos.ContainerUsageReply{}
	for _, node := range slices.Sorted(maps.Keys(byNode)) {
		body, err := t.nodeMetrics(ctx, node)
		if err != nil {
			return nil, status.Errorf(codes.Unavailable, "kubelet metrics of node %s: %v", node, err)
		}
		got, err := containerUsage(body, byNode[node])
		if err != nil {
			return nil, status.Errorf(codes.Internal, "kubelet metrics of node %s: %v", node, err)
		}
		out.Containers = append(out.Containers, got...)
	}
	if len(out.GetContainers()) == 0 {
		// A container that just started has no sample until the kubelet's next
		// housekeeping; the caller polls.
		return nil, status.Errorf(codes.Unavailable,
			"the kubelet has no usage for component %q's containers yet", req.GetComponent())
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
	out := slices.Collect(maps.Values(found))
	slices.SortFunc(out, func(a, b *chaos.ContainerUsage) int {
		if c := strings.Compare(a.GetPod(), b.GetPod()); c != 0 {
			return c
		}
		return strings.Compare(a.GetContainer(), b.GetContainer())
	})
	return out, nil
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
	u.SampledAtMs = max(u.GetSampledAtMs(), s.tsMs)
}
