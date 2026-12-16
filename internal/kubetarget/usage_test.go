// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	corev1 "k8s.io/api/core/v1"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// What a kubelet's /metrics/resource serves, trimmed: two of the component's
// pods on one node, another namespace's pod, the pod-level series (no
// container label) and node series.
const nodeA = `# HELP container_cpu_usage_seconds_total [STABLE] Cumulative cpu time consumed by the container in core-seconds
# TYPE container_cpu_usage_seconds_total counter
container_cpu_usage_seconds_total{container="api",namespace="app",pod="api-a"} 12.5 1700000010000
container_cpu_usage_seconds_total{container="sidecar",namespace="app",pod="api-a"} 0.25 1700000010000
container_cpu_usage_seconds_total{container="api",namespace="other",pod="api-a"} 99 1700000010000
container_cpu_usage_seconds_total{container="api",namespace="app",pod="api-c"} 3 1700000011000
# TYPE container_memory_working_set_bytes gauge
container_memory_working_set_bytes{container="api",namespace="app",pod="api-a"} 2.097152e+07 1700000012000
container_memory_working_set_bytes{container="sidecar",namespace="app",pod="api-a"} 1024 1700000010000
container_memory_working_set_bytes{container="api",namespace="app",pod="api-c"} 4096 1700000011000
# TYPE pod_cpu_usage_seconds_total counter
pod_cpu_usage_seconds_total{namespace="app",pod="api-a"} 12.75 1700000010000
node_cpu_usage_seconds_total 1000 1700000010000
`

func onNode(p *corev1.Pod, node string) *corev1.Pod {
	p.Spec.NodeName = node
	return p
}

func TestContainerUsageReadsEachPodsNode(t *testing.T) {
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}),
		onNode(apiPod("api-a"), "a"), onNode(apiPod("api-c"), "a"), onNode(apiPod("api-b"), "b"))
	var asked []string
	tg.usage = tg.kubeletUsage
	tg.nodeMetrics = func(_ context.Context, node string) ([]byte, error) {
		asked = append(asked, node)
		if node == "b" {
			// api-b's kubelet has not sampled it yet
			return []byte("# nothing yet\n"), nil
		}
		return []byte(nodeA), nil
	}
	got, err := tg.ContainerUsage(context.Background(), &chaos.ContainerUsageReq{Component: "api"})
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 {
		t.Errorf("kubelets read: %v; want each node once", asked)
	}
	want := []*chaos.ContainerUsage{
		{Pod: "api-a", Container: "api", CpuSeconds: 12.5, MemoryBytes: 20971520, SampledAtMs: 1700000010000},
		{Pod: "api-a", Container: "sidecar", CpuSeconds: 0.25, MemoryBytes: 1024, SampledAtMs: 1700000010000},
		{Pod: "api-c", Container: "api", CpuSeconds: 3, MemoryBytes: 4096, SampledAtMs: 1700000011000},
	}
	if len(got.GetContainers()) != len(want) {
		t.Fatalf("got %v", got.GetContainers())
	}
	for i, w := range want {
		g := got.GetContainers()[i]
		if g.GetPod() != w.GetPod() || g.GetContainer() != w.GetContainer() || g.GetCpuSeconds() != w.GetCpuSeconds() ||
			g.GetMemoryBytes() != w.GetMemoryBytes() || g.GetSampledAtMs() != w.GetSampledAtMs() {
			t.Errorf("[%d] = %v, want %v", i, g, w)
		}
	}

	one, err := tg.ContainerUsage(context.Background(), &chaos.ContainerUsageReq{Component: "api", Pod: "api-c"})
	if err != nil || len(one.GetContainers()) != 1 || one.GetContainers()[0].GetPod() != "api-c" {
		t.Errorf("pod api-c: %v, %v", one.GetContainers(), err)
	}
	if _, err := tg.ContainerUsage(
		context.Background(),
		&chaos.ContainerUsageReq{Component: "api", Pod: "api-b"},
	); code(
		err,
	) != codes.Unavailable {
		t.Errorf("an unsampled pod: %v; want Unavailable", err)
	}
}

func TestContainerUsageFailures(t *testing.T) {
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), apiPod("api-a")) // not scheduled
	tg.usage = tg.kubeletUsage
	tg.nodeMetrics = func(context.Context, string) ([]byte, error) { return []byte(nodeA), nil }
	if _, err := tg.ContainerUsage(
		context.Background(),
		&chaos.ContainerUsageReq{Component: "api"},
	); code(
		err,
	) != codes.Unavailable {
		t.Errorf("no scheduled pod: %v; want Unavailable", err)
	}
	tg, _ = newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), onNode(apiPod("api-a"), "a"))
	tg.usage = tg.kubeletUsage
	tg.nodeMetrics = func(context.Context, string) ([]byte, error) { return nil, errors.New("forbidden: nodes/proxy") }
	if _, err := tg.ContainerUsage(
		context.Background(),
		&chaos.ContainerUsageReq{Component: "api"},
	); code(
		err,
	) != codes.Unavailable {
		t.Errorf("an unreadable kubelet: %v; want Unavailable", err)
	}
}
