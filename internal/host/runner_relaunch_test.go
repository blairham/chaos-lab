// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// dyingRun is a scenario during which p dies, failing for it.
func dyingRun(p *mortalProvider) []*Loaded {
	return loadedWith(&runFunc{run: func(context.Context) (*chaos.RunEvent, error) {
		p.die()
		return verdict(chaos.Status_STATUS_FAIL, ""), nil
	}})
}

// A provider that dies mid-run has its environment torn down by a new
// process of it, with the run's id, and the run is still the same ERROR.
func TestDeadProviderIsTornDownByANewProcess(t *testing.T) {
	p, fresh := newMortalProvider(), newMortalProvider()
	launches, closed := 0, 0
	opts := optsFor(p)
	opts.Relaunch = func() (Provider, func(), error) {
		launches++
		return fresh, func() { closed++ }, nil
	}
	sink := &stepSink{}
	res, err := Run(context.Background(), dyingRun(p), "S", opts, sink)
	var de *ProviderDiedError
	if res == nil || res.StatusName() != StatusError || !errors.As(err, &de) {
		t.Fatalf("res = %+v, err = %v; want the provider's ERROR", res, err)
	}
	if p.teardowns != 0 || fresh.teardowns != 1 || launches != 1 || closed != 1 {
		t.Fatalf("teardowns dead %d, new %d; launches %d, closed %d; want 0, 1, 1, 1",
			p.teardowns, fresh.teardowns, launches, closed)
	}
	if len(p.provisions) != 1 || fresh.teardownRunID != p.provisions[0].GetRunId() {
		t.Errorf("torn down %q, provisioned %v; want the same run id", fresh.teardownRunID, p.provisions)
	}
	if !strings.Contains(strings.Join(sink.steps, "\n"), "torn down by a new provider process") {
		t.Errorf("steps %q do not say a new process tears down", sink.steps)
	}
}

// When the provider cannot be started again, or its new process dies in
// teardown too, that is reported and not retried.
func TestRelaunchThatFailsIsReported(t *testing.T) {
	for name, tc := range map[string]struct {
		relaunch func(launches *int) func() (Provider, func(), error)
		want     string
	}{
		"cannot start": {func(n *int) func() (Provider, func(), error) {
			return func() (Provider, func(), error) { *n++; return nil, nil, errors.New("no binary") }
		}, "could not be started again"},
		"dies again": {func(n *int) func() (Provider, func(), error) {
			return func() (Provider, func(), error) {
				*n++
				f := &diesInTeardown{newMortalProvider()}
				f.teardownErr = errors.New("transport is closing")
				return f, func() {}, nil
			}
		}, "the provider process exited: exit status 3"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newMortalProvider()
			launches := 0
			opts := optsFor(p)
			opts.Relaunch = tc.relaunch(&launches)
			sink := &stepSink{}
			if res, _ := Run(context.Background(), dyingRun(p), "S", opts, sink); res.StatusName() != StatusError {
				t.Errorf("status %s, want ERROR", res.StatusName())
			}
			steps := strings.Join(sink.steps, "\n")
			if launches != 1 || !strings.Contains(steps, tc.want) || !strings.Contains(steps, "may still be up") {
				t.Errorf("launches %d, steps %q; want one launch and %q", launches, sink.steps, tc.want)
			}
		})
	}
}

// A provider that did not die is torn down as before, without a new process,
// and -keep and attach start none either.
func TestNoRelaunchWhenNotNeeded(t *testing.T) {
	launches := 0
	relaunch := func() (Provider, func(), error) { launches++; return newMortalProvider(), func() {}, nil }
	alive := newMortalProvider()
	opts := optsFor(alive)
	opts.Relaunch = relaunch
	if _, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", opts, nil); err != nil ||
		alive.teardowns != 1 {
		t.Fatalf("err %v, teardowns %d", err, alive.teardowns)
	}
	for _, mode := range []string{"keep", "attach"} {
		p := newMortalProvider()
		opts := optsFor(p)
		opts.Relaunch = relaunch
		opts.Keep, opts.Attach = mode == "keep", mode == "attach"
		_, _ = Run(context.Background(), dyingRun(p), "S", opts, nil)
	}
	if launches != 0 {
		t.Errorf("started a new provider %d times", launches)
	}
}
