// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestCores(t *testing.T) {
	t0 := time.UnixMilli(1_700_000_000_000)
	before := []Usage{
		{Pod: "api-1", Container: "api", CPUSeconds: 10, SampledAt: t0},
		{Pod: "api-2", Container: "api", CPUSeconds: 50, SampledAt: t0},
		{Pod: "gone", Container: "api", CPUSeconds: 1, SampledAt: t0},
	}
	after := []Usage{
		// one core for 20s by its own samples, though the wall window says 25s
		{Pod: "api-1", Container: "api", CPUSeconds: 30, SampledAt: t0.Add(20 * time.Second)},
		// a quarter core
		{Pod: "api-2", Container: "api", CPUSeconds: 55, SampledAt: t0.Add(20 * time.Second)},
		{Pod: "new", Container: "api", CPUSeconds: 3, SampledAt: t0.Add(20 * time.Second)},
	}
	got, err := cores(before, after, 25*time.Second)
	if err != nil || math.Abs(got-1.25) > 1e-9 {
		t.Fatalf("cores = %v, %v; want 1.25", got, err)
	}
	// a restart resets the counter: left out, not negative
	restarted := []Usage{{Pod: "api-1", Container: "api", CPUSeconds: 2, SampledAt: t0.Add(20 * time.Second)}}
	if _, rerr := cores(before[:1], restarted, 20*time.Second); rerr == nil {
		t.Error("a restarted container counted")
	}
	// the same sample twice is an error, not zero
	if _, serr := cores(before[:1], before[:1], 20*time.Second); serr == nil {
		t.Error("one sample read twice gave a rate")
	}
	// no sample times: the wall window
	noTime := []Usage{{Pod: "p", Container: "c", CPUSeconds: 1}}
	got, err = cores(noTime, []Usage{{Pod: "p", Container: "c", CPUSeconds: 6}}, 10*time.Second)
	if err != nil || got != 0.5 {
		t.Errorf("wall-clock rate = %v, %v; want 0.5", got, err)
	}
}

// readings serves each in turn, then repeats the last.
func readings(rs ...[]Usage) usageReader {
	i := -1
	return func(context.Context) ([]Usage, error) {
		i = min(i+1, len(rs)-1)
		if rs[i] == nil {
			return nil, status.Error(codes.Unavailable, "no sample yet")
		}
		return rs[i], nil
	}
}

func TestMeasureCoresCountsOnlyWhatFollowsTheCall(t *testing.T) {
	t0 := time.UnixMilli(1_700_000_000_000)
	at := func(sec int, cpu float64) []Usage {
		return []Usage{{Pod: "p", Container: "c", CPUSeconds: cpu, SampledAt: t0.Add(time.Duration(sec) * time.Second)}}
	}
	// Not sampled yet, then idle up to 20s and one core from there. The samples
	// at 0 and 10 may predate the call, so the baseline is the one at 20.
	got, err := measureCores(t.Context(), readings(
		nil, at(0, 5), at(0, 5), at(10, 5), at(20, 5), at(30, 15), at(40, 25),
	), 20*time.Second, time.Millisecond)
	if err != nil || math.Abs(got-1) > 1e-9 {
		t.Errorf("cores = %v, %v; want 1", got, err)
	}
}

func TestMeasureCoresStops(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	stuck := []Usage{{Pod: "p", Container: "c", CPUSeconds: 1, SampledAt: time.UnixMilli(1)}}
	if _, err := measureCores(
		ctx,
		readings(stuck),
		time.Second,
		time.Millisecond,
	); !errors.Is(
		err,
		context.DeadlineExceeded,
	) {
		t.Errorf("samples that never move: %v; want the deadline", err)
	}
	denied := status.Error(codes.PermissionDenied, "no")
	_, err := measureCores(
		t.Context(),
		func(context.Context) ([]Usage, error) { return nil, denied },
		time.Second,
		time.Millisecond,
	)
	if !errors.Is(err, denied) {
		t.Errorf("a refusal: %v; want it at once", err)
	}
}
