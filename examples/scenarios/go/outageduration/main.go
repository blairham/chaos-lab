// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command outageduration-scenario cuts a component off from a dependency for a
// set time, and records what follows: each change in whether an observer
// reports the component up, and each restart of the component, as seconds
// since the cut. It passes when the component is up again `settle` after the
// revert; the timeline is the result. Run it at several `outage` lengths to
// find how long the component tolerates losing the dependency. The cut's clock
// time is in the first step, to line it up with the component's own logs.
//
// The observer is any component that answers `path` with a JSON object whose
// boolean `field` says whether the component is up, since a component that is
// not HTTP (a game server, a broker) has no readiness path of its own.
//
//	chaos-lab run -s DependencyOutageDuration --set component=worldserver --set dependency=mysql \
//	  --set observer=web --set path=/api/status --set field=online --set outage=90s [--set settle=5m] ...
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

const poll = 2 * time.Second

type outageDuration struct{}

func (outageDuration) Name() string { return "DependencyOutageDuration" }

func (outageDuration) Description() string {
	return "Cut a component off from a dependency for a set time; record its restarts and downtime."
}

func (outageDuration) Required() []scenario.Capability {
	return []scenario.Capability{scenario.ChaosMesh}
}

// run is one outage: what is cut off, who says whether it is up, and what was
// last seen.
type run struct {
	cut      time.Time
	t        *scenario.Target
	comp     string
	dep      string
	obs      string
	path     string
	field    string
	restarts int32
	up       bool
}

// isUp reads the observer's boolean field.
func (r *run) isUp(ctx context.Context) (bool, error) {
	resp, err := r.t.HTTPRequest(ctx, r.obs, "GET", r.path, nil, nil)
	if err != nil {
		return false, err
	}
	var m map[string]any
	if err = json.Unmarshal(resp.Body, &m); err != nil {
		return false, fmt.Errorf("%s answered %d: %w", r.path, resp.Code, err)
	}
	b, ok := m[r.field].(bool)
	if !ok {
		return false, fmt.Errorf("%s's %q is not a boolean: %s", r.path, r.field, resp.Body)
	}
	return b, nil
}

// restartCount is the component's restarts, summed over its pods.
func (r *run) restartCount(ctx context.Context) (int32, error) {
	ps, err := r.t.PodStatuses(ctx, r.comp)
	if err != nil {
		return 0, err
	}
	var n int32
	for _, p := range ps {
		n += p.Restarts
	}
	return n, nil
}

func (r *run) since() int { return int(time.Since(r.cut).Seconds()) }

// watch polls for d, reporting each change. A failed read is not a change:
// the observer itself may be briefly unreachable.
func (r *run) watch(ctx context.Context, d time.Duration) error {
	for end := time.Now().Add(d); time.Now().Before(end); {
		if u, err := r.isUp(ctx); err == nil && u != r.up {
			r.t.Step("t+%ds: %s %s=%v", r.since(), r.obs, r.field, u)
			r.up = u
		}
		if n, err := r.restartCount(ctx); err == nil && n != r.restarts {
			r.t.Step("t+%ds: %s restarts %d -> %d", r.since(), r.comp, r.restarts, n)
			r.restarts = n
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
	return nil
}

// waitUp waits for the observer to report the component up before the cut.
func (r *run) waitUp(ctx context.Context) error {
	for start := time.Now(); ; {
		u, err := r.isUp(ctx)
		if err == nil && u {
			return nil
		}
		if time.Since(start) > 2*time.Minute {
			return fmt.Errorf("%s never reported %s=true before the outage (last: %w)", r.obs, r.field, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

func params(t *scenario.Target) (*run, time.Duration, time.Duration, error) {
	r := &run{
		t: t, comp: t.Param("component"), dep: t.Param("dependency"), obs: t.Param("observer"),
		path: t.Param("path"), field: t.Param("field"), up: true,
	}
	outage, err1 := time.ParseDuration(t.ParamOr("outage", "20s"))
	settle, err2 := time.ParseDuration(t.ParamOr("settle", "5m"))
	if r.comp == "" || r.dep == "" || r.obs == "" || r.path == "" || r.field == "" {
		return nil, 0, 0, errors.New("--set component, dependency, observer, path and field are required")
	}
	if err := errors.Join(err1, err2); err != nil {
		return nil, 0, 0, fmt.Errorf("--set outage and settle take durations: %w", err)
	}
	return r, outage, settle, nil
}

func (outageDuration) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	r, outage, settle, err := params(t)
	if err != nil {
		return t.Fail("%v", err)
	}
	if err = r.waitUp(ctx); err != nil {
		return t.Fail("%v", err)
	}
	before, err := r.restartCount(ctx)
	if err != nil {
		return t.Fail("list %s pods: %v", r.comp, err)
	}
	r.restarts = before
	h, err := t.NetworkPartitionFrom(ctx, r.comp, r.dep, "to", "30m")
	if err != nil {
		return t.Fail("partition: %v", err)
	}
	//nolint:errcheck // a safety net; the run reverts explicitly
	defer func() { _ = h.Revert(context.WithoutCancel(ctx)) }()
	if ok, werr := h.WaitInjected(ctx); werr != nil || !ok {
		return t.Fail("the partition was not injected: %v", werr)
	}
	r.cut = time.Now()
	t.Step("t+0s (%s UTC): cut %s off from %s for %s", r.cut.UTC().Format("15:04:05"), r.comp, r.dep, outage)
	if err = r.watch(ctx, outage); err != nil {
		return t.Fail("%v", err)
	}
	if err = h.Revert(ctx); err != nil {
		return t.Fail("revert: %v", err)
	}
	t.Step("t+%ds: reverted", r.since())
	if err = r.watch(ctx, settle); err != nil {
		return t.Fail("%v", err)
	}
	n := r.restarts - before
	t.Step("end: %s=%v, %s restarted %d time(s)", r.field, r.up, r.comp, n)
	if !r.up {
		return t.Fail("%s was still down %s after a %s outage", r.comp, settle, outage)
	}
	return t.Pass("%s was up %s after a %s outage, with %d restart(s)", r.comp, settle, outage, n)
}

func main() { scenario.Serve(outageDuration{}) }
