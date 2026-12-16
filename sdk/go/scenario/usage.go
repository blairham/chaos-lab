// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Usage is one container's resource usage as the platform measures
// it: everything in the container's cgroup, a fault's stressor included.
type Usage struct {
	SampledAt   time.Time // zero when the platform gave no time
	Pod         string
	Container   string
	CPUSeconds  float64 // cumulative since the container started
	MemoryBytes float64 // working set
}

// ContainerUsage reads the usage of every container of the component's
// Running pods. Needs ContainerUsage.
func (t *Target) ContainerUsage(ctx context.Context, component string) ([]Usage, error) {
	r, err := t.cli.ContainerUsage(ctx, &chaos.ContainerUsageReq{Component: component})
	if err != nil {
		return nil, err
	}
	out := make([]Usage, 0, len(r.GetContainers()))
	for _, c := range r.GetContainers() {
		u := Usage{
			Pod: c.GetPod(), Container: c.GetContainer(),
			CPUSeconds: c.GetCpuSeconds(), MemoryBytes: c.GetMemoryBytes(),
		}
		if ms := c.GetSampledAtMs(); ms > 0 {
			u.SampledAt = time.UnixMilli(ms)
		}
		out = append(out, u)
	}
	return out, nil
}

// CPUCores measures the component's CPU use over window, in cores, summed over
// its containers: two ContainerUsage readings window apart, each container's
// CPU seconds over the time between its own samples. A container that
// restarted in between, or appears in only one reading, is left out. The
// kubelet refreshes its figures every few seconds, so a window under 15s may
// see the same sample twice, which is an error rather than zero.
func (t *Target) CPUCores(ctx context.Context, component string, window time.Duration) (float64, error) {
	before, err := t.ContainerUsage(ctx, component)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-time.After(window):
	}
	after, err := t.ContainerUsage(ctx, component)
	if err != nil {
		return 0, err
	}
	return cores(before, after, time.Since(start))
}

func cores(before, after []Usage, wall time.Duration) (float64, error) {
	prev := map[[2]string]Usage{}
	for _, u := range before {
		prev[[2]string{u.Pod, u.Container}] = u
	}
	total, matched := 0.0, 0
	for _, b := range after {
		a, ok := prev[[2]string{b.Pod, b.Container}]
		if !ok || b.CPUSeconds < a.CPUSeconds {
			continue
		}
		dt := wall.Seconds()
		if !a.SampledAt.IsZero() && !b.SampledAt.IsZero() {
			dt = b.SampledAt.Sub(a.SampledAt).Seconds()
		}
		if dt <= 0 {
			return 0, fmt.Errorf(
				"%s/%s: the platform sampled it once in the window; measure over a longer one",
				b.Pod,
				b.Container,
			)
		}
		total += (b.CPUSeconds - a.CPUSeconds) / dt
		matched++
	}
	if matched == 0 {
		return 0, errors.New("no container was in both readings")
	}
	return total, nil
}
