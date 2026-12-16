// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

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

// How often CPUCores looks for new samples, and how long past its window it
// waits for them: a few scrapes of a Prometheus that scrapes every minute.
const (
	usagePoll  = 2 * time.Second
	usageGrace = 5 * time.Minute
)

// CPUCores measures the component's CPU use over at least window, in cores,
// summed over its containers: each container's CPU seconds over the time
// between its own samples. It waits for samples taken after the call, so what
// the component did before does not count, and the platform's sampling
// interval sets how much longer than window it takes. A container that
// restarted in between, or appears in only one reading, is left out.
func (t *Target) CPUCores(ctx context.Context, component string, window time.Duration) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, window+usageGrace)
	defer cancel()
	return measureCores(ctx, func(ctx context.Context) ([]Usage, error) {
		return t.ContainerUsage(ctx, component)
	}, window, usagePoll)
}

type usageReader func(ctx context.Context) ([]Usage, error)

func measureCores(ctx context.Context, read usageReader, window, poll time.Duration) (float64, error) {
	before, err := pollUsage(ctx, read, poll, newerThanNow())
	if err != nil {
		return 0, err
	}
	start := time.Now()
	after, err := pollUsage(ctx, read, poll, pastWindow(before, start, window))
	if err != nil {
		return 0, err
	}
	return cores(before, after, time.Since(start))
}

// newerThanNow accepts a reading once every container's sample was taken
// after the call that started the polling. The first new sample to appear may have been
// taken just before the call and collected after it; the second was taken
// after the first was collected.
func newerThanNow() func([]Usage) bool {
	seen, advances := map[[2]string]time.Time{}, map[[2]string]int{}
	return func(us []Usage) bool {
		fresh := true
		for _, u := range us {
			k := [2]string{u.Pod, u.Container}
			if last, ok := seen[k]; ok && u.SampledAt.After(last) {
				advances[k]++
			}
			seen[k] = u.SampledAt
			fresh = fresh && (u.SampledAt.IsZero() || advances[k] >= 2)
		}
		return fresh
	}
}

// pastWindow accepts a reading once every container that is also in before
// was sampled at least window later.
func pastWindow(before []Usage, start time.Time, window time.Duration) func([]Usage) bool {
	base := map[[2]string]time.Time{}
	for _, u := range before {
		base[[2]string{u.Pod, u.Container}] = u.SampledAt
	}
	return func(us []Usage) bool {
		for _, u := range us {
			from, ok := base[[2]string{u.Pod, u.Container}]
			if !ok {
				continue
			}
			passed := u.SampledAt.Sub(from)
			if from.IsZero() || u.SampledAt.IsZero() {
				passed = time.Since(start)
			}
			if passed < window {
				return false
			}
		}
		return true
	}
}

// pollUsage reads until ok accepts a reading. Unavailable means the platform
// has no sample yet, which a new pod's first seconds always are.
func pollUsage(ctx context.Context, read usageReader, poll time.Duration, ok func([]Usage) bool) ([]Usage, error) {
	for {
		us, err := read(ctx)
		if err == nil && ok(us) {
			return us, nil
		}
		if err != nil && status.Code(err) != codes.Unavailable {
			return nil, err
		}
		select {
		case <-ctx.Done():
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("waiting for new container samples: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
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
