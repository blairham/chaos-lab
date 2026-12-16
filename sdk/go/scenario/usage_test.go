// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"math"
	"testing"
	"time"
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
